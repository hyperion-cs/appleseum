package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"appleseum/backend/internal/account"
	server "appleseum/backend/internal/app"
	"appleseum/backend/internal/db"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/session"
	"appleseum/backend/internal/wire"
)

func doRawLogJson(t *testing.T, client *http.Client, baseUrl, csrf, method, path string, body any, wantStatus int, out any) {
	t.Helper()
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, baseUrl+path, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s: status=%d want=%d", method, path, resp.StatusCode, wantStatus)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRawLogEndpoints(t *testing.T) {
	t.Run("local mode toggle and download", func(t *testing.T) {
		defer rawlog.ResetStartup()
		defer rawlog.Close()

		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
			t.Fatal(err)
		}
		rawlog.BeginStartup()
		rawlog.Log("startup test marker")

		app, err := newTestServer(server.Config{DataDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		defer app.Close()

		ts := httptest.NewServer(app.Handler())
		defer ts.Close()
		client := ts.Client()
		rawlog.FreezeStartup()

		// Without CSRF, read and file download must be rejected.
		doRawLogJson(t, client, ts.URL, "", http.MethodGet, "/api/rawlog", nil, http.StatusForbidden, nil)
		doRawLogJson(t, client, ts.URL, "", http.MethodGet, "/api/rawlog/file", nil, http.StatusForbidden, nil)

		var state wire.State
		doRawLogJson(t, client, ts.URL, "", http.MethodGet, "/api/state", nil, http.StatusOK, &state)

		var status wire.RawLogStatus
		doRawLogJson(t, client, ts.URL, state.Csrf, http.MethodGet, "/api/rawlog", nil, http.StatusOK, &status)
		if status.Enabled || status.Cli || status.Available || status.Size != 0 {
			t.Fatalf("unexpected initial rawlog status: %+v", status)
		}
		doRawLogJson(t, client, ts.URL, state.Csrf, http.MethodGet, "/api/rawlog/file", nil, http.StatusNotFound, nil)

		doRawLogJson(t, client, ts.URL, state.Csrf, http.MethodPut, "/api/rawlog", wire.RawLogRequest{Enabled: true}, http.StatusOK, &status)
		if !status.Enabled || status.Cli || !status.Available || status.Size <= 0 {
			t.Fatalf("unexpected enabled rawlog status: %+v", status)
		}

		req, err := http.NewRequest(http.MethodGet, ts.URL+"/api/rawlog/file", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-CSRF-Token", state.Csrf)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/rawlog/file status = %d, want 200", resp.StatusCode)
		}
		if got := resp.Header.Get("Content-Disposition"); got != `attachment; filename="debug.log"` {
			t.Fatalf("Content-Disposition = %q", got)
		}
		for _, want := range []string{"raw logging started", "startup test marker", "raw logging enabled from UI"} {
			if !strings.Contains(string(body), want) {
				t.Fatalf("downloaded debug.log missing %q", want)
			}
		}

		doRawLogJson(t, client, ts.URL, state.Csrf, http.MethodPut, "/api/rawlog", wire.RawLogRequest{Enabled: false}, http.StatusOK, &status)
		if status.Enabled || status.Cli || !status.Available || status.Size <= 0 {
			t.Fatalf("unexpected disabled rawlog status: %+v", status)
		}

		// File remains downloadable after stopping recording, and backups are counted and cleared.
		logPath := filepath.Join(dir, "logs", "debug.log")
		if err := os.WriteFile(logPath+".1", []byte("rotated archive\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		doRawLogJson(t, client, ts.URL, state.Csrf, http.MethodGet, "/api/rawlog", nil, http.StatusOK, &status)
		if status.Backups != 1 {
			t.Fatalf("status.Backups = %d, want 1", status.Backups)
		}

		req2, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/rawlog/file", nil)
		req2.Header.Set("X-CSRF-Token", state.Csrf)
		resp2, err := client.Do(req2)
		if err != nil {
			t.Fatal(err)
		}
		resp2.Body.Close()
		if resp2.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/rawlog/file after disable status = %d, want 200", resp2.StatusCode)
		}

		doRawLogJson(t, client, ts.URL, state.Csrf, http.MethodDelete, "/api/rawlog", nil, http.StatusOK, &status)
		if status.Enabled || status.Available || status.Size != 0 || status.Backups != 0 {
			t.Fatalf("unexpected rawlog status after clear: %+v", status)
		}
		doRawLogJson(t, client, ts.URL, state.Csrf, http.MethodGet, "/api/rawlog/file", nil, http.StatusNotFound, nil)
	})

	t.Run("cli mode cannot be disabled from UI", func(t *testing.T) {
		defer rawlog.ResetStartup()
		defer rawlog.Close()

		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
			t.Fatal(err)
		}
		logPath := filepath.Join(dir, "logs", "debug.log")
		if _, err := rawlog.Start(logPath); err != nil {
			t.Fatal(err)
		}

		app, err := newTestServer(server.Config{DataDir: dir, RawLogCli: true})
		if err != nil {
			t.Fatal(err)
		}
		defer app.Close()

		ts := httptest.NewServer(app.Handler())
		defer ts.Close()
		client := ts.Client()

		var state wire.State
		doRawLogJson(t, client, ts.URL, "", http.MethodGet, "/api/state", nil, http.StatusOK, &state)

		var status wire.RawLogStatus
		doRawLogJson(t, client, ts.URL, state.Csrf, http.MethodGet, "/api/rawlog", nil, http.StatusOK, &status)
		if !status.Enabled || !status.Cli || !status.Available || status.Size <= 0 {
			t.Fatalf("unexpected cli rawlog status: %+v", status)
		}

		var errResp wire.Error
		doRawLogJson(t, client, ts.URL, state.Csrf, http.MethodPut, "/api/rawlog", wire.RawLogRequest{Enabled: false}, http.StatusConflict, &errResp)
		if errResp.Code != "action_unavailable" {
			t.Fatalf("error code = %q, want action_unavailable", errResp.Code)
		}
		if !rawlog.Enabled() {
			t.Fatal("cli rawlog was disabled")
		}

		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/rawlog/file", nil)
		req.Header.Set("X-CSRF-Token", state.Csrf)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/rawlog/file in cli mode status = %d, want 200", resp.StatusCode)
		}

		if err := os.WriteFile(logPath+".1", []byte("cli rotated\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		doRawLogJson(t, client, ts.URL, state.Csrf, http.MethodDelete, "/api/rawlog", nil, http.StatusOK, &status)
		if !status.Enabled || !status.Cli || !status.Available || status.Backups != 0 {
			t.Fatalf("unexpected cli rawlog status after clear: %+v", status)
		}
	})

	t.Run("public mode restricts rawlog to service account", func(t *testing.T) {
		defer rawlog.ResetStartup()
		defer rawlog.Close()

		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
			t.Fatal(err)
		}
		app, err := newTestServer(server.Config{
			DataDir: dir,
			Public:  true,
			Apple: &testApple{
				signIn: func(_ context.Context, login, password, code string) (account.Session, error) {
					return &fakeApple{owner: strings.Split(login, "@")[0]}, nil
				},
				open: func(record db.Identity) (account.Session, error) {
					return &fakeApple{owner: record.Owner}, nil
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer app.Close()

		ts := httptest.NewTLSServer(app.Handler())
		defer ts.Close()

		// Without CSRF in public mode, non-service requests must still return 404 rather than 403.
		doRawLogJson(t, ts.Client(), ts.URL, "", http.MethodGet, "/api/rawlog", nil, http.StatusNotFound, nil)
		doRawLogJson(t, ts.Client(), ts.URL, "", http.MethodGet, "/api/rawlog/file", nil, http.StatusNotFound, nil)

		anon := newBrowser(t, ts)
		anon.request(http.MethodGet, "/api/rawlog", nil, http.StatusNotFound, nil)
		anon.request(http.MethodPut, "/api/rawlog", wire.RawLogRequest{Enabled: true}, http.StatusNotFound, nil)
		anon.request(http.MethodDelete, "/api/rawlog", nil, http.StatusNotFound, nil)
		anon.request(http.MethodGet, "/api/rawlog/file", nil, http.StatusNotFound, nil)

		appleUser := newBrowser(t, ts)
		appleUser.login("alice@example.test", "pw")
		appleUser.request(http.MethodGet, "/api/rawlog", nil, http.StatusNotFound, nil)
		appleUser.request(http.MethodPut, "/api/rawlog", wire.RawLogRequest{Enabled: true}, http.StatusNotFound, nil)
		appleUser.request(http.MethodDelete, "/api/rawlog", nil, http.StatusNotFound, nil)
		appleUser.request(http.MethodGet, "/api/rawlog/file", nil, http.StatusNotFound, nil)

		admin := newBrowser(t, ts)
		admin.login(session.ServiceLogin, app.ServicePassword())

		var status wire.RawLogStatus
		admin.request(http.MethodGet, "/api/rawlog", nil, http.StatusOK, &status)
		if status.Enabled || status.Cli || status.Available {
			t.Fatalf("unexpected initial public rawlog status: %+v", status)
		}

		admin.request(http.MethodPut, "/api/rawlog", wire.RawLogRequest{Enabled: true}, http.StatusOK, &status)
		if !status.Enabled || !status.Available || status.Size <= 0 {
			t.Fatalf("unexpected enabled public rawlog status: %+v", status)
		}

		body := admin.request(http.MethodGet, "/api/rawlog/file", nil, http.StatusOK, nil)
		if !strings.Contains(string(body), "raw logging enabled from UI") {
			t.Fatalf("public rawlog download missing expected log line")
		}

		admin.request(http.MethodPut, "/api/rawlog", wire.RawLogRequest{Enabled: false}, http.StatusOK, &status)
		if status.Enabled || !status.Available {
			t.Fatalf("unexpected disabled public rawlog status: %+v", status)
		}
		admin.request(http.MethodDelete, "/api/rawlog", nil, http.StatusOK, &status)
		if status.Enabled || status.Available || status.Backups != 0 {
			t.Fatalf("unexpected public rawlog status after clear: %+v", status)
		}
	})
}
