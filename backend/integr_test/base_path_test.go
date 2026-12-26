package integration_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"howett.net/plist"

	"appleseum/backend/internal/account"
	server "appleseum/backend/internal/app"
	"appleseum/backend/internal/wire"
)

const (
	testBasePath = "/QNCCxnoSGmzp"
)

func newBaseApp(t *testing.T, public, reverseProxy bool, basePath string) *server.App {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	html := []byte(`<!doctype html>
<html lang="en">
  <head>
    <meta name="appleseum-base" content="" />
    <link rel="icon" href="/favicon.png" />
    <link rel="icon" href="/logo.svg" />
    <link rel="stylesheet" href="./assets/app-123.css" />
  </head>
  <body>
    <script type="module" src="./assets/app-123.js"></script>
  </body>
</html>`)
	web := fstest.MapFS{
		"index.html":         {Data: html},
		"available":          {Data: html},
		"assets/app-123.js":  {Data: []byte("console.log('ok')")},
		"assets/app-123.css": {Data: []byte("body{}")},
		"favicon.png":        {Data: []byte("png")},
		"logo.svg":           {Data: []byte("<svg></svg>")},
	}
	app, err := newTestServer(server.Config{
		DataDir:      dir,
		Public:       public,
		ReverseProxy: reverseProxy,
		UrlPrefix:    basePath,
		Admin:        true,
		Web:          web,
		Apple: &testApple{signIn: func(_ context.Context, login, password, code string) (account.Session, error) {
			return &fakeApple{owner: strings.Split(login, "@")[0]}, nil
		}},
		Artwork: func(context.Context, string) ([]byte, error) { return testIcon(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func publicBaseApp(t *testing.T) (*server.App, *httptest.Server) {
	t.Helper()
	app := newBaseApp(t, true, false, testBasePath)
	ts := httptest.NewTLSServer(app.Handler())
	t.Cleanup(func() { ts.Close(); app.Close() })
	return app, ts
}

func noRedirectClient(ts *httptest.Server) *http.Client {
	copy := *ts.Client()
	copy.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &copy
}

func TestBasePathRejectsRootAndSiblingPaths(t *testing.T) {
	_, ts := publicBaseApp(t)
	client := noRedirectClient(ts)

	for _, path := range []string{"/", "/api/state", "/api/health", testBasePath + "2", testBasePath + "2/api/state", "/manifests/00000000-0000-4000-8000-000000000001.plist"} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Host = publicHost
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", path, resp.StatusCode)
		}
	}

	req, _ := http.NewRequest(http.MethodPost, ts.URL+testBasePath, nil)
	req.Host = publicHost
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("POST %s = %d, want 404", testBasePath, resp.StatusCode)
	}
}

func TestBasePathRedirectsAndRewritesHtmlAndCookies(t *testing.T) {
	_, ts := publicBaseApp(t)
	client := noRedirectClient(ts)

	req, _ := http.NewRequest(http.MethodGet, ts.URL+testBasePath+"?foo=bar", nil)
	req.Host = publicHost
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != testBasePath+"/?foo=bar" {
		t.Fatalf("exact basePath redirect = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	for _, path := range []string{testBasePath + "/", testBasePath + "/available"} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Host = publicHost
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d", path, resp.StatusCode)
		}
		html := string(raw)
		for _, want := range []string{
			`<meta name="appleseum-base" content="` + testBasePath + `"`,
			`href="` + testBasePath + `/favicon.png"`,
			`href="` + testBasePath + `/logo.svg"`,
			`href="` + testBasePath + `/assets/app-123.css"`,
			`src="` + testBasePath + `/assets/app-123.js"`,
		} {
			if !strings.Contains(html, want) {
				t.Fatalf("GET %s missing %q in:\n%s", path, want, html)
			}
		}
		if strings.Contains(html, testBasePath+testBasePath) {
			t.Fatalf("GET %s double-prefixed basePath:\n%s", path, html)
		}
		if resp.Header.Get("Content-Security-Policy") == "" {
			t.Fatalf("GET %s missing CSP header", path)
		}
	}

	req, _ = http.NewRequest(http.MethodGet, ts.URL+testBasePath+"/unknown-route", nil)
	req.Host = publicHost
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != testBasePath+"/" {
		t.Fatalf("unknown page redirect = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	req, _ = http.NewRequest(http.MethodGet, ts.URL+testBasePath+"/api/state", nil)
	req.Host = publicHost
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "__Secure-appleseum" {
			sessionCookie = c
		}
		if c.Name == "__Host-appleseum" {
			t.Fatal("subpath mode must not emit __Host-appleseum cookie")
		}
	}
	if sessionCookie == nil || sessionCookie.Path != testBasePath || !sessionCookie.Secure || !sessionCookie.HttpOnly {
		t.Fatalf("unexpected session cookie: %+v", sessionCookie)
	}
}

func TestBasePathApiUrlsAndDeliveryManifest(t *testing.T) {
	_, ts := publicBaseApp(t)
	b := newBrowserAtBase(t, ts, testBasePath)
	b.request("POST", testBasePath+"/api/login", wire.LoginRequest{Email: "artwork@example.test", Password: "fixture", Remember: true}, http.StatusOK, nil)

	item := downloadAtBase(b, testBasePath, "1")
	if !strings.HasPrefix(item.Icon, testBasePath+"/api/icons/") {
		t.Fatalf("library item icon not prefixed: %q", item.Icon)
	}
	b.request("GET", item.Icon, nil, http.StatusOK, nil)

	var catalog wire.CatalogPage
	b.request("GET", testBasePath+"/api/catalog?limit=40", nil, http.StatusOK, &catalog)
	var appOneIcon string
	for _, entry := range catalog.Items {
		if entry.Id == "1" {
			appOneIcon = entry.Icon
			break
		}
	}
	if !strings.HasPrefix(appOneIcon, testBasePath+"/api/icons/") {
		t.Fatalf("catalog app 1 icon not prefixed: %q", appOneIcon)
	}

	var exported wire.FileExport
	b.request("POST", testBasePath+"/api/library/export", wire.ExportRequest{Ids: []string{item.Id}, Mode: wire.ExportPortable}, http.StatusCreated, &exported)
	if !strings.HasPrefix(exported.Url, testBasePath+"/api/library/exports/") {
		t.Fatalf("export URL not prefixed: %q", exported.Url)
	}
	b.request("GET", exported.Url, nil, http.StatusOK, nil)

	var hosting wire.Hosting
	b.request("POST", testBasePath+"/api/hostings", wire.Selection{Ids: []string{item.Id}}, http.StatusCreated, &hosting)
	link, err := url.Parse(hosting.Url)
	if err != nil {
		t.Fatal(err)
	}
	manifestUrl, err := url.Parse(link.Query().Get("url"))
	if err != nil || manifestUrl.Scheme != "https" || manifestUrl.Host != publicHost || !strings.HasPrefix(manifestUrl.Path, testBasePath+"/manifests/") {
		t.Fatalf("wrong prefixed manifest URL: %v (%v)", manifestUrl, err)
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+manifestUrl.Path, nil)
	req.Host = publicHost
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("manifest GET %s = %d", manifestUrl.Path, resp.StatusCode)
	}

	var manifest struct {
		Items []struct {
			Assets []struct {
				Url string `plist:"url"`
			} `plist:"assets"`
		} `plist:"items"`
	}
	if _, err = plist.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	ipaUrl, err := url.Parse(manifest.Items[0].Assets[0].Url)
	if err != nil || !strings.HasPrefix(ipaUrl.Path, testBasePath+"/packages/") {
		t.Fatalf("wrong prefixed IPA URL in manifest: %v (%v)", ipaUrl, err)
	}

	req, _ = http.NewRequest(http.MethodGet, ts.URL+ipaUrl.Path, nil)
	req.Host = publicHost
	req.Header.Set("Range", "bytes=0-9")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	chunk, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || len(chunk) != 10 {
		t.Fatalf("prefixed IPA range download = %d len=%d", resp.StatusCode, len(chunk))
	}

	// Logout clears __Secure-appleseum with Path=testBasePath.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+testBasePath+"/api/logout", nil)
	req.Host = publicHost
	req.Header.Set("Origin", "https://"+publicHost)
	req.Header.Set("X-CSRF-Token", b.csrf)
	resp, err = b.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout = %d", resp.StatusCode)
	}
	var cleared *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "__Secure-appleseum" {
			cleared = c
		}
	}
	if cleared == nil || cleared.Path != testBasePath || cleared.MaxAge != -1 {
		t.Fatalf("logout did not clear subpath cookie cleanly: %+v", cleared)
	}
}

func newBrowserAtBase(t *testing.T, ts *httptest.Server, basePath string) *browser {
	t.Helper()
	copy := *ts.Client()
	client := &copy
	jar, _ := cookiejar.New(nil)
	client.Jar = jar
	client.Timeout = 5 * time.Second
	key := make([]byte, 32)
	rand.Read(key)
	b := &browser{t: t, server: ts, client: client, key: base64.RawURLEncoding.EncodeToString(key)}
	var state wire.State
	b.request("GET", basePath+"/api/state", nil, http.StatusOK, &state)
	b.csrf = state.Csrf
	return b
}

func downloadAtBase(b *browser, basePath, id string) wire.LibraryItem {
	b.t.Helper()
	return waitDownloadAtBase(b.t, b.request, basePath, id, true)
}

func waitDownloadAtBase(t *testing.T, req func(method, path string, input any, status int, target any) []byte, basePath, id string, needIcon bool) wire.LibraryItem {
	t.Helper()
	req("POST", basePath+"/api/catalog/refresh", nil, http.StatusAccepted, nil)
	deadline := time.Now().Add(5 * time.Second)
	for {
		var st wire.State
		req("GET", basePath+"/api/state", nil, http.StatusOK, &st)
		if st.Catalog.Status != "loading" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("catalog did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	req("POST", basePath+"/api/downloads", wire.DownloadRequest{Selection: wire.Selection{Ids: []string{id}}}, http.StatusAccepted, nil)
	deadline = time.Now().Add(5 * time.Second)
	for {
		var page wire.LibraryPage
		req("GET", basePath+"/api/library", nil, http.StatusOK, &page)
		for _, item := range page.Items {
			if item.AppId == id && item.Status == "done" && (!needIcon || item.Icon != "") {
				return item
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("download did not finish: %+v", page.Items)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLocalReverseProxyModeWithUrlPrefix(t *testing.T) {
	app := newBaseApp(t, false, true, "/secret123")
	ts := httptest.NewServer(app.Handler())
	defer func() { ts.Close(); app.Close() }()

	b := &browser{t: t, server: ts, client: ts.Client()}
	var state wire.State
	b.request("GET", "/secret123/api/state", nil, http.StatusOK, &state)
	if state.Mode.Public || !state.Mode.ReverseProxy {
		t.Fatalf("unexpected mode: %+v", state.Mode)
	}
	b.csrf = state.Csrf

	// Origin: http:// must be rejected (403) because ReverseProxy expects external HTTPS.
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/secret123/api/preferences", strings.NewReader(`{"language":"ru","theme":"dark"}`))
	req.Host = publicHost
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", b.csrf)
	req.Header.Set("Origin", "http://"+publicHost)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("PUT with http origin = %d, want 403", resp.StatusCode)
	}

	// Origin: https:// succeeds without session cookies or X-Session-Key.
	b.request("POST", "/secret123/api/login", wire.LoginRequest{Email: "artwork@example.test", Password: "fixture", Remember: true}, http.StatusOK, nil)
	item := downloadAtBase(b, "/secret123", "1")

	var hosting wire.Hosting
	b.request("POST", "/secret123/api/hostings", wire.Selection{Ids: []string{item.Id}}, http.StatusCreated, &hosting)
	link, err := url.Parse(hosting.Url)
	if err != nil {
		t.Fatal(err)
	}
	manifestUrl, err := url.Parse(link.Query().Get("url"))
	if err != nil || manifestUrl.Scheme != "https" || manifestUrl.Host != publicHost || !strings.HasPrefix(manifestUrl.Path, "/secret123/manifests/") {
		t.Fatalf("unexpected manifest URL: %v (%v)", manifestUrl, err)
	}

	// Both manifests and packages are served on the single Handler().
	req, _ = http.NewRequest(http.MethodGet, ts.URL+manifestUrl.Path, nil)
	req.Host = publicHost
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("manifest GET %s = %d", manifestUrl.Path, resp.StatusCode)
	}
	var manifest struct {
		Items []struct {
			Assets []struct {
				Url string `plist:"url"`
			} `plist:"assets"`
		} `plist:"items"`
	}
	if _, err = plist.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	ipaUrl, err := url.Parse(manifest.Items[0].Assets[0].Url)
	if err != nil || ipaUrl.Scheme != "https" || ipaUrl.Host != publicHost || !strings.HasPrefix(ipaUrl.Path, "/secret123/packages/") {
		t.Fatalf("unexpected IPA URL in manifest: %v (%v)", ipaUrl, err)
	}
	req, _ = http.NewRequest(http.MethodGet, ts.URL+ipaUrl.Path, nil)
	req.Host = publicHost
	req.Header.Set("Range", "bytes=0-9")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	chunk, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || len(chunk) != 10 {
		t.Fatalf("prefixed IPA range download = %d len=%d", resp.StatusCode, len(chunk))
	}
}

func TestLocalModeUrlPrefixOnHandlerAndDistribution(t *testing.T) {
	app := newBaseApp(t, false, false, "/localapp")
	httpTs := httptest.NewServer(app.Handler())
	distTs := httptest.NewTLSServer(app.Distribution())
	h := &harness{app: app, http: httpTs, dist: distTs, client: httpTs.Client()}
	defer h.close()

	// Direct unprefixed manifest path on Distribution() must 404.
	req, _ := http.NewRequest(http.MethodGet, distTs.URL+"/manifests/00000000-0000-4000-8000-000000000001.plist", nil)
	req.Host = "127.0.0.1"
	resp, err := distTs.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unprefixed manifest GET = %d, want 404", resp.StatusCode)
	}

	var state wire.State
	h.request(t, "GET", "/localapp/api/state", nil, http.StatusOK, &state)
	if state.Mode.Public || state.Mode.ReverseProxy {
		t.Fatalf("unexpected mode: %+v", state.Mode)
	}
	h.csrf = state.Csrf

	reqFn := func(method, path string, input any, status int, target any) []byte {
		return h.request(t, method, path, input, status, target)
	}
	h.request(t, "POST", "/localapp/api/login", wire.LoginRequest{Email: "local@example.test", Password: "fixture", Remember: true}, http.StatusOK, nil)
	item := waitDownloadAtBase(t, reqFn, "/localapp", "1", false)

	var hosting wire.Hosting
	h.request(t, "POST", "/localapp/api/hostings", wire.Selection{Ids: []string{item.Id}}, http.StatusCreated, &hosting)
	link, err := url.Parse(hosting.Url)
	if err != nil {
		t.Fatal(err)
	}
	manifestUrl, err := url.Parse(link.Query().Get("url"))
	if err != nil || !strings.HasPrefix(manifestUrl.Path, "/localapp/manifests/") {
		t.Fatalf("unexpected local prefixed manifest URL: %v (%v)", manifestUrl, err)
	}
	req, _ = http.NewRequest(http.MethodGet, distTs.URL+manifestUrl.Path, nil)
	req.Host = "127.0.0.1"
	resp, err = distTs.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("prefixed Distribution GET %s = %d", manifestUrl.Path, resp.StatusCode)
	}
}
