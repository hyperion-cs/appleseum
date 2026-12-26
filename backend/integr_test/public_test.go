package integration_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"
	"howett.net/plist"

	"appleseum/backend/internal/account"
	server "appleseum/backend/internal/app"
	"appleseum/backend/internal/wire"
)

const (
	publicHost = "apps.example.test:9443"
)

type browser struct {
	t      *testing.T
	server *httptest.Server
	client *http.Client
	key    string
	csrf   string
}

func publicApp(t *testing.T) (*server.App, *httptest.Server, string) {
	t.Helper()
	return publicAppWithSharedApps(t, false)
}

func publicAppWithSharedApps(t *testing.T, shared bool) (*server.App, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0700); err != nil {
		t.Fatal(err)
	}
	app, err := newTestServer(server.Config{DataDir: dir, Public: true, SharedLibrary: shared, Admin: true,
		Apple: &testApple{signIn: func(_ context.Context, login, password, code string) (account.Session, error) {
			return &fakeApple{owner: strings.Split(login, "@")[0]}, nil
		}, open: func(record account.Identity) (account.Session, error) {
			return &fakeApple{owner: record.Dsid}, nil
		}},
		Artwork: func(context.Context, string) ([]byte, error) { return testIcon(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(app.Handler())
	t.Cleanup(func() { ts.Close(); app.Close() })
	return app, ts, dir
}

func newBrowser(t *testing.T, ts *httptest.Server) *browser {
	t.Helper()
	copy := *ts.Client()
	client := &copy
	jar, _ := cookiejar.New(nil)
	client.Jar = jar
	client.Timeout = 5 * time.Second
	key := make([]byte, 32)
	rand.Read(key)
	b := &browser{t: t, server: ts, client: client, key: base64.RawURLEncoding.EncodeToString(key)}
	b.state()
	return b
}

func (b *browser) request(method, path string, input any, status int, target any) []byte {
	b.t.Helper()
	var body []byte
	if input != nil {
		body, _ = json.Marshal(input)
	}
	r, err := http.NewRequest(method, b.server.URL+path, bytes.NewReader(body))
	if err != nil {
		b.t.Fatal(err)
	}
	r.Host = publicHost
	r.Header.Set("Origin", "https://"+publicHost)
	r.Header.Set("X-CSRF-Token", b.csrf)
	if b.key != "" {
		r.Header.Set("X-Session-Key", b.key)
	}
	if input != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.client.Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	if resp.StatusCode != status {
		b.t.Fatalf("%s %s: got %d, want %d: %s", method, path, resp.StatusCode, status, raw)
	}
	if target != nil && len(raw) > 0 {
		if err = json.Unmarshal(raw, target); err != nil {
			b.t.Fatal(err)
		}
	}
	return raw
}

func (b *browser) state() wire.State {
	b.t.Helper()
	var state wire.State
	b.request("GET", "/api/state", nil, 200, &state)
	b.csrf = state.Csrf
	return state
}

func (b *browser) login(login, password string) {
	b.request("POST", "/api/login", wire.LoginRequest{Email: login, Password: password, Remember: true}, 200, nil)
}

func (b *browser) refreshCatalog() {
	b.t.Helper()
	b.request("POST", "/api/catalog/refresh", nil, 202, nil)
	deadline := time.Now().Add(5 * time.Second)
	for b.state().Catalog.Status == "loading" {
		if time.Now().After(deadline) {
			b.t.Fatal("catalog did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

func (b *browser) download(id string) wire.LibraryItem {
	b.t.Helper()
	b.refreshCatalog()
	b.request("POST", "/api/downloads", wire.DownloadRequest{Selection: wire.Selection{Ids: []string{id}}}, 202, nil)
	deadline := time.Now().Add(5 * time.Second)
	for {
		var page wire.LibraryPage
		b.request("GET", "/api/library", nil, 200, &page)
		for _, item := range page.Items {
			if item.AppId == id && item.Status == "done" {
				return item
			}
		}
		if time.Now().After(deadline) {
			b.t.Fatalf("download did not finish: %+v", page.Items)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestPublicBrowserIsolationAndSharedLibraryRights(t *testing.T) {
	app, ts, dir := publicAppWithSharedApps(t, true)
	one, two, root := newBrowser(t, ts), newBrowser(t, ts), newBrowser(t, ts)
	one.login("one@example.test", "synthetic-one")
	if state := two.state(); state.Account != nil || !state.Mode.Public {
		t.Fatal("another browser received the Apple session")
	}
	two.login("two@example.test", "synthetic-two")
	one.request("PUT", "/api/preferences", wire.PreferencesInput{Language: "ru", Theme: "light"}, 200, nil)
	if two.state().Preferences.Language != "en" {
		t.Fatal("preferences leaked across browsers")
	}
	item := one.download("1")
	var page wire.LibraryPage
	two.request("GET", "/api/library?mine=false", nil, 200, &page)
	if len(page.Items) != 1 || page.Items[0].Id != item.Id || page.Items[0].CanManage {
		t.Fatal("shared IPA permissions are wrong", page)
	}
	two.request("POST", "/api/library/delete", wire.Selection{Ids: []string{item.Id}}, 403, nil)
	root.login("root@appleseum", app.ServicePassword())
	state := root.state()
	if !state.Mode.Service || state.Account != nil || state.Mode.Admin || state.Mode.Debug {
		t.Fatal("root acquired an Apple profile or settings")
	}
	root.request("GET", "/api/catalog", nil, 401, nil)
	// The service account has no device; its settings do not exist for it.
	root.request("GET", "/api/admin/devices", nil, 404, nil)
	root.request("POST", "/api/library/delete", wire.Selection{Ids: []string{item.Id}}, 204, nil)
	if _, err := os.Stat(filepath.Join(dir, "local.key")); !os.IsNotExist(err) {
		t.Fatal("public mode created a local encryption key")
	}
	var raw []byte
	if err := deviceDb(t, dir).QueryRow("SELECT vault FROM sessions WHERE vault IS NOT NULL LIMIT 1").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"synthetic-one", "synthetic-two", "session-secret-marker"} {
		if bytes.Contains(raw, []byte(marker)) {
			t.Fatal("plaintext Apple secret in SQLite")
		}
	}
}

func TestPublicManifestUrlsAndMultipleHostings(t *testing.T) {
	_, ts, _ := publicAppWithSharedApps(t, true)
	one, two := newBrowser(t, ts), newBrowser(t, ts)
	one.login("one@example.test", "fixture")
	two.login("two@example.test", "fixture")
	item := one.download("1")
	var first, twoSame, second wire.Hosting
	one.request("POST", "/api/hostings", wire.Selection{Ids: []string{item.Id}}, 201, &first)
	two.request("POST", "/api/hostings", wire.Selection{Ids: []string{item.Id}}, 201, &twoSame)
	if twoSame.Id == first.Id || twoSame.Count != 1 {
		t.Fatal("different owners must create independent hostings for the same file")
	}
	var reusedTwo, reusedOne wire.Hosting
	two.request("POST", "/api/hostings", wire.Selection{Ids: []string{item.Id}}, 201, &reusedTwo)
	if reusedTwo.Id != twoSame.Id {
		t.Fatalf("second owner's repeated hosting did not reuse %q: got %q", twoSame.Id, reusedTwo.Id)
	}
	one.request("POST", "/api/hostings", wire.Selection{Ids: []string{item.Id}}, 201, &reusedOne)
	if reusedOne.Id != first.Id {
		t.Fatalf("creator's repeated hosting did not reuse %q: got %q", first.Id, reusedOne.Id)
	}
	other := two.download("2")
	two.request("POST", "/api/hostings", wire.Selection{Ids: []string{item.Id, other.Id}}, 201, &second)
	two.request("POST", "/api/hostings/stop", wire.Selection{Ids: []string{first.Id}}, 404, nil)
	if first.Id == second.Id || twoSame.Id == second.Id || first.Count != 1 || second.Count != 2 {
		t.Fatal("overlapping sets must remain independent hostings")
	}
	if one.state().HostingCount != 1 || two.state().HostingCount != 2 {
		t.Fatal("deduplication changed hosting visibility or ownership")
	}
	link, err := url.Parse(first.Url)
	if err != nil {
		t.Fatal(err)
	}
	manifestUrl, err := url.Parse(link.Query().Get("url"))
	if err != nil || manifestUrl.Scheme != "https" || manifestUrl.Host != publicHost {
		t.Fatal("wrong public manifest URL", manifestUrl, err)
	}
	r, err := http.NewRequest("GET", ts.URL+manifestUrl.Path, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Host = publicHost
	r.Header.Set("X-Forwarded-Proto", "http")
	resp, err := ts.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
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
	if err != nil || ipaUrl.Scheme != "https" || ipaUrl.Host != publicHost {
		t.Fatal("wrong public IPA URL", ipaUrl, err)
	}
	r, _ = http.NewRequest("GET", ts.URL+ipaUrl.Path, nil)
	r.Host = publicHost
	r.Header.Set("Range", "bytes=0-9")
	resp, err = ts.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || len(raw) != 10 {
		t.Fatal("cookie-free IPA range download failed", resp.StatusCode, len(raw))
	}
}

func TestPublicSessionExpiryAndMissingKey(t *testing.T) {
	_, ts, dir := publicApp(t)
	b := newBrowser(t, ts)
	b.login("one@example.test", "fixture")
	item := b.download("1")
	var hosting wire.Hosting
	b.request("POST", "/api/hostings", wire.Selection{Ids: []string{item.Id}}, 201, &hosting)
	b.request("POST", "/api/downloads", wire.DownloadRequest{Selection: wire.Selection{Ids: []string{"32"}}}, 202, nil)
	savedKey := b.key
	b.key = ""
	st := b.state()
	if !st.SessionLocked || st.Account != nil || st.Catalog.Cached || st.DownloadsActive || st.HostingCount != 0 {
		t.Fatalf("missing session key leaked protected state: %+v", st)
	}
	b.request("POST", "/api/catalog/refresh", nil, 401, nil)
	b.request("GET", "/api/catalog", nil, 401, nil)
	b.request("GET", "/api/library", nil, 401, nil)
	b.request("GET", "/api/profile", nil, 401, nil)
	b.request("GET", "/api/admin/devices", nil, 401, nil)

	// Wrong key also reports sessionLocked and rejects protected endpoints.
	wrongKey := make([]byte, 32)
	wrongKey[0] = 0x55
	b.key = base64.RawURLEncoding.EncodeToString(wrongKey)
	if st = b.state(); !st.SessionLocked || st.Catalog.Cached || st.DownloadsActive || st.HostingCount != 0 {
		t.Fatalf("wrong session key leaked protected state: %+v", st)
	}
	b.request("GET", "/api/admin/devices", nil, 401, nil)

	// Restoring the right key unlocks the session again.
	b.key = savedKey
	if st = b.state(); st.SessionLocked || st.Account == nil || !st.Catalog.Cached || st.HostingCount != 1 {
		t.Fatalf("right key did not restore session state: %+v", st)
	}
	if _, err := deviceDb(t, dir).Exec("UPDATE sessions SET expires_at=? WHERE id!='local'", time.Now().Add(-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	if b.state().Account != nil {
		t.Fatal("expired cookie restored Apple access")
	}
}

func TestPublicConcurrentFirstLoginSharesSingleAccount(t *testing.T) {
	_, ts, dir := publicApp(t)
	one, two := newBrowser(t, ts), newBrowser(t, ts)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, b := range []*browser{one, two} {
		wg.Add(1)
		go func(idx int, br *browser) {
			defer wg.Done()
			body, _ := json.Marshal(wire.LoginRequest{Email: "race@example.test", Password: "fixture", Remember: true})
			req, err := http.NewRequest("POST", br.server.URL+"/api/login", bytes.NewReader(body))
			if err != nil {
				errs[idx] = err
				return
			}
			req.Host = publicHost
			req.Header.Set("Origin", "https://"+publicHost)
			req.Header.Set("X-CSRF-Token", br.csrf)
			req.Header.Set("X-Session-Key", br.key)
			req.Header.Set("Content-Type", "application/json")
			resp, err := br.client.Do(req)
			if err != nil {
				errs[idx] = err
				return
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				errs[idx] = fmt.Errorf("browser %d login status=%d body=%s", idx, resp.StatusCode, raw)
			}
		}(i, b)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := deviceDb(t, dir).QueryRow("SELECT count(*) FROM accounts").Scan(&count); err != nil || count != 1 {
		t.Fatalf("concurrent first login created %d account rows (err=%v), want 1", count, err)
	}
}

func TestPublicRememberCookiePersistence(t *testing.T) {
	_, ts, _ := publicApp(t)
	checkCookie := func(remember bool, wantPersistent bool) {
		t.Helper()
		b := newBrowser(t, ts)
		body, _ := json.Marshal(wire.LoginRequest{Email: "cookie@example.test", Password: "fixture", Remember: remember})
		req, _ := http.NewRequest("POST", ts.URL+"/api/login", bytes.NewReader(body))
		req.Host = publicHost
		req.Header.Set("Origin", "https://"+publicHost)
		req.Header.Set("X-CSRF-Token", b.csrf)
		req.Header.Set("X-Session-Key", b.key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := b.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("login status=%d", resp.StatusCode)
		}
		var sessCookie *http.Cookie
		for _, c := range resp.Cookies() {
			if c.Name == "__Host-appleseum" {
				sessCookie = c
			}
		}
		if sessCookie == nil {
			t.Fatal("missing session cookie on login")
		}
		isPersistent := sessCookie.MaxAge > 0 && !sessCookie.Expires.IsZero()
		if isPersistent != wantPersistent {
			t.Fatalf("remember=%t: cookie persistent=%t (MaxAge=%d Expires=%v), want %t",
				remember, isPersistent, sessCookie.MaxAge, sessCookie.Expires, wantPersistent)
		}
		// Follow-up state poll with key preserves the ephemeral vs persistent flag.
		req2, _ := http.NewRequest("GET", ts.URL+"/api/state", nil)
		req2.Host = publicHost
		req2.Header.Set("X-Session-Key", b.key)
		resp2, err := b.client.Do(req2)
		if err != nil {
			t.Fatal(err)
		}
		resp2.Body.Close()
		for _, c := range resp2.Cookies() {
			if c.Name == "__Host-appleseum" {
				stillPersistent := c.MaxAge > 0 && !c.Expires.IsZero()
				if stillPersistent != wantPersistent {
					t.Fatalf("remember=%t: state cookie persistent=%t, want %t", remember, stillPersistent, wantPersistent)
				}
			}
		}
		// Locked state poll (missing X-Session-Key) must never emit Set-Cookie or upgrade an ephemeral cookie.
		req3, _ := http.NewRequest("GET", ts.URL+"/api/state", nil)
		req3.Host = publicHost
		resp3, err := b.client.Do(req3)
		if err != nil {
			t.Fatal(err)
		}
		resp3.Body.Close()
		for _, c := range resp3.Cookies() {
			if c.Name == "__Host-appleseum" {
				t.Fatalf("remember=%t: locked GET /api/state unexpectedly set session cookie (MaxAge=%d Expires=%v)", remember, c.MaxAge, c.Expires)
			}
		}
	}
	checkCookie(false, false)
	checkCookie(true, true)
}

type datedApple struct {
	fakeApple
	authenticated time.Time
}

func (c *datedApple) SessionParameters() applekit.SessionParameters {
	p := c.fakeApple.SessionParameters()
	p.AuthenticatedAt, p.LastSuccessAt = c.authenticated, c.authenticated
	return p
}

func TestPublicVaultGuestDevicesCrossBrowserAliasesAndCow(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0700); err != nil {
		t.Fatal(err)
	}
	app, err := newTestServer(server.Config{DataDir: dir, Public: true, Admin: true, Apple: &testApple{signIn: func(_ context.Context, login, password, code string) (account.Session, error) {
		switch password {
		case "wrong":
			return nil, applekit.ErrCredentialsRejected
		case "acct-b":
			return &datedApple{fakeApple: fakeApple{owner: "account-b"}, authenticated: time.Now()}, nil
		default:
			return &datedApple{fakeApple: fakeApple{owner: "unified"}, authenticated: time.Now()}, nil
		}
	}}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(app.Handler())
	defer func() { ts.Close(); app.Close() }()

	// Scenario 1: empty device list before login; create/import guest devices and delete even the selected guest device.
	one := newBrowser(t, ts)
	var list wire.DeviceList
	one.request("GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 0 {
		t.Fatalf("public guest device list should start empty, got %d", len(list.Items))
	}
	var g1, g2 wire.DeviceSummary
	one.request("POST", "/api/admin/devices", nil, 201, &g1)
	one.request("POST", "/api/admin/devices", nil, 201, &g2)
	if !g1.Current || g2.Current {
		t.Fatalf("unexpected guest selection: g1=%+v g2=%+v", g1, g2)
	}
	// Deleting even the currently selected guest device is allowed while signed out in public mode.
	one.request("POST", "/api/admin/devices/delete", wire.DeviceIdsRequest{Ids: []string{g1.Id}}, 204, nil)
	one.request("GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 1 || list.Items[0].Id != g2.Id || !list.Items[0].Current {
		t.Fatalf("after deleting selected guest device, want [g2 current], got %+v", list.Items)
	}
	var g3 wire.DeviceSummary
	one.request("POST", "/api/admin/devices", nil, 201, &g3)

	// Scenario 6: unused guest device allows changing hardware model without rotating identity.
	pickAlternateModel := func(cur wire.DeviceSettings) wire.DeviceSettings {
		for _, m := range list.Models {
			if m.Id == cur.Model {
				continue
			}
			for _, osVer := range list.OsVersions {
				major, _ := strconv.Atoi(strings.SplitN(osVer.Version, ".", 2)[0])
				if major >= m.MinOs && major <= m.MaxOs {
					next := cur
					next.Model = m.Id
					next.OsVersion = osVer.Version
					return next
				}
			}
		}
		t.Fatal("no alternate compatible device model found")
		return cur
	}
	if g2.ModelLocked {
		t.Fatalf("unused guest device should have modelLocked=false: %+v", g2)
	}
	altGuest := pickAlternateModel(g2.Settings)
	var remodeledGuest wire.DeviceSummary
	one.request("PUT", "/api/admin/devices/"+g2.Id, altGuest, 200, &remodeledGuest)
	if remodeledGuest.DeviceId != g2.DeviceId || remodeledGuest.Guid != g2.Guid || remodeledGuest.Settings != altGuest || remodeledGuest.ModelLocked {
		t.Fatalf("unexpected remodeled guest device: %+v", remodeledGuest)
	}

	// Scenario 2: all sessionVault.Devices transfer into accounts.vault on login.
	one.login("person@example.test", "fixture")
	one.request("GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 2 {
		t.Fatalf("expected both guest devices transferred into accountVault, got %d", len(list.Items))
	}
	devIds := map[string]bool{list.Items[0].DeviceId: true, list.Items[1].DeviceId: true}
	if !devIds[g2.DeviceId] || !devIds[g3.DeviceId] {
		t.Fatalf("transferred devices mismatch: %+v", list.Items)
	}
	var activeDev, spareDev wire.DeviceSummary
	for _, item := range list.Items {
		if item.Current {
			activeDev = item
		} else {
			spareDev = item
		}
	}
	if !activeDev.ModelLocked || spareDev.ModelLocked {
		t.Fatalf("expected active modelLocked=true and spare modelLocked=false: active=%+v spare=%+v", activeDev, spareDev)
	}
	var fail struct{ Code string }
	one.request("PUT", "/api/admin/devices/"+activeDev.Id, pickAlternateModel(activeDev.Settings), 400, &fail)
	if fail.Code != "invalid_device_settings" {
		t.Fatalf("expected invalid_device_settings on locked model change, got %+v", fail)
	}
	altSpare := pickAlternateModel(spareDev.Settings)
	var remodeledSpare wire.DeviceSummary
	one.request("PUT", "/api/admin/devices/"+spareDev.Id, altSpare, 200, &remodeledSpare)
	if remodeledSpare.Settings != altSpare || remodeledSpare.DeviceId != spareDev.DeviceId {
		t.Fatalf("unused spare device failed to update model: %+v", remodeledSpare)
	}

	// Scenario 3: Browser B logs in with the same email and shares the account's virtual devices.
	two := newBrowser(t, ts)
	two.login("person@example.test", "fixture")
	var listTwo wire.DeviceList
	two.request("GET", "/api/admin/devices", nil, 200, &listTwo)
	if len(listTwo.Items) != 2 {
		t.Fatalf("browser B should see shared account devices, got %d", len(listTwo.Items))
	}
	// Scenario 5: ActivateDevice in Browser B switches device cleanly.
	var otherId string
	for _, item := range listTwo.Items {
		if !item.Current {
			otherId = item.Id
		}
	}
	var switched wire.DeviceSummary
	two.request("POST", "/api/admin/devices/"+otherId+"/activate", nil, 200, &switched)
	if !switched.Current || two.state().Account != nil || one.state().Account == nil {
		t.Fatal("ActivateDevice did not cleanly end only Browser B's Apple session")
	}

	// Scenario 7a: Wrong password leaves accounts.vault unmodified (copy-on-write staging).
	var accountRowsBefore int
	conn := deviceDb(t, dir)
	if err := conn.QueryRow("SELECT count(*) FROM accounts").Scan(&accountRowsBefore); err != nil || accountRowsBefore != 1 {
		t.Fatalf("expected 1 account row, got %d (%v)", accountRowsBefore, err)
	}
	bad := newBrowser(t, ts)
	bad.request("POST", "/api/login", wire.LoginRequest{Email: "person@example.test", Password: "wrong"}, 401, nil)
	var badList wire.DeviceList
	bad.request("GET", "/api/admin/devices", nil, 200, &badList)
	if len(badList.Items) != 0 {
		t.Fatalf("wrong password leaked account devices: %+v", badList.Items)
	}

	// Scenario 4: First login via an unseen phone alias for the same DSID merges into same accountAnch via dsid envelope and keeps Mac #2 (Option A).
	three := newBrowser(t, ts)
	var phoneGuest wire.DeviceSummary
	three.request("POST", "/api/admin/devices", nil, 201, &phoneGuest)
	three.login("79990000000", "fixture")
	var listThree wire.DeviceList
	three.request("GET", "/api/admin/devices", nil, 200, &listThree)
	if len(listThree.Items) != 3 {
		t.Fatalf("expected 3 devices after phone alias merge (keeping phone guest device), got %d", len(listThree.Items))
	}
	var accountRowsAfter int
	if err := conn.QueryRow("SELECT count(*) FROM accounts").Scan(&accountRowsAfter); err != nil || accountRowsAfter != 1 {
		t.Fatalf("phone alias created duplicate account row: %d (%v)", accountRowsAfter, err)
	}

	// Scenario 7b: Reassigned phone (candidateAnch != actualAnch) leaves previous account untouched.
	four := newBrowser(t, ts)
	four.login("79990000000", "acct-b")
	var listFour wire.DeviceList
	four.request("GET", "/api/admin/devices", nil, 200, &listFour)
	if len(listFour.Items) != 1 || listFour.Items[0].DeviceId == phoneGuest.DeviceId || listFour.Items[0].DeviceId == g2.DeviceId {
		t.Fatalf("reassigned phone leaked previous account's devices: %+v", listFour.Items)
	}
	// Original account still has its 3 devices intact.
	one.request("GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 3 {
		t.Fatalf("reassigned phone mutated original account: got %d devices", len(list.Items))
	}

	// Browser A logout wipes only Browser A's sessions.vault; Browser C (three) stays alive and accounts.vault remains.
	one.request("POST", "/api/logout", nil, 204, nil)
	if three.state().Account == nil {
		t.Fatal("logout in Browser A affected Browser C")
	}
	var liveVaults int
	if err := conn.QueryRow("SELECT count(*) FROM sessions WHERE id!='local' AND vault IS NOT NULL").Scan(&liveVaults); err != nil || liveVaults < 2 {
		t.Fatalf("expected live public session vaults after Browser A logout, got %d (%v)", liveVaults, err)
	}
}

func TestPublicRestartRestoresAppleButInvalidatesTemporaryRoot(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := server.Config{DataDir: dir, Public: true, Apple: &testApple{signIn: func(context.Context, string, string, string) (account.Session, error) {
		return &fakeApple{owner: "returning"}, nil
	}, open: func(r account.Identity) (account.Session, error) { return &fakeApple{owner: r.Dsid}, nil }}}
	app, err := newTestServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(app.Handler())
	defer func() { ts.Close(); app.Close() }()
	user, root := newBrowser(t, ts), newBrowser(t, ts)
	user.login("person@example.test", "fixture")
	item := user.download("1")
	root.login("root@appleseum", app.ServicePassword())
	oldPassword := app.ServicePassword()
	ts.Close()
	if err = app.Close(); err != nil {
		t.Fatal(err)
	}
	app, err = newTestServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts = httptest.NewTLSServer(app.Handler())
	// Cookie scopes remain the same host; httptest may allocate another port.
	for _, b := range []*browser{user, root} {
		oldUrl, _ := url.Parse(b.server.URL)
		newUrl, _ := url.Parse(ts.URL)
		b.client.Jar.SetCookies(newUrl, b.client.Jar.Cookies(oldUrl))
		copy := *ts.Client()
		copy.Jar = b.client.Jar
		b.client = &copy
		b.server = ts
	}
	if user.state().Account == nil || root.state().Mode.Service || root.state().Account != nil || app.ServicePassword() == oldPassword {
		t.Fatal("restart restored the wrong authority")
	}
	root.request("POST", "/api/library/delete", wire.Selection{Ids: []string{item.Id}}, 401, nil)
	another := newBrowser(t, ts)
	another.login("person@example.test", "fixture")
	var page wire.LibraryPage
	another.request("GET", "/api/library", nil, 200, &page)
	if len(page.Items) != 1 || !page.Items[0].CanManage {
		t.Fatal("new browser lost confirmed account ownership")
	}
	another.request("POST", "/api/library/delete", wire.Selection{Ids: []string{item.Id}}, 204, nil)
}

func TestPublicRootCancelsForeignDownloadAndStopsForeignHosting(t *testing.T) {
	app, ts, _ := publicApp(t)
	user, other, root := newBrowser(t, ts), newBrowser(t, ts), newBrowser(t, ts)
	user.login("one@example.test", "fixture")
	other.login("two@example.test", "fixture")
	item := user.download("1")
	var hosting wire.Hosting
	user.request("POST", "/api/hostings", wire.Selection{Ids: []string{item.Id}}, 201, &hosting)
	user.request("POST", "/api/downloads", wire.DownloadRequest{Selection: wire.Selection{Ids: []string{"32"}}}, 202, nil)
	var jobs wire.LibraryPage
	user.request("GET", "/api/library", nil, 200, &jobs)
	id := ""
	for _, j := range jobs.Items {
		if j.AppId == "32" {
			id = j.Id
		}
	}
	if id == "" {
		t.Fatal("missing queued job")
	}
	other.request("POST", "/api/downloads/"+id+"/cancel", nil, 404, nil)
	root.login("root@appleseum", app.ServicePassword())
	root.request("POST", "/api/downloads/"+id+"/cancel", nil, 202, nil)
	root.request("POST", "/api/hostings/stop", wire.Selection{Ids: []string{hosting.Id}}, 204, nil)
	root.request("POST", "/api/library/delete", wire.Selection{Ids: []string{item.Id}}, 204, nil)
	deadline := time.Now().Add(3 * time.Second)
	for {
		user.request("GET", "/api/library", nil, 200, &jobs)
		// A canceled transfer leaves the library.
		if !slices.ContainsFunc(jobs.Items, func(j wire.LibraryItem) bool { return j.Id == id }) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("root did not cancel the author's worker", jobs)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestPublicLibraryVisibility(t *testing.T) {
	for _, shared := range []bool{false, true} {
		name := "own apps by default"
		if shared {
			name = "include shared apps"
		}
		t.Run(name, func(t *testing.T) {
			app, ts, dir := publicAppWithSharedApps(t, shared)
			one, two, same, root := newBrowser(t, ts), newBrowser(t, ts), newBrowser(t, ts), newBrowser(t, ts)
			one.login("one@example.test", "fixture")
			two.login("two@example.test", "fixture")
			same.login("one@example.test", "fixture")
			item := one.download("1")
			one.request("POST", "/api/downloads", wire.DownloadRequest{Selection: wire.Selection{Ids: []string{"32"}}}, 202, nil)

			var own wire.LibraryPage
			same.request("GET", "/api/library", nil, 200, &own)
			if own.Total != 2 {
				t.Fatal("another browser of the same account lost its files or jobs", own)
			}
			var page wire.LibraryPage
			two.request("GET", "/api/library?limit=1&q=App&mine=false", nil, 200, &page)
			expected := int64(0)
			if shared {
				expected = 1
			}
			if page.Total != expected || int64(len(page.Items)) != expected || page.Next {
				t.Fatal("foreign library files, counts or jobs have wrong visibility", page)
			}
			var selected wire.LibrarySelectionResult
			two.request("POST", "/api/library/selection", wire.Selection{Filter: &wire.Filter{Query: "App"}}, 200, &selected)
			if int64(len(selected.Ids)) != expected || int64(len(selected.ReadyIds)) != expected || len(selected.ManageIds) != 0 {
				t.Fatal("select-all does not match library visibility", selected)
			}
			selectionStatus, fileStatus := 400, 404
			if shared {
				selectionStatus, fileStatus = 200, 201
			}
			two.request("POST", "/api/library/selection", wire.Selection{Ids: []string{item.Id}}, selectionStatus, nil)
			var exported wire.FileExport
			two.request("POST", "/api/library/export", wire.Selection{Ids: []string{item.Id}}, fileStatus, &exported)
			var hosting wire.Hosting
			two.request("POST", "/api/hostings", wire.Selection{Ids: []string{item.Id}}, fileStatus, &hosting)
			if shared {
				two.request("GET", exported.Url, nil, 200, nil)
				two.request("POST", "/api/hostings/stop", wire.Selection{Ids: []string{hosting.Id}}, 204, nil)
				two.request("POST", "/api/library/delete", wire.Selection{Ids: []string{item.Id}}, 403, nil)
			}

			two.refreshCatalog()
			var catalog wire.CatalogPage
			two.request("GET", "/api/catalog?sort=size&limit=128", nil, 200, &catalog)
			found := false
			for _, entry := range catalog.Items {
				if entry.Id == "1" {
					found = true
					size := int64(1_000_000)
					if shared {
						size = item.Size
					}
					if entry.InLibrary != shared || entry.Size == nil || *entry.Size != size {
						t.Fatal("catalog used a hidden IPA", entry)
					}
				}
			}
			if !found {
				t.Fatal("catalog lost the app")
			}
			var downloadable wire.SelectionResult
			two.request("POST", "/api/catalog/selection", wire.Selection{Ids: []string{"1"}}, 200, &downloadable)
			if len(downloadable.Ids) != 1 {
				t.Fatal("catalog selection dropped app 1", downloadable)
			}
			if shared {
				two.request("POST", "/api/downloads", wire.DownloadRequest{Selection: wire.Selection{Ids: []string{"1", "3"}}}, 202, nil)
				deadline := time.Now().Add(3 * time.Second)
				settled := false
				for time.Now().Before(deadline) {
					var lib wire.LibraryPage
					two.request("GET", "/api/library?limit=128", nil, 200, &lib)
					hasApp3 := false
					allDone := true
					for _, entry := range lib.Items {
						if entry.Status != wire.Done {
							allDone = false
							break
						}
						if entry.AppId == "3" {
							hasApp3 = true
						}
					}
					if hasApp3 && allDone {
						settled = true
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if !settled {
					t.Fatal("shared download deduplication did not settle")
				}
				requireAppFiles(t, dir, 1, 1)
				// Clean up app 3 so the root library total check below matches 3-expected.
				var lib wire.LibraryPage
				two.request("GET", "/api/library?limit=128", nil, 200, &lib)
				for _, entry := range lib.Items {
					if entry.AppId == "3" {
						two.request("POST", "/api/library/delete", wire.Selection{Ids: []string{entry.Id}}, 204, nil)
					}
				}
			} else {
				ownItem := two.download("1")
				if ownItem.Id == item.Id || !ownItem.CanManage {
					t.Fatal("private account did not get its own IPA", ownItem)
				}
				requireAppFiles(t, dir, 1, 2)
			}
			root.login("root@appleseum", app.ServicePassword())
			root.request("GET", "/api/library?limit=128", nil, 200, &page)
			if page.Total != 2 {
				t.Fatal("root did not deduplicate identical library blobs", page)
			}
			for _, entry := range page.Items {
				if !entry.CanManage {
					t.Fatal("root lost management rights", entry)
				}
				if entry.VersionCount != 1 {
					t.Fatal("duplicate blob inflated version count", entry)
				}
			}
		})
	}
}

func TestPublicLibraryMineFilter(t *testing.T) {
	app, ts, _ := publicAppWithSharedApps(t, true)
	one, two, same, root := newBrowser(t, ts), newBrowser(t, ts), newBrowser(t, ts), newBrowser(t, ts)
	one.login("one@example.test", "fixture")
	two.login("two@example.test", "fixture")
	same.login("one@example.test", "fixture")
	first := one.download("1")
	foreign := two.download("2")
	last := one.download("3")
	if state := one.state(); !state.Mode.SharedLibrary || !state.Tables.Library.Value.Mine || false {
		t.Fatal("shared library filter defaults are wrong", state.Tables)
	}
	for _, browser := range []*browser{one, same} {
		var page wire.LibraryPage
		browser.request("GET", "/api/library", nil, 200, &page)
		if page.Total != 2 || len(page.Items) != 2 {
			t.Fatal("default filter does not show the current account's files", page)
		}
		for _, item := range page.Items {
			if !item.CanManage || item.Id == foreign.Id {
				t.Fatal("default filter included another account", page)
			}
		}
	}
	var page wire.LibraryPage
	one.request("GET", "/api/library?mine=false", nil, 200, &page)
	if page.Total != 3 || len(page.Items) != 3 {
		t.Fatal("cannot show shared files", page)
	}
	one.request("GET", "/api/library?mine=true&q=App%2002", nil, 200, &page)
	if page.Total != 0 || len(page.Items) != 0 {
		t.Fatal("search count included another account", page)
	}
	one.request("GET", "/api/library?mine=false&q=App%2002", nil, 200, &page)
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].Id != foreign.Id {
		t.Fatal("shared search lost its result", page)
	}
	one.request("GET", "/api/library?mine=true&limit=1&sort=name", nil, 200, &page)
	if page.Total != 2 || len(page.Items) != 1 || page.Items[0].Id != first.Id || !page.Next {
		t.Fatal("wrong first owned page", page)
	}
	firstNext := page.Items[len(page.Items)-1].Cursor
	one.request("GET", "/api/library?mine=false&limit=1&sort=name&cursor="+url.QueryEscape(firstNext), nil, 200, nil)
	one.request("GET", "/api/library?mine=true&limit=1&sort=name&cursor="+url.QueryEscape(firstNext), nil, 200, &page)
	if page.Total != 2 || len(page.Items) != 1 || page.Items[0].Id != last.Id || page.Next || !page.Previous {
		t.Fatal("owned pagination included a foreign file", page)
	}
	one.request("GET", "/api/library?mine=true&limit=1&sort=name&cursor="+url.QueryEscape(page.Items[0].Cursor)+"&move=prev", nil, 200, &page)
	if len(page.Items) != 1 || page.Items[0].Id != first.Id {
		t.Fatal("owned backward pagination is wrong", page)
	}
	for _, mine := range []bool{true, false} {
		var selected wire.LibrarySelectionResult
		one.request("POST", "/api/library/selection", wire.Selection{Filter: &wire.Filter{Mine: mine}}, 200, &selected)
		expected := 3
		if mine {
			expected = 2
		}
		if len(selected.Ids) != expected || len(selected.ReadyIds) != expected || len(selected.ManageIds) != 2 {
			t.Fatal("select-all ignored ownership filter", selected)
		}
		one.request("POST", "/api/library/selection", wire.Selection{Filter: &wire.Filter{Query: "App 02", Mine: mine}}, 200, &selected)
		expected -= 2
		if len(selected.Ids) != expected {
			t.Fatal("select-all search ignored ownership filter", selected)
		}
	}
	input := wire.LibraryView{Sort: "createdAt", Direction: "desc", Mine: false}
	one.request("PUT", "/api/table-settings/library", input, 200, nil)
	if one.state().Tables.Library.Value.Mine || !two.state().Tables.Library.Value.Mine || !same.state().Tables.Library.Value.Mine {
		t.Fatal("filter preference did not save independently per browser")
	}
	input.Mine = true
	one.request("PUT", "/api/table-settings/library", input, 200, nil)
	if !one.state().Tables.Library.Value.Mine {
		t.Fatal("cannot restore only mine preference")
	}
	for _, path := range []string{"/api/library?mine=1", "/api/library?mine=", "/api/library?mine=true&mine=false", "/api/catalog?mine=true"} {
		one.request("GET", path, nil, 400, nil)
	}
	one.request("PUT", "/api/table-settings/catalog", map[string]any{"sort": "name", "direction": "asc", "mine": true}, 400, nil)
	one.request("POST", "/api/catalog/selection", wire.Selection{Filter: &wire.Filter{Mine: true}}, 400, nil)
	root.login("root@appleseum", app.ServicePassword())
	root.request("GET", "/api/library?mine=true", nil, 200, &page)
	if page.Total != 3 {
		t.Fatal("service account lost access to the whole library", page)
	}
}

func TestPublicLibraryDeduplicatesBlobsAcrossAccountsAndSharedLibrary(t *testing.T) {
	uploadIpa := func(b *browser, ts *httptest.Server, name string, raw []byte) string {
		r := importRequest(t, ts.URL, b.csrf, name, raw)
		r.Host = publicHost
		r.Header.Set("Origin", "https://"+publicHost)
		if b.key != "" {
			r.Header.Set("X-Session-Key", b.key)
		}
		return doImport(t, b.client, r, 201)
	}

	t.Run("root deduplicates and deletes all matching references", func(t *testing.T) {
		app, ts, dir := publicAppWithSharedApps(t, false)
		one, two, root := newBrowser(t, ts), newBrowser(t, ts), newBrowser(t, ts)
		one.login("one@example.test", "fixture")
		two.login("two@example.test", "fixture")
		root.login("root@appleseum", app.ServicePassword())

		raw, _ := buildStoreFixtureIpa(t, "com.example.dedup", "Dedup App", "1.0", "1")
		idA := uploadIpa(one, ts, "a.ipa", raw)
		time.Sleep(15 * time.Millisecond)
		idB := uploadIpa(two, ts, "b.ipa", raw)
		if files := listPackageIpaFiles(t, dir); len(files) != 1 {
			t.Fatalf("expected 1 blob on disk, got %v", files)
		}

		var page wire.LibraryPage
		root.request("GET", "/api/library", nil, 200, &page)
		if page.Total != 1 || len(page.Items) != 1 || page.Items[0].VersionCount != 1 {
			t.Fatalf("expected 1 deduplicated library entry for root, got %+v", page)
		}
		rootId := page.Items[0].Id

		var sel wire.LibrarySelectionResult
		root.request("POST", "/api/library/selection", wire.Selection{Filter: &wire.Filter{}}, 200, &sel)
		if len(sel.Ids) != 1 || len(sel.ReadyIds) != 1 || len(sel.MultiVersionIds) != 0 {
			t.Fatalf("expected deduplicated selection for root, got %+v", sel)
		}

		var details wire.PackageDetails
		root.request("GET", "/api/library/details/"+rootId, nil, 200, &details)
		if len(details.Versions) != 1 {
			t.Fatalf("expected 1 deduplicated version in details, got %+v", details.Versions)
		}

		var vers wire.LibraryVersionsResult
		root.request("POST", "/api/library/versions", wire.LibraryVersionsRequest{Ids: []string{rootId}}, 200, &vers)
		if len(vers.Groups) != 1 || len(vers.Groups[0].Versions) != 1 {
			t.Fatalf("expected 1 deduplicated version group, got %+v", vers)
		}

		// Hosting the other user's row blocks root deletion unless StopHostings is set.
		otherId := idB
		if rootId == idB {
			otherId = idA
		}
		twoOrOne := two
		if otherId == idA {
			twoOrOne = one
		}
		twoOrOne.request("POST", "/api/hostings", wire.Selection{Ids: []string{otherId}}, 201, nil)

		rawErr := root.request("POST", "/api/library/delete", wire.LibraryDeleteRequest{Ids: []string{rootId}}, 409, nil)
		if !bytes.Contains(rawErr, []byte("hosted_files")) {
			t.Fatalf("expected hosted_files when non-representative copy is hosted: %s", rawErr)
		}
		root.request("POST", "/api/library/delete", wire.LibraryDeleteRequest{Ids: []string{rootId}, StopHostings: true}, 204, nil)

		for _, b := range []*browser{one, two, root} {
			b.request("GET", "/api/library", nil, 200, &page)
			if page.Total != 0 {
				t.Fatalf("expected empty library after root delete, got %+v", page)
			}
		}
		if files := listPackageIpaFiles(t, dir); len(files) != 0 {
			t.Fatalf("expected blob removed from disk after root delete, got %v", files)
		}
		if root.state().HostingCount != 0 {
			t.Fatal("expected active hosting stopped on root delete")
		}
	})

	t.Run("shared library prefers own row and deletes only own copy", func(t *testing.T) {
		_, ts, dir := publicAppWithSharedApps(t, true)
		one, two := newBrowser(t, ts), newBrowser(t, ts)
		one.login("one@example.test", "fixture")
		two.login("two@example.test", "fixture")

		raw, _ := buildStoreFixtureIpa(t, "com.example.shared", "Shared Dedup", "1.0", "1")
		idA := uploadIpa(one, ts, "a.ipa", raw)
		time.Sleep(15 * time.Millisecond)
		idB := uploadIpa(two, ts, "b.ipa", raw)

		var page wire.LibraryPage
		one.request("GET", "/api/library?mine=false", nil, 200, &page)
		if page.Total != 1 || len(page.Items) != 1 || page.Items[0].Id != idA || page.Items[0].VersionCount != 1 || !page.Items[0].CanManage {
			t.Fatalf("expected one's own manageable copy deduplicated to 1 row: %+v", page)
		}

		one.request("POST", "/api/library/delete", wire.Selection{Ids: []string{idA}}, 204, nil)
		two.request("GET", "/api/library", nil, 200, &page)
		if page.Total != 1 || page.Items[0].Id != idB || !page.Items[0].CanManage {
			t.Fatalf("deleting one's own copy affected two's copy: %+v", page)
		}
		one.request("GET", "/api/library?mine=false", nil, 200, &page)
		if page.Total != 1 || page.Items[0].Id != idB || page.Items[0].CanManage {
			t.Fatalf("expected remaining shared copy to be read-only for one: %+v", page)
		}
		if files := listPackageIpaFiles(t, dir); len(files) != 1 {
			t.Fatalf("expected shared blob kept on disk while two still owns it, got %v", files)
		}
	})

	t.Run("distinct blobs remain separate versions", func(t *testing.T) {
		app, ts, _ := publicAppWithSharedApps(t, false)
		one, two, root := newBrowser(t, ts), newBrowser(t, ts), newBrowser(t, ts)
		one.login("one@example.test", "fixture")
		two.login("two@example.test", "fixture")
		root.login("root@appleseum", app.ServicePassword())

		v1Raw, _ := buildStoreFixtureIpa(t, "com.example.distinct", "Distinct Blobs", "1.0", "1")
		v2Raw, _ := buildStoreFixtureIpa(t, "com.example.distinct", "Distinct Blobs", "2.0", "2")
		uploadIpa(one, ts, "v1.ipa", v1Raw)
		uploadIpa(two, ts, "v2.ipa", v2Raw)

		var page wire.LibraryPage
		root.request("GET", "/api/library", nil, 200, &page)
		if page.Total != 1 || len(page.Items) != 1 || page.Items[0].VersionCount != 2 {
			t.Fatalf("expected 2 versions for distinct blobs, got %+v", page)
		}
		var vers wire.LibraryVersionsResult
		root.request("POST", "/api/library/versions", wire.LibraryVersionsRequest{Ids: []string{page.Items[0].Id}}, 200, &vers)
		if len(vers.Groups) != 1 || len(vers.Groups[0].Versions) != 2 {
			t.Fatalf("expected 2 version rows for distinct blobs, got %+v", vers)
		}
	})
}

func TestPublicServiceAccountCannotCreateHostingsButCanExportAndManageHostings(t *testing.T) {
	app, ts, _ := publicApp(t)
	user, root := newBrowser(t, ts), newBrowser(t, ts)
	user.login("one@example.test", "fixture")
	openRaw, _ := buildStoreFixtureIpa(t, "com.example.open", "Open App", "1.0", "1")
	r := importRequest(t, ts.URL, user.csrf, "open.ipa", openRaw)
	r.Host = publicHost
	r.Header.Set("Origin", "https://"+publicHost)
	r.Header.Set("X-Session-Key", user.key)
	pkgId := doImport(t, user.client, r, 201)

	var hosting wire.Hosting
	user.request("POST", "/api/hostings", wire.Selection{Ids: []string{pkgId}}, 201, &hosting)

	root.login("root@appleseum", app.ServicePassword())
	root.request("POST", "/api/hostings", wire.Selection{Ids: []string{pkgId}}, 404, nil)
	root.request("POST", "/api/hostings/preflight", wire.Selection{Ids: []string{pkgId}}, 200, nil)

	var exported wire.FileExport
	root.request("POST", "/api/library/export", wire.Selection{Ids: []string{pkgId}}, 201, &exported)
	root.request("GET", exported.Url, nil, 200, nil)

	var hostings wire.HostingPage
	root.request("GET", "/api/hostings", nil, 200, &hostings)
	if hostings.Total != 1 || hostings.Items[0].Id != hosting.Id {
		t.Fatalf("expected root to list user hosting, got %+v", hostings)
	}
	root.request("POST", "/api/hostings/stop", wire.Selection{Ids: []string{hosting.Id}}, 204, nil)
	if root.state().HostingCount != 0 {
		t.Fatal("expected root to stop foreign hosting")
	}
}

func TestPublicModeCapsPageSizeAt256(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0700); err != nil {
		t.Fatal(err)
	}
	app, err := newTestServer(server.Config{
		DataDir: dir,
		Public:  true,
		Admin:   true,
		Apple: &testApple{
			signIn: func(_ context.Context, login, _, _ string) (account.Session, error) {
				return &versionsApple{fakeApple: &fakeApple{owner: strings.Split(login, "@")[0]}}, nil
			},
			open: func(record account.Identity) (account.Session, error) {
				return &versionsApple{fakeApple: &fakeApple{owner: record.Dsid}}, nil
			},
		},
		Artwork: func(context.Context, string) ([]byte, error) { return testIcon(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(app.Handler())
	t.Cleanup(func() { ts.Close(); app.Close() })

	user, root := newBrowser(t, ts), newBrowser(t, ts)
	user.login("one@example.test", "fixture")
	user.refreshCatalog()
	root.login("root@appleseum", app.ServicePassword())

	user.request("GET", fmt.Sprintf("/api/catalog?limit=%d", wire.PublicMaxPageSize), nil, 200, nil)
	user.request("GET", fmt.Sprintf("/api/catalog?limit=%d", wire.PublicMaxPageSize+1), nil, 400, nil)
	root.request("GET", fmt.Sprintf("/api/library?limit=%d", wire.PublicMaxPageSize), nil, 200, nil)
	root.request("GET", fmt.Sprintf("/api/library?limit=%d", wire.PublicMaxPageSize+1), nil, 400, nil)
	root.request("GET", fmt.Sprintf("/api/hostings?limit=%d", wire.PublicMaxPageSize), nil, 200, nil)
	root.request("GET", fmt.Sprintf("/api/hostings?limit=%d", wire.PublicMaxPageSize+1), nil, 400, nil)
	user.request("POST", "/api/catalog/1/versions", wire.VersionPageRequest{Limit: wire.PublicMaxPageSize}, 200, nil)
	user.request("POST", "/api/catalog/1/versions", wire.VersionPageRequest{Limit: wire.PublicMaxPageSize + 1}, 400, nil)
}

func TestPublicModePrivatePerOwnerRename(t *testing.T) {
	app, ts, _ := publicApp(t)
	one, two, root := newBrowser(t, ts), newBrowser(t, ts), newBrowser(t, ts)
	one.login("one@example.test", "fixture")
	two.login("two@example.test", "fixture")
	root.login("root@appleseum", app.ServicePassword())

	raw, _ := buildStoreFixtureIpa(t, "com.example.pubrename", "Public App", "1.0", "1")
	uploadFor := func(b *browser) string {
		r := importRequest(t, ts.URL, b.csrf, "pub.ipa", raw)
		r.Host = publicHost
		r.Header.Set("Origin", "https://"+publicHost)
		if b.key != "" {
			r.Header.Set("X-Session-Key", b.key)
		}
		return doImport(t, b.client, r, 201)
	}
	idOne := uploadFor(one)
	idTwo := uploadFor(two)

	var details wire.PackageDetails
	one.request("GET", "/api/library/details/"+idOne, nil, 200, &details)
	if !details.CanRename || details.CustomName != "" {
		t.Fatalf("expected CanRename=true and empty CustomName for public user, got %+v", details)
	}
	one.request("PUT", "/api/library/details/"+idOne+"/name", wire.RenamePackageRequest{Name: "One Name"}, 200, &details)
	if details.CustomName != "One Name" {
		t.Fatalf("expected CustomName='One Name', got %+v", details)
	}

	// Other user and root stay isolated from One's rename in private public mode.
	two.request("GET", "/api/library/details/"+idTwo, nil, 200, &details)
	if details.CustomName != "" {
		t.Fatalf("expected user two unaffected, got %+v", details)
	}
	root.request("PUT", "/api/library/details/"+idOne+"/name", wire.RenamePackageRequest{Name: "Root Name"}, 200, &details)
	if details.CustomName != "Root Name" {
		t.Fatalf("expected root CustomName='Root Name', got %+v", details)
	}
	one.request("GET", "/api/library/details/"+idOne, nil, 200, &details)
	if details.CustomName != "One Name" {
		t.Fatalf("expected root rename not to leak into private user library, got %+v", details)
	}
	two.request("GET", "/api/library/details/"+idTwo, nil, 200, &details)
	if details.CustomName != "" {
		t.Fatalf("expected root rename not to leak into user two library, got %+v", details)
	}

	// Export filename, preflight, hostings list (including root view), and manifest use One's name.
	var exp wire.FileExport
	one.request("POST", "/api/library/export", wire.ExportRequest{Ids: []string{idOne}, Mode: wire.ExportPortable}, 201, &exp)
	req, _ := http.NewRequest(http.MethodGet, ts.URL+exp.Url, nil)
	req.Host = publicHost
	req.Header.Set("X-Session-Key", one.key)
	resp, err := one.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	_, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if err != nil || params["filename"] != "One Name_1.0.ipa" {
		t.Fatalf("unexpected exported filename %q err=%v", params["filename"], err)
	}

	var preflight wire.HostingPreflight
	one.request("POST", "/api/hostings/preflight", wire.Selection{Ids: []string{idOne}}, 200, &preflight)
	if len(preflight.Items) != 1 || preflight.Items[0].Name != "One Name" {
		t.Fatalf("unexpected preflight items: %+v", preflight.Items)
	}

	var started wire.Hosting
	one.request("POST", "/api/hostings", wire.HostingRequest{Ids: []string{idOne}}, 201, &started)
	if started.Name != "One Name" {
		t.Fatalf("expected hosting name 'One Name', got %+v", started)
	}
	var rootHostings wire.HostingPage
	root.request("GET", "/api/hostings", nil, 200, &rootHostings)
	if len(rootHostings.Items) != 1 || rootHostings.Items[0].Name != "One Name" {
		t.Fatalf("expected root to see user hosting with owner's name, got %+v", rootHostings.Items)
	}
	mReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/manifests/"+started.Id+".plist", nil)
	mReq.Host = publicHost
	mResp, err := one.client.Do(mReq)
	if err != nil {
		t.Fatal(err)
	}
	manifestBody, err := io.ReadAll(mResp.Body)
	mResp.Body.Close()
	if err != nil || mResp.StatusCode != 200 || !strings.Contains(string(manifestBody), "One Name") || strings.Contains(string(manifestBody), "Root Name") {
		t.Fatalf("unexpected manifest status=%d err=%v body:\n%s", mResp.StatusCode, err, manifestBody)
	}
}

func TestPublicSharedLibraryRenameFallbackAndOverride(t *testing.T) {
	app, ts, _ := publicAppWithSharedApps(t, true)
	one, two, root := newBrowser(t, ts), newBrowser(t, ts), newBrowser(t, ts)
	one.login("one@example.test", "fixture")
	two.login("two@example.test", "fixture")
	root.login("root@appleseum", app.ServicePassword())

	raw, _ := buildStoreFixtureIpa(t, "com.example.sharedrename", "Orig Shared", "1.0", "1")
	r := importRequest(t, ts.URL, two.csrf, "shared.ipa", raw)
	r.Host = publicHost
	r.Header.Set("Origin", "https://"+publicHost)
	r.Header.Set("X-Session-Key", two.key)
	id := doImport(t, two.client, r, 201)

	var details wire.PackageDetails
	// Root sets the global default inherited by all users in shared-library mode.
	root.request("PUT", "/api/library/details/"+id+"/name", wire.RenamePackageRequest{Name: "Root Shared"}, 200, &details)
	if details.CustomName != "Root Shared" {
		t.Fatalf("expected root CustomName='Root Shared', got %+v", details)
	}
	one.request("GET", "/api/library/details/"+id, nil, 200, &details)
	if !details.CanRename || details.CustomName != "Root Shared" {
		t.Fatalf("expected user one to inherit root name and allow rename of foreign package, got %+v", details)
	}

	// User one overrides root's name back to the original IPA name; it must persist as a personal override.
	one.request("PUT", "/api/library/details/"+id+"/name", wire.RenamePackageRequest{Name: "Orig Shared"}, 200, &details)
	if details.CustomName != "Orig Shared" {
		t.Fatalf("expected personal override 'Orig Shared' over root default, got %+v", details)
	}
	two.request("GET", "/api/library/details/"+id, nil, 200, &details)
	if details.CustomName != "Root Shared" {
		t.Fatalf("expected user two unaffected by user one's override, got %+v", details)
	}

	// Saving root's current name clears the personal override so future root edits are inherited again.
	one.request("PUT", "/api/library/details/"+id+"/name", wire.RenamePackageRequest{Name: "  Root Shared  "}, 200, &details)
	if details.CustomName != "Root Shared" {
		t.Fatalf("expected 'Root Shared' after reset, got %+v", details)
	}
	root.request("PUT", "/api/library/details/"+id+"/name", wire.RenamePackageRequest{Name: "Root Shared V2"}, 200, &details)
	one.request("GET", "/api/library/details/"+id, nil, 200, &details)
	if details.CustomName != "Root Shared V2" {
		t.Fatalf("expected user one to inherit updated root name after clearing override, got %+v", details)
	}

	// Personal override followed by whitespace clears back to root's default.
	one.request("PUT", "/api/library/details/"+id+"/name", wire.RenamePackageRequest{Name: "One Alias"}, 200, &details)
	one.request("PUT", "/api/library/details/"+id+"/name", wire.RenamePackageRequest{Name: "   "}, 200, &details)
	if details.CustomName != "Root Shared V2" {
		t.Fatalf("expected empty rename to revert to root default, got %+v", details)
	}
}

func TestPublicModeStopsIdleHostings(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0700); err != nil {
		t.Fatal(err)
	}
	app, err := newTestServer(server.Config{
		DataDir:            dir,
		Public:             true,
		Admin:              true,
		HostingIdleTimeout:   180 * time.Millisecond,
		HostingSweepInterval: 30 * time.Millisecond,
		Apple: &testApple{
			signIn: func(_ context.Context, login, _, _ string) (account.Session, error) {
				return &fakeApple{owner: strings.Split(login, "@")[0]}, nil
			},
			open: func(record account.Identity) (account.Session, error) {
				return &fakeApple{owner: record.Dsid}, nil
			},
		},
		Artwork: func(context.Context, string) ([]byte, error) { return testIcon(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(app.Handler())
	t.Cleanup(func() { ts.Close(); app.Close() })

	user := newBrowser(t, ts)
	user.login("one@example.test", "fixture")
	item := user.download("1")

	var first wire.Hosting
	user.request("POST", "/api/hostings", wire.Selection{Ids: []string{item.Id}}, 201, &first)

	// UI polling on /api/hostings/{id} and /api/hostings/{id}/progress/{trace} must not keep an idle hosting session alive.
	deadline := time.Now().Add(2 * time.Second)
	expired := false
	for time.Now().Before(deadline) {
		r, err := http.NewRequest("GET", ts.URL+"/api/hostings/"+first.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Host = publicHost
		r.Header.Set("Origin", "https://"+publicHost)
		r.Header.Set("X-Session-Key", user.key)
		resp, err := user.client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			expired = true
			break
		}
		rp, err := http.NewRequest("GET", ts.URL+"/api/hostings/"+first.Id+"/progress/abc1234", nil)
		if err != nil {
			t.Fatal(err)
		}
		rp.Host = publicHost
		rp.Header.Set("Origin", "https://"+publicHost)
		rp.Header.Set("X-Session-Key", user.key)
		respP, err := user.client.Do(rp)
		if err != nil {
			t.Fatal(err)
		}
		respP.Body.Close()
		if respP.StatusCode == http.StatusNotFound {
			expired = true
			break
		}
		if respP.StatusCode != http.StatusOK {
			t.Fatalf("GET progress: got %d, want 200 or 404", respP.StatusCode)
		}
		time.Sleep(35 * time.Millisecond)
	}
	if !expired {
		t.Fatal("expected idle hosting session to auto-stop despite UI polling")
	}
	user.request("GET", "/manifests/"+first.Id+".plist", nil, 404, nil)
	if count := user.state().HostingCount; count != 0 {
		t.Fatalf("expected HostingCount=0 after expiry, got %d", count)
	}

	// Device manifest/delivery activity keeps the hosting session alive past the idle timeout.
	var second wire.Hosting
	user.request("POST", "/api/hostings", wire.Selection{Ids: []string{item.Id}}, 201, &second)
	for range 5 {
		time.Sleep(60 * time.Millisecond)
		user.request("GET", "/manifests/"+second.Id+".plist", nil, 200, nil)
		user.request("GET", "/api/hostings/"+second.Id, nil, 200, nil)
	}

	// Stopping device requests allows the second hosting session to auto-stop.
	deadline = time.Now().Add(2 * time.Second)
	expired = false
	for time.Now().Before(deadline) {
		r, err := http.NewRequest("GET", ts.URL+"/api/hostings/"+second.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Host = publicHost
		r.Header.Set("Origin", "https://"+publicHost)
		r.Header.Set("X-Session-Key", user.key)
		resp, err := user.client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			expired = true
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !expired {
		t.Fatal("expected second hosting session to auto-stop after delivery stopped")
	}
	if count := user.state().HostingCount; count != 0 {
		t.Fatalf("expected HostingCount=0 after second hosting expiry, got %d", count)
	}

	// Local mode hosting sessions with autoStop=false stay alive even with short timeouts configured.
	localDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(localDir, "packages"), 0700); err != nil {
		t.Fatal(err)
	}
	localApp, err := newTestServer(server.Config{
		DataDir:            localDir,
		Public:             false,
		HostingIdleTimeout:   50 * time.Millisecond,
		HostingSweepInterval: 20 * time.Millisecond,
		Artwork:            func(context.Context, string) ([]byte, error) { return testIcon(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	localTs := httptest.NewServer(localApp.Handler())
	t.Cleanup(func() { localTs.Close(); localApp.Close() })

	raw, _ := buildStoreFixtureIpa(t, "com.example.localkeep", "Local Keep", "1.0", "1")
	localStateReq, _ := http.NewRequest("GET", localTs.URL+"/api/state", nil)
	localClient := localTs.Client()
	localResp, err := localClient.Do(localStateReq)
	if err != nil {
		t.Fatal(err)
	}
	var st wire.State
	_ = json.NewDecoder(localResp.Body).Decode(&st)
	localResp.Body.Close()

	imp := importRequest(t, localTs.URL, st.Csrf, "keep.ipa", raw)
	localId := doImport(t, localClient, imp, 201)

	hostingBody, _ := json.Marshal(wire.HostingRequest{Ids: []string{localId}, AutoStop: new(false)})
	startReq, _ := http.NewRequest("POST", localTs.URL+"/api/hostings", bytes.NewReader(hostingBody))
	startReq.Header.Set("X-CSRF-Token", st.Csrf)
	startReq.Header.Set("Content-Type", "application/json")
	startResp, err := localClient.Do(startReq)
	if err != nil {
		t.Fatal(err)
	}
	var localHosting wire.Hosting
	_ = json.NewDecoder(startResp.Body).Decode(&localHosting)
	startResp.Body.Close()
	if startResp.StatusCode != 201 {
		t.Fatalf("local start hosting failed: %d", startResp.StatusCode)
	}

	time.Sleep(150 * time.Millisecond)
	checkReq, _ := http.NewRequest("GET", localTs.URL+"/api/hostings/"+localHosting.Id, nil)
	checkResp, err := localClient.Do(checkReq)
	if err != nil {
		t.Fatal(err)
	}
	checkResp.Body.Close()
	if checkResp.StatusCode != 200 {
		t.Fatalf("expected local hosting session to stay alive, got %d", checkResp.StatusCode)
	}
}

func TestPublicModeCookieOnlyIconAndExport(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0700); err != nil {
		t.Fatal(err)
	}
	app, err := newTestServer(server.Config{
		DataDir: dir,
		Public:  true,
		Admin:   true,
		Apple: &testApple{
			signIn: func(_ context.Context, login, _, _ string) (account.Session, error) {
				return &fakeApple{owner: strings.Split(login, "@")[0]}, nil
			},
			open: func(record account.Identity) (account.Session, error) {
				return &fakeApple{owner: record.Dsid}, nil
			},
		},
		Artwork: func(context.Context, string) ([]byte, error) { return testIcon(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(app.Handler())
	t.Cleanup(func() { ts.Close(); app.Close() })

	user := newBrowser(t, ts)
	user.login("artwork@example.test", "fixture")
	item := user.download("1")
	deadline := time.Now().Add(5 * time.Second)
	for item.Icon == "" {
		if time.Now().After(deadline) {
			t.Fatalf("expected library icon path, got %q", item.Icon)
		}
		time.Sleep(10 * time.Millisecond)
		var page wire.LibraryPage
		user.request("GET", "/api/library", nil, 200, &page)
		for _, entry := range page.Items {
			if entry.Id == item.Id {
				item = entry
				break
			}
		}
	}
	if !strings.HasPrefix(item.Icon, "/api/icons/") {
		t.Fatalf("expected library icon path, got %q", item.Icon)
	}
	var exported wire.FileExport
	user.request("POST", "/api/library/export", wire.Selection{Ids: []string{item.Id}}, 201, &exported)

	getCookieOnly := func(b *browser, path string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest("GET", ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = publicHost
		req.Header.Set("Origin", "https://"+publicHost)
		resp, err := b.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, body
	}

	iconResp, iconBody := getCookieOnly(user, item.Icon)
	if iconResp.StatusCode != http.StatusOK || len(iconBody) == 0 {
		t.Fatalf("cookie-only icon GET = %d (len=%d), want 200 non-empty", iconResp.StatusCode, len(iconBody))
	}
	if setCookie := iconResp.Header.Get("Set-Cookie"); setCookie != "" {
		t.Fatalf("cookie-only icon GET must not emit Set-Cookie, got %q", setCookie)
	}

	exportResp, exportBody := getCookieOnly(user, exported.Url)
	if exportResp.StatusCode != http.StatusOK || len(exportBody) == 0 {
		t.Fatalf("cookie-only export GET = %d (len=%d), want 200 non-empty", exportResp.StatusCode, len(exportBody))
	}

	stranger := newBrowser(t, ts)
	strangerResp, _ := getCookieOnly(stranger, item.Icon)
	if strangerResp.StatusCode != http.StatusNotFound {
		t.Fatalf("stranger icon GET = %d, want 404", strangerResp.StatusCode)
	}
}

func TestPublicLastDeviceIdPreferredAndClearedOnDelete(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := server.Config{DataDir: dir, Public: true, Admin: true, Apple: &testApple{signIn: func(context.Context, string, string, string) (account.Session, error) {
		return &fakeApple{owner: "lastdev-owner"}, nil
	}}}
	app, err := newTestServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(app.Handler())
	defer func() { ts.Close(); app.Close() }()

	currentOf := func(b *browser) wire.DeviceSummary {
		t.Helper()
		var list wire.DeviceList
		b.request("GET", "/api/admin/devices", nil, 200, &list)
		for _, item := range list.Items {
			if item.Current {
				return item
			}
		}
		t.Fatalf("no current device in %+v", list.Items)
		return wire.DeviceSummary{}
	}

	b1 := newBrowser(t, ts)
	b1.login("lastdev@example.test", "fixture")
	first := currentOf(b1)

	// Add and edit a spare device: must NOT override LastDeviceId for second browser.
	var spare wire.DeviceSummary
	time.Sleep(15 * time.Millisecond)
	b1.request("POST", "/api/admin/devices", nil, 201, &spare)
	spareSettings := spare.Settings
	spareSettings.Locale = "en-GB"
	b1.request("PUT", "/api/admin/devices/"+spare.Id, spareSettings, 200, nil)

	b2 := newBrowser(t, ts)
	b2.login("lastdev@example.test", "fixture")
	if got := currentOf(b2); got.Id != first.Id {
		t.Fatalf("second browser picked %s, want LastDeviceId %s (spare=%s)", got.Id, first.Id, spare.Id)
	}

	// Switch b1 to spare (updates LastDeviceId to spare), then delete first from b1 -> b2 must still keep spare.
	b1.request("POST", "/api/admin/devices/"+spare.Id+"/activate", nil, 200, nil)
	b1.login("lastdev@example.test", "fixture")
	if got := currentOf(b1); got.Id != spare.Id {
		t.Fatalf("b1 did not activate spare: %+v", got)
	}

	// Now delete spare from b2 -> must clear LastDeviceId.
	b2.request("POST", "/api/admin/devices/delete", wire.DeviceIdsRequest{Ids: []string{spare.Id}}, 409, nil)
	b1.request("POST", "/api/logout", nil, 204, nil)
	b2.request("POST", "/api/admin/devices/delete", wire.DeviceIdsRequest{Ids: []string{spare.Id}}, 204, nil)

	b3 := newBrowser(t, ts)
	b3.login("lastdev@example.test", "fixture")
	if got := currentOf(b3); got.Id != first.Id {
		t.Fatalf("third browser after deleting LastDeviceId picked %s, want fallback %s", got.Id, first.Id)
	}
}
