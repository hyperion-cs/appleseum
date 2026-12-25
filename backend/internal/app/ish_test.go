package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hyperion-cs/appleseum/applekit/hosting"
	"howett.net/plist"

	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/wire"
)

func TestIshLocalInstallationHttpFlow(t *testing.T) {
	const (
		hostingId = "00000000-0000-4000-8000-000000000001"
		file      = "00000000-0000-4000-8000-000000000002"
	)

	for _, tc := range []struct {
		name     string
		resolver hosting.Resolver
	}{
		{name: "nip", resolver: hosting.Nip},
		{name: "auto_fallback", resolver: hosting.Auto},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := dataDir(t)
			hosts := (hosting.Config{Resolver: tc.resolver, Ish: true, LocalHosts: []string{"localhost", "127.0.0.1"}}).Hosts()
			alias := hosts[len(hosts)-1]
			// Installation links name the HTTP port, so it must be known before the server starts.
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			_, httpPort, _ := net.SplitHostPort(listener.Addr().String())
			s, err := New(Config{Resolver: tc.resolver, Ish: true, DataDir: dir, Hosts: hosts, HttpPort: httpPort})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			db := database(t, dir)
			payload := []byte("synthetic package payload")
			if err := os.WriteFile(filepath.Join(dir, "packages", file+".ipa"), payload, 0o600); err != nil {
				t.Fatal(err)
			}
			for _, query := range []string{
				"INSERT INTO accounts(anch,vault) VALUES('fixture',X'')",
				fmt.Sprintf("INSERT INTO packages(id,account_anch,app_id,name,created_at,bundle,version,size) VALUES('%s','fixture',1,'Synthetic app','2026-01-01','test.example.app','1',%d)", file, len(payload)),
				fmt.Sprintf("INSERT INTO hostings(id,created_at) VALUES('%s','2026-01-01')", hostingId),
				fmt.Sprintf("INSERT INTO hosting_packages(hosting_id,package_id) VALUES('%s','%s')", hostingId, file),
			} {
				if _, err := db.Exec(query); err != nil {
					t.Fatal(err)
				}
			}
			front := httptest.NewUnstartedServer(s.Handler())
			front.Listener.Close()
			front.Listener = listener
			front.Start()
			defer front.Close()
			token := csrf(t, s)
			tlsServer := httptest.NewUnstartedServer(s.Distribution())
			tlsServer.TLS, err = hosting.Tls(hosts)
			if err != nil {
				t.Fatal(err)
			}
			certificate, err := tlsServer.TLS.GetCertificate(&tls.ClientHelloInfo{})
			if err != nil {
				t.Fatal(err)
			}
			tlsServer.TLS.Certificates = []tls.Certificate{*certificate}
			tlsServer.StartTLS()
			defer tlsServer.Close()
			client := tlsServer.Client()
			client.Transport.(*http.Transport).TLSClientConfig.ServerName = alias
			r, _ := http.NewRequest("GET", tlsServer.URL+"/manifests/"+hostingId+".plist", nil)
			r.Host = net.JoinHostPort(alias, "8443")
			response, err := client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			var manifest struct {
				Items []struct {
					Assets []struct {
						Url string `plist:"url"`
					} `plist:"assets"`
				} `plist:"items"`
			}
			if _, err := plist.Unmarshal(body, &manifest); err != nil || response.StatusCode != 200 || len(manifest.Items) != 1 || len(manifest.Items[0].Assets) != 1 {
				t.Fatalf("manifest status=%d parse=%v", response.StatusCode, err)
			}
			ipa := manifest.Items[0].Assets[0].Url
			if !strings.HasPrefix(ipa, front.URL+"/packages/") {
				t.Fatalf("IPA must use numeric HTTP endpoint: %s", ipa)
			}
			for _, method := range []string{"GET", "HEAD"} {
				r, _ := http.NewRequest(method, ipa, nil)
				r.Header.Set("Range", "bytes=0-3")
				response, err := front.Client().Do(r)
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(response.Body)
				response.Body.Close()
				if response.StatusCode != 206 || method == "GET" && string(body) != string(payload[:4]) || method == "HEAD" && len(body) != 0 {
					t.Fatalf("%s IPA status=%d body=%q", method, response.StatusCode, body)
				}
			}
			for _, host := range []string{alias, net.JoinHostPort(alias, httpPort), strings.ToUpper(alias) + ".", net.JoinHostPort(strings.ToUpper(alias)+".", "8443")} {
				for _, path := range []string{"/", "/api/state", "/api/library", "/api/library/export", "/api/hostings", "/packages/" + hostingId + "/" + file + ".ipa", "/manifests/" + hostingId + ".plist"} {
					for _, method := range []string{"GET", "HEAD", "POST"} {
						r, _ := http.NewRequest(method, front.URL+path, strings.NewReader("{}"))
						r.Host = host
						r.Header.Set("Content-Type", "application/json")
						r.Header.Set("X-CSRF-Token", token)
						r.Header.Set("Origin", "http://"+host)
						r.Header.Set("X-Forwarded-Proto", "https")
						response, err := front.Client().Do(r)
						if err != nil {
							t.Fatal(err)
						}
						response.Body.Close()
						want := 400
						if strings.HasPrefix(path, "/packages/") {
							want = 404
						}
						if response.StatusCode != want {
							t.Fatalf("HTTP accepted alias: %s %s Host=%s returned %d, want %d", method, path, host, response.StatusCode, want)
						}
					}
				}
				for _, path := range []string{"/manifests/" + hostingId + ".plist", "/packages/" + hostingId + "/" + file + ".ipa", "/api/state", "/"} {
					for _, method := range []string{"GET", "HEAD"} {
						r, _ := http.NewRequest(method, tlsServer.URL+path, nil)
						r.Host = host
						response, err := client.Do(r)
						if err != nil {
							t.Fatal(err)
						}
						response.Body.Close()
						want := 404
						if strings.HasPrefix(path, "/manifests/") {
							want = 200
						}
						if response.StatusCode != want {
							t.Fatalf("HTTPS alias scope: %s %s Host=%s returned %d, want %d", method, path, host, response.StatusCode, want)
						}
					}
				}
			}
			// The distribution handler must require actual TLS, not a forwarded scheme.
			r = httptest.NewRequest("GET", "http://"+alias+"/manifests/"+hostingId+".plist", nil)
			r.Header.Set("X-Forwarded-Proto", "https")
			w := httptest.NewRecorder()
			s.Distribution().ServeHTTP(w, r)
			if w.Code != 404 {
				t.Fatalf("plain HTTP distribution accepted alias: %d", w.Code)
			}
			for _, host := range []string{"7f000002.nip.io", "attacker." + alias, alias + ".attacker.example.test"} {
				r, _ := http.NewRequest("GET", tlsServer.URL+"/manifests/"+hostingId+".plist", nil)
				r.Host = host
				response, err := client.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				response.Body.Close()
				if response.StatusCode != 404 {
					t.Fatalf("HTTPS manifest accepted unlisted alias %s: %d", host, response.StatusCode)
				}
			}
			for _, host := range []string{"127.0.0.1", "localhost"} {
				r, _ := http.NewRequest("GET", front.URL+"/api/state", nil)
				r.Host = host
				response, err := front.Client().Do(r)
				if err != nil {
					t.Fatal(err)
				}
				response.Body.Close()
				if response.StatusCode != 200 {
					t.Fatalf("local HTTP API rejected %s: %d", host, response.StatusCode)
				}
			}
			for _, host := range []string{"unlisted.example.test", "attacker.example.test"} {
				r := httptest.NewRequest("GET", "http://"+host+"/api/health", nil)
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				if w.Code == 200 {
					t.Fatalf("accepted unlisted alias %s", host)
				}
			}
		})
	}
}

func TestIshRejectsPublicBeforeOpeningStorage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "unused")
	_, err := New(Config{Ish: true, Public: true, DataDir: dir})
	if err == nil || err.Error() != "--public is not supported in iSH" {
		t.Fatalf("unexpected public mode error: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("iSH public mode touched storage")
	}
}

func TestBonjourHostPolicyAndCertificate(t *testing.T) {
	for _, tc := range []struct {
		name     string
		resolver hosting.Resolver
	}{
		{name: "default", resolver: ""},
		{name: "bonjour", resolver: hosting.Bonjour},
		{name: "auto", resolver: hosting.Auto},
		{name: "webrtc", resolver: hosting.Webrtc},
		{name: "nip", resolver: hosting.Nip},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := hosting.Config{Ish: true, Resolver: tc.resolver, BonjourName: "phone-example.local", LocalHosts: []string{"localhost", "127.0.0.1"}}
			hosts := config.Hosts()
			service, err := New(Config{Ish: true, Resolver: tc.resolver, DataDir: dataDir(t), Hosts: hosts, BonjourName: config.BonjourName})
			if err != nil {
				t.Fatal(err)
			}
			defer service.Close()
			for _, host := range []string{"phone-example.local", "PHONE-EXAMPLE.LOCAL.", "phone-example.local:8080"} {
				request := httptest.NewRequest("GET", "http://"+host+"/api/health", nil)
				response := httptest.NewRecorder()
				service.Handler().ServeHTTP(response, request)
				if response.Code != http.StatusOK {
					t.Fatalf("Bonjour Host %s: status %d", host, response.Code)
				}
			}
			for _, host := range []string{"other.local", "phone-example.local.attacker.test", "7f000001.nip.io"} {
				request := httptest.NewRequest("GET", "http://"+host+"/api/health", nil)
				response := httptest.NewRecorder()
				service.Handler().ServeHTTP(response, request)
				if response.Code == http.StatusOK {
					t.Fatalf("unlisted Host %s was accepted", host)
				}
			}
			certificate, err := hosting.Tls(hosts)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := certificate.GetCertificate(&tls.ClientHelloInfo{ServerName: config.BonjourName})
			if err != nil {
				t.Fatal(err)
			}
			leaf, err := x509.ParseCertificate(encoded.Certificate[0])
			if err != nil {
				t.Fatal(err)
			}
			if err := leaf.VerifyHostname(config.BonjourName); err != nil {
				t.Fatal(err)
			}
			if err := leaf.VerifyHostname("other.local"); err == nil {
				t.Fatal("certificate covers an unlisted Bonjour name")
			}
		})
	}
}

func TestWebrtcPrepareManifestAndCsp(t *testing.T) {
	const (
		hostingId  = "00000000-0000-4000-8000-000000000011"
		fileId     = "00000000-0000-4000-8000-000000000012"
		webrtcHost = "12345678-1234-4123-8123-123456789abc.local"
	)
	logPath := filepath.Join(t.TempDir(), "debug.log")
	stopLog, err := rawlog.Start(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer stopLog()

	dir := dataDir(t)
	hosts := (hosting.Config{Resolver: hosting.Auto, Ish: true, LocalHosts: []string{"localhost", "127.0.0.1", "192.168.50.10"}}).Hosts()
	s, err := New(Config{Resolver: hosting.Auto, Ish: true, DataDir: dir, Hosts: hosts, HttpPort: "8080", ManifestPort: "8443"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	db := database(t, dir)
	payload := []byte("synthetic package payload")
	if err := os.WriteFile(filepath.Join(dir, "packages", fileId+".ipa"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"INSERT INTO accounts(anch,vault) VALUES('fixture',X'')",
		fmt.Sprintf("INSERT INTO packages(id,account_anch,app_id,name,created_at,bundle,version,size) VALUES('%s','fixture',1,'Synthetic app','2026-01-01','test.example.app','1',%d)", fileId, len(payload)),
		fmt.Sprintf("INSERT INTO hostings(id,created_at) VALUES('%s','2026-01-01')", hostingId),
		fmt.Sprintf("INSERT INTO hosting_packages(hosting_id,package_id) VALUES('%s','%s')", hostingId, fileId),
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "http://"+webrtcHost+":8080/api/hostings/"+hostingId+"/prepare", nil)
	req.RemoteAddr = "192.168.50.10:12345"
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("192.168.50.10"), Port: 8_080}))
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	out := httptest.NewRecorder()
	s.Handler().ServeHTTP(out, req)
	if out.Code != http.StatusOK || out.Header().Get("Access-Control-Allow-Origin") != "http://127.0.0.1:8080" {
		t.Fatalf("webrtc prepare = %d headers=%v body=%s", out.Code, out.Header(), out.Body.String())
	}
	var prepared wire.HostingPrepared
	if err := json.Unmarshal(out.Body.Bytes(), &prepared); err != nil || !strings.Contains(prepared.Url, webrtcHost+"%3A8443") {
		t.Fatalf("prepared url = %+v, err=%v", prepared, err)
	}

	// Wrong origin and non-same-device peer are rejected.
	badOrigin := httptest.NewRequest(http.MethodPost, "http://"+webrtcHost+":8080/api/hostings/"+hostingId+"/prepare", nil)
	badOrigin.RemoteAddr = "127.0.0.1:12345"
	badOrigin = badOrigin.WithContext(context.WithValue(badOrigin.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8_080}))
	badOrigin.Header.Set("Origin", "http://evil.example.test:8080")
	badOriginOut := httptest.NewRecorder()
	s.Handler().ServeHTTP(badOriginOut, badOrigin)
	if badOriginOut.Code != http.StatusForbidden {
		t.Fatalf("wrong origin status = %d, want 403", badOriginOut.Code)
	}

	badPeer := httptest.NewRequest(http.MethodPost, "http://"+webrtcHost+":8080/api/hostings/"+hostingId+"/prepare", nil)
	badPeer.RemoteAddr = "192.168.50.11:12345"
	badPeer = badPeer.WithContext(context.WithValue(badPeer.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("192.168.50.10"), Port: 8_080}))
	badPeer.Header.Set("Origin", "http://127.0.0.1:8080")
	badPeerOut := httptest.NewRecorder()
	s.Handler().ServeHTTP(badPeerOut, badPeer)
	if badPeerOut.Code != http.StatusForbidden {
		t.Fatalf("foreign peer status = %d, want 403", badPeerOut.Code)
	}

	// WebRTC host is rejected on non-manifest HTTP routes and on HTTPS from another device.
	for _, target := range []string{"/api/state", "/packages/" + hostingId + "/" + fileId + ".ipa", "/manifests/" + hostingId + ".plist"} {
		plainReq := httptest.NewRequest(http.MethodGet, "http://"+webrtcHost+":8080"+target, nil)
		plainReq.RemoteAddr = "127.0.0.1:12345"
		plainOut := httptest.NewRecorder()
		s.Handler().ServeHTTP(plainOut, plainReq)
		if plainOut.Code == http.StatusOK {
			t.Fatalf("plain HTTP accepted WebRTC host on %s", target)
		}
	}

	tlsServer := httptest.NewUnstartedServer(s.Distribution())
	tlsServer.TLS, err = hosting.Tls(hosts)
	if err != nil {
		t.Fatal(err)
	}
	tlsServer.StartTLS()
	defer tlsServer.Close()

	manifestReq, _ := http.NewRequest(http.MethodGet, tlsServer.URL+"/manifests/"+hostingId+".plist", nil)
	manifestReq.Host = webrtcHost + ":8443"
	manifestResp, err := tlsServer.Client().Do(manifestReq)
	if err != nil {
		t.Fatal(err)
	}
	manifestBody, _ := io.ReadAll(manifestResp.Body)
	manifestResp.Body.Close()
	if manifestResp.StatusCode != http.StatusOK {
		t.Fatalf("HTTPS manifest via WebRTC host = %d", manifestResp.StatusCode)
	}
	var doc struct {
		Items []struct {
			Assets []struct {
				Url string `plist:"url"`
			} `plist:"assets"`
		} `plist:"items"`
	}
	if _, err := plist.Unmarshal(manifestBody, &doc); err != nil || len(doc.Items) != 1 || len(doc.Items[0].Assets) != 1 {
		t.Fatalf("manifest parse: %v", err)
	}
	if got := doc.Items[0].Assets[0].Url; got != "http://127.0.0.1:8080/packages/"+hostingId+"/"+fileId+".ipa" {
		t.Fatalf("manifest IPA URL = %q, want 127.0.0.1", got)
	}

	// Non-same-device request to Distribution must reject <uuid>.local.
	foreignManifestReq := httptest.NewRequest(http.MethodGet, "https://"+webrtcHost+":8443/manifests/"+hostingId+".plist", nil)
	foreignManifestReq.TLS = &tls.ConnectionState{}
	foreignManifestReq.RemoteAddr = "192.168.50.11:12345"
	foreignManifestReq = foreignManifestReq.WithContext(context.WithValue(foreignManifestReq.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("192.168.50.10"), Port: 8_443}))
	foreignOut := httptest.NewRecorder()
	s.Distribution().ServeHTTP(foreignOut, foreignManifestReq)
	if foreignOut.Code != http.StatusNotFound {
		t.Fatalf("foreign HTTPS manifest with WebRTC host = %d, want 404", foreignOut.Code)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "webrtc host verified host="+fmt.Sprintf("%q", webrtcHost)) {
		t.Fatalf("raw debug log missing verified WebRTC host:\n%s", raw)
	}

	// CSP allows http://*.local:<port> only when WebrtcEnabled().
	for _, tc := range []struct {
		name      string
		cfg       Config
		wantLocal bool
	}{
		{"ish auto without bonjour", Config{Ish: true, Resolver: hosting.Auto, HttpPort: "8080"}, true},
		{"ish strict webrtc", Config{Ish: true, Resolver: hosting.Webrtc, HttpPort: "8080"}, true},
		{"ish auto with bonjour", Config{Ish: true, Resolver: hosting.Auto, BonjourName: "phone.local", HttpPort: "8080"}, false},
		{"ish nip", Config{Ish: true, Resolver: hosting.Nip, HttpPort: "8080"}, false},
		{"desktop", Config{Ish: false, HttpPort: "8080"}, false},
		{"public", Config{Public: true, HttpPort: "8080"}, false},
	} {
		t.Run("csp/"+tc.name, func(t *testing.T) {
			cfg := tc.cfg
			cfg.DataDir = dataDir(t)
			cfg.Hosts = []string{"localhost", "127.0.0.1"}
			srv, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/health", nil)
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, r)
			csp := w.Header().Get("Content-Security-Policy")
			hasLocal := strings.Contains(csp, "connect-src 'self' http://*.local:8080")
			if hasLocal != tc.wantLocal {
				t.Fatalf("CSP = %q, wantLocal=%t", csp, tc.wantLocal)
			}
		})
	}
}

func TestCanceledRequestDoesNotReturnStorageFailed(t *testing.T) {
	t.Run("local_unlock", func(t *testing.T) {
		a := newApp(t, dataDir(t), false)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/state", nil).WithContext(ctx)
		out := httptest.NewRecorder()
		a.Handler().ServeHTTP(out, req)
		if out.Code == http.StatusInternalServerError || out.Body.Len() != 0 {
			t.Fatalf("canceled local request: status=%d body=%q", out.Code, out.Body.String())
		}
	})

	t.Run("public_admit", func(t *testing.T) {
		a := newApp(t, dataDir(t), true)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/state", nil).WithContext(ctx)
		out := httptest.NewRecorder()
		a.Handler().ServeHTTP(out, req)
		if out.Code == http.StatusInternalServerError || out.Body.Len() != 0 {
			t.Fatalf("canceled public request: status=%d body=%q", out.Code, out.Body.String())
		}
	})

	t.Run("webrtc_prepare", func(t *testing.T) {
		const (
			webrtcHost = "12345678-1234-4123-8123-123456789abc.local"
			hostingId  = "00000000-0000-4000-8000-000000000001"
		)
		srv, err := New(Config{
			DataDir:      dataDir(t),
			Ish:          true,
			Resolver:     hosting.Webrtc,
			Hosts:        []string{"localhost", "127.0.0.1"},
			HttpPort:     "8080",
			ManifestPort: "8443",
		})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		ctx = context.WithValue(ctx, http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8_080})
		req := httptest.NewRequest(http.MethodPost, "http://"+webrtcHost+":8080/api/hostings/"+hostingId+"/prepare", nil).WithContext(ctx)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		out := httptest.NewRecorder()
		srv.Handler().ServeHTTP(out, req)
		if out.Code == http.StatusInternalServerError || out.Body.Len() != 0 {
			t.Fatalf("canceled webrtc prepare: status=%d body=%q", out.Code, out.Body.String())
		}
	})
}
