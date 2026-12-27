package httpx

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSetHeaderPreservesCaseAndDeduplicates(t *testing.T) {
	h := http.Header{}
	h.Set("X-Apple-I-SRL-NO", "OLD")
	h.Set("X-Apple-I-MD", "OLDMD")
	h.Set("X-MMe-Client-Info", "OLDINFO")
	h.Set("iCloud-DSID", "0")

	SetHeader(h, "X-Apple-I-SRL-NO", "C02000000000")
	SetHeader(h, "X-Apple-I-MD", "newmd")
	SetHeader(h, "X-MMe-Client-Info", "<MacBookPro18,1>")
	SetHeader(h, "iCloud-DSID", "12345")

	want := map[string]string{
		"X-Apple-I-SRL-NO":  "C02000000000",
		"X-Apple-I-MD":      "newmd",
		"X-MMe-Client-Info": "<MacBookPro18,1>",
		"iCloud-DSID":       "12345",
	}
	if len(h) != len(want) {
		t.Fatalf("header count = %d, want %d: %+v", len(h), len(want), h)
	}
	for name, value := range want {
		if got := h[name]; !slices.Equal(got, []string{value}) {
			t.Fatalf("header[%q] = %v, want [%q]", name, got, value)
		}
		if got := GetHeader(h, strings.ToLower(name)); got != value {
			t.Fatalf("GetHeader(%q) = %q, want %q", strings.ToLower(name), got, value)
		}
	}
	h.Set("Accept", "application/json")
	if got := GetHeader(h, "accept"); got != "application/json" {
		t.Fatalf("GetHeader canonical key = %q, want application/json", got)
	}
	if got := GetHeader(h, "X-Missing"); got != "" {
		t.Fatalf("GetHeader missing = %q, want empty", got)
	}
	DelHeader(h, "x-apple-i-srl-no")
	if got := GetHeader(h, "X-Apple-I-SRL-NO"); got != "" {
		t.Fatalf("DelHeader failed to remove X-Apple-I-SRL-NO: %q", got)
	}
	DelHeader(nil, "X-Apple-I-MD")
	SetHeader(nil, "X-Apple-I-MD", "ignored")
}

func TestSetHeaderWireCasingHttp1(t *testing.T) {
	temp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	cert := temp.TLS.Certificates[0]
	roots := x509.NewCertPool()
	roots.AddCert(temp.Certificate())
	temp.Close()

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		NextProtos:   []string{"http/1.1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	linesCh := make(chan []string, 1)
	errCh := make(chan error, 1)
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			errCh <- acceptErr
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		reader := bufio.NewReader(conn)
		var lines []string
		for {
			line, readErr := reader.ReadString('\n')
			if readErr != nil {
				errCh <- readErr
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			lines = append(lines, line)
		}
		_, writeErr := io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
		if writeErr != nil {
			errCh <- writeErr
			return
		}
		linesCh <- lines
	}()

	client := NewClientWithOptions(nil, ClientOptions{RootCas: roots})
	client.Timeout = 5 * time.Second
	defer client.CloseIdleConnections()

	req, err := http.NewRequestWithContext(WithProfile(context.Background(), AuthKit), http.MethodPost, "https://"+ln.Addr().String()+"/grandslam/GsService2", strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	wantHeaders := map[string]string{
		"X-Apple-I-MD":            "md-val",
		"X-Apple-I-MD-M":          "mdm-val",
		"X-Apple-I-MD-LU":         "lu-val",
		"X-Apple-I-MD-RINFO":      "17106176",
		"X-Apple-I-SRL-NO":        "C02000000000",
		"X-MMe-Client-Info":       "<MacBookPro18,1>",
		"X-Apple-AK-Context-Type": "itunesstore",
	}
	for name, value := range wantHeaders {
		SetHeader(req.Header, name, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	var lines []string
	select {
	case err := <-errCh:
		t.Fatal(err)
	case lines = <-linesCh:
	}

	lineSet := make(map[string]bool, len(lines))
	for _, line := range lines {
		lineSet[line] = true
	}
	for name, value := range wantHeaders {
		wantLine := name + ": " + value
		if !lineSet[wantLine] {
			t.Fatalf("missing wire header %q in %v", wantLine, lines)
		}
	}
	for _, forbidden := range []string{"X-Apple-I-Md:", "X-Apple-I-Md-M:", "X-Apple-I-Md-Lu:", "X-Apple-I-Md-Rinfo:", "X-Apple-I-Srl-No:", "X-Mme-Client-Info:", "X-Apple-Ak-Context-Type:"} {
		for _, line := range lines {
			if strings.HasPrefix(line, forbidden) {
				t.Fatalf("unexpected canonicalized wire header %q in %v", line, lines)
			}
		}
	}
}

func TestSetHeaderWorksOverHttp2(t *testing.T) {
	wantHeaders := map[string]string{
		"X-Apple-I-MD":            "md-val",
		"X-Apple-I-MD-M":          "mdm-val",
		"X-Apple-I-MD-LU":         "lu-val",
		"X-Apple-I-MD-RINFO":      "17106176",
		"X-Apple-I-SRL-NO":        "C02000000000",
		"X-MMe-Client-Info":       "<MacBookPro18,1>",
		"X-Apple-AK-Context-Type": "itunesstore",
	}
	server, _ := localServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		for name, value := range wantHeaders {
			if got := r.Header.Get(name); got != value {
				http.Error(w, "mismatch "+name+"="+got, http.StatusBadRequest)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	})
	client := localClient(t, server)
	req, err := http.NewRequestWithContext(WithProfile(context.Background(), AuthKit), http.MethodPost, server.URL, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range wantHeaders {
		SetHeader(req.Header, name, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 2 {
		t.Fatalf("status=%d protoMajor=%d, want 200 over HTTP/2", resp.StatusCode, resp.ProtoMajor)
	}
}
