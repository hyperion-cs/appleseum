package httpclient

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"

	"appleseum/backend/internal/product"
)

func TestUserAgentStampedOnInitialAndRedirectRequests(t *testing.T) {
	var mu sync.Mutex
	var got []string

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("User-Agent"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	start := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("User-Agent"))
		mu.Unlock()
		http.Redirect(w, r, target.URL+"/final", http.StatusFound)
	}))
	defer start.Close()

	client := New(Options{Base: start.Client()})
	req, err := http.NewRequest(http.MethodGet, start.URL+"/start", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("User-Agent", "custom-ignored")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	want := product.UserAgent()
	if len(got) != 2 || got[0] != want || got[1] != want {
		t.Fatalf("User-Agents = %v, want [%q %q]", got, want, want)
	}
}

func TestCustomUserAgentOption(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := New(Options{Base: srv.Client(), UserAgent: product.UserAgentFor("1.3.0")})
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got != "Appleseum v1.3.0" {
		t.Fatalf("User-Agent = %q, want %q", got, "Appleseum v1.3.0")
	}
}

func TestIshTransportUsesHttp1AndLargeReadBuffer(t *testing.T) {
	client := New(Options{Ish: true})
	uat, ok := client.Transport.(userAgentTransport)
	if !ok {
		t.Fatalf("Transport type = %T, want userAgentTransport", client.Transport)
	}
	tr, ok := uat.base.(*http.Transport)
	if !ok {
		t.Fatalf("base transport type = %T, want *http.Transport", uat.base)
	}
	if tr.ForceAttemptHTTP2 {
		t.Fatal("expected ForceAttemptHTTP2=false for iSH")
	}
	if tr.ReadBufferSize != ishReadBufferBytes {
		t.Fatalf("ReadBufferSize = %d, want %d", tr.ReadBufferSize, ishReadBufferBytes)
	}
	if tr.Protocols == nil || !tr.Protocols.HTTP1() || tr.Protocols.HTTP2() {
		t.Fatalf("unexpected Protocols for iSH: %+v", tr.Protocols)
	}
	if tr.TLSClientConfig == nil || !slices.Equal(tr.TLSClientConfig.NextProtos, []string{"http/1.1"}) {
		t.Fatalf("TLSClientConfig.NextProtos = %v, want [http/1.1]", tr.TLSClientConfig)
	}
}

func TestIshTransportForcesHttp1OverTlsAgainstHttp2Server(t *testing.T) {
	// Ensure DefaultTransport has initialized its h2/http/1.1 NextProtos before building the iSH client.
	_ = http.DefaultTransport.(*http.Transport).Clone()

	t.Run("http2-capable server", func(t *testing.T) {
		var gotProtoMajor int
		var gotUserAgent string
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotProtoMajor = r.ProtoMajor
			gotUserAgent = r.Header.Get("User-Agent")
			_, _ = io.WriteString(w, "ok-h2")
		}))
		srv.EnableHTTP2 = true
		srv.TLS = &tls.Config{NextProtos: []string{"h2", "http/1.1"}}
		srv.StartTLS()
		defer srv.Close()

		client := New(Options{Ish: true})
		tr := client.Transport.(userAgentTransport).base.(*http.Transport)
		roots := x509.NewCertPool()
		roots.AddCert(srv.Certificate())
		tr.TLSClientConfig.RootCAs = roots

		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatalf("GET failed: %v", err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body failed: %v", err)
		}
		if resp.StatusCode != http.StatusOK || string(body) != "ok-h2" {
			t.Fatalf("status=%d body=%q, want 200 ok-h2", resp.StatusCode, body)
		}
		if gotProtoMajor != 1 || resp.Proto != "HTTP/1.1" {
			t.Fatalf("server protoMajor=%d client proto=%q, want HTTP/1.1", gotProtoMajor, resp.Proto)
		}
		if resp.TLS == nil {
			t.Fatal("expected TLS connection state")
		}
		if resp.TLS.NegotiatedProtocol != "http/1.1" {
			t.Fatalf("NegotiatedProtocol=%q, want http/1.1", resp.TLS.NegotiatedProtocol)
		}
		if gotUserAgent != product.UserAgent() {
			t.Fatalf("User-Agent=%q, want %q", gotUserAgent, product.UserAgent())
		}
		client.CloseIdleConnections()
	})

	t.Run("http1-only server without ALPN", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "ok-h1")
		}))
		defer srv.Close()

		client := New(Options{Ish: true})
		tr := client.Transport.(userAgentTransport).base.(*http.Transport)
		roots := x509.NewCertPool()
		roots.AddCert(srv.Certificate())
		tr.TLSClientConfig.RootCAs = roots

		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatalf("GET failed: %v", err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body failed: %v", err)
		}
		if resp.StatusCode != http.StatusOK || string(body) != "ok-h1" {
			t.Fatalf("status=%d body=%q, want 200 ok-h1", resp.StatusCode, body)
		}
		if resp.Proto != "HTTP/1.1" {
			t.Fatalf("client proto=%q, want HTTP/1.1", resp.Proto)
		}
		client.CloseIdleConnections()
	})
}

func TestNilRequestHeaderDoesNotPanic(t *testing.T) {
	var gotUserAgent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUserAgent = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	parsedUrl, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := New(Options{Base: srv.Client()})
	resp, err := client.Do(&http.Request{Method: http.MethodGet, URL: parsedUrl})
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp.Body.Close()
	if gotUserAgent != product.UserAgent() {
		t.Fatalf("User-Agent=%q, want %q", gotUserAgent, product.UserAgent())
	}
}
