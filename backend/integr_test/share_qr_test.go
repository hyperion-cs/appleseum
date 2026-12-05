package integration_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	server "appleseum/backend/internal/app"
	"appleseum/backend/internal/wire"
)

func TestShareQrLocalAndValidation(t *testing.T) {
	t.Run("loopback without remote host returns 204", func(t *testing.T) {
		h := launch(t, t.TempDir(), nil)
		defer h.close()
		id := doImport(t, h.client, importRequest(t, h.http.URL, h.csrf, "file.ipa", importFixture(t, "test.qr.nohost", "QR App")), 201)
		var share wire.Share
		h.request(t, "POST", "/api/shares", wire.Selection{Ids: []string{id}}, 201, &share)
		resp, err := h.client.Get(h.http.URL + "/api/shares/" + share.Id + "/qr")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusNoContent || len(body) != 0 {
			t.Fatalf("status=%d len=%d, want 204 empty", resp.StatusCode, len(body))
		}
	})

	t.Run("loopback with remote host returns SVG and validates inputs", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
			t.Fatal(err)
		}
		app, err := newTestServer(server.Config{
			DataDir:    dir,
			Hosts:      []string{"localhost", "127.0.0.1", "appleseum.local"},
			RemoteHost: "appleseum.local",
		})
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(app.Handler())
		defer func() {
			ts.Close()
			app.Close()
		}()
		jar, _ := cookiejar.New(nil)
		client := &http.Client{Jar: jar, Timeout: 5 * time.Second}
		h := &harness{app: app, http: ts, client: client}
		var state wire.State
		h.request(t, "GET", "/api/state", nil, 200, &state)
		h.csrf = state.Csrf

		id := doImport(t, client, importRequest(t, ts.URL, h.csrf, "file.ipa", importFixture(t, "test.qr.remote", "QR Remote")), 201)
		var share wire.Share
		h.request(t, "POST", "/api/shares", wire.Selection{Ids: []string{id}}, 201, &share)
		installLink, err := url.Parse(share.Url)
		if err != nil {
			t.Fatal(err)
		}
		manifestLink, err := url.Parse(installLink.Query().Get("url"))
		if err != nil || manifestLink.Host != "appleseum.local:8443" {
			t.Fatalf("share manifest URL = %v (%v), want appleseum.local:8443", manifestLink, err)
		}

		getQr := func(path string) (int, string, []byte) {
			t.Helper()
			req, err := http.NewRequest("GET", ts.URL+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = "localhost:8080"
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			return resp.StatusCode, resp.Header.Get("Content-Type"), body
		}

		status, ct, plainSvg := getQr("/api/shares/" + share.Id + "/qr")
		if status != http.StatusOK || !strings.HasPrefix(ct, "image/svg+xml") {
			t.Fatalf("status=%d content-type=%q", status, ct)
		}
		if !bytes.HasPrefix(plainSvg, []byte("<svg ")) || !bytes.Contains(plainSvg, []byte("<path ")) {
			t.Fatalf("unexpected SVG body: %s", plainSvg)
		}

		status, _, tracedSvg := getQr("/api/shares/" + share.Id + "/qr?trace_id=abc1234")
		if status != http.StatusOK || !bytes.HasPrefix(tracedSvg, []byte("<svg ")) {
			t.Fatalf("traced status=%d body=%s", status, tracedSvg)
		}
		if bytes.Equal(plainSvg, tracedSvg) {
			t.Fatal("traced QR SVG matched untraced QR SVG")
		}

		if badStatus, _, _ := getQr("/api/shares/" + share.Id + "/qr?trace_id=invalid!"); badStatus != http.StatusBadRequest {
			t.Fatalf("invalid trace_id status=%d, want 400", badStatus)
		}
		if missingStatus, _, _ := getQr("/api/shares/01900000-0000-7000-8000-000000000000/qr"); missingStatus != http.StatusNotFound {
			t.Fatalf("unknown share status=%d, want 404", missingStatus)
		}
		if invalidIdStatus, _, _ := getQr("/api/shares/not-a-uuid/qr"); invalidIdStatus != http.StatusNotFound {
			t.Fatalf("invalid share id status=%d, want 404", invalidIdStatus)
		}
	})
}

func TestShareQrPublicRespectsShareScope(t *testing.T) {
	_, ts, _ := publicAppWithSharedApps(t, true)
	one, two := newBrowser(t, ts), newBrowser(t, ts)
	one.login("one@example.test", "fixture")
	two.login("two@example.test", "fixture")
	item := one.download("1")
	var share wire.Share
	one.request("POST", "/api/shares", wire.Selection{Ids: []string{item.Id}}, 201, &share)
	svg := one.request("GET", "/api/shares/"+share.Id+"/qr?trace_id=abc1234", nil, 200, nil)
	if !bytes.HasPrefix(svg, []byte("<svg ")) {
		t.Fatalf("unexpected public QR SVG: %s", svg)
	}
	two.request("GET", "/api/shares/"+share.Id+"/qr", nil, 404, nil)
}
