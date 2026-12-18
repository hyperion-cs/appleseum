package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	server "appleseum/backend/internal/app"
	"appleseum/backend/internal/db"
	"appleseum/backend/internal/wire"
)

type timedApple struct{ fakeApple }

func (*timedApple) SessionTimes() (time.Time, time.Time) {
	return time.Unix(1_700_000_000, 0), time.Unix(1_700_000_060, 0)
}

func (c *timedApple) SessionParameters() applekit.SessionParameters {
	p := c.fakeApple.SessionParameters()
	p.AuthenticatedAt, p.LastSuccessAt = c.SessionTimes()
	return p
}

func adminHarness(t *testing.T, dir string, admin bool) *harness {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0700); err != nil {
		t.Fatal(err)
	}
	app, err := newTestServer(server.Config{DataDir: dir, Admin: admin, Apple: &testApple{signIn: func(context.Context, string, string, string) (account.Session, error) {
		return &timedApple{fakeApple{owner: "owner"}}, nil
	}}})
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{app: app, http: httptest.NewServer(app.Handler()), dist: httptest.NewServer(app.Distribution()), client: &http.Client{Timeout: 5 * time.Second}}
	var state wire.State
	h.request(t, "GET", "/api/state", nil, 200, &state)
	h.csrf = state.Csrf
	if state.Mode.Admin != admin || state.Mode.Debug {
		t.Fatal("admin/debug flags coupled")
	}
	return h
}

func TestAdminDeviceGateAndPersistence(t *testing.T) {
	dir := t.TempDir()
	off := adminHarness(t, dir, false)
	for _, x := range []struct{ method, path string }{
		{"GET", "/api/admin/devices"},
		{"POST", "/api/admin/devices"},
		{"POST", "/api/admin/devices/import"},
		{"PUT", "/api/admin/devices/01900000-0000-7000-8000-000000000001"},
		{"POST", "/api/admin/devices/01900000-0000-7000-8000-000000000001/activate"},
		{"POST", "/api/admin/devices/export"},
		{"POST", "/api/admin/devices/delete"},
	} {
		off.request(t, x.method, x.path, nil, 404, nil)
	}
	assertNoStoredDevice(t, dir)
	off.close()
	h := adminHarness(t, dir, true)
	defer func() {
		if h != nil {
			h.close()
		}
	}()
	var list wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 1 {
		t.Fatalf("expected 1 initial device, got %d", len(list.Items))
	}
	first := list.Items[0]
	if first.Id == "" || first.DeviceId == "" || first.Settings.Model == "" || first.Settings.OsVersion == "" || first.Settings.Locale != "en-US" || first.Settings.TimeZone != "UTC" || !first.Current {
		t.Fatal("missing initial device settings")
	}
	req, _ := http.NewRequest("POST", h.http.URL+"/api/admin/devices", nil)
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatal("create bypassed CSRF")
	}
	d := first.Settings
	d.TimeZone = "Missing/Zone"
	h.request(t, "PUT", "/api/admin/devices/"+first.Id, d, 400, nil)
	h.request(t, "PUT", "/api/admin/devices/"+first.Id, map[string]any{"language": "en-us", "locale": "en_US", "timeZone": "UTC", "complianceId": "US", "model": "injected"}, 400, nil)
	d = first.Settings
	d.Model, d.OsVersion = "MacBookAir9,1", "15.7"
	d.Locale = "ru-KZ"
	d.TimeZone = "Asia/Almaty"
	var updated wire.DeviceSummary
	h.request(t, "PUT", "/api/admin/devices/"+first.Id, d, 200, &updated)
	if updated.DeviceId == first.DeviceId || updated.Guid == first.Guid || updated.Settings != d {
		t.Fatal("model change failed to replace identity")
	}
	rawDevice := storedDeviceProfile(t, dir)
	if rawDevice.Settings != (applekit.DeviceSettings{Model: "MacBookAir9,1", OsVersion: "15.7", Language: "ru-kz", Locale: "ru_KZ", ComplianceId: "KZ", TimeZone: "Asia/Almaty"}) {
		t.Fatal("unified locale did not reach Apple metadata", rawDevice.Settings)
	}
	h.close()
	h = adminHarness(t, dir, true)
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 1 || !reflect.DeepEqual(list.Items[0], updated) {
		t.Fatal("settings lost across restart")
	}
	var created, activated wire.DeviceSummary
	h.request(t, "POST", "/api/admin/devices", nil, 201, &created)
	if created.Current || created.Id == updated.Id || created.DeviceId == updated.DeviceId {
		t.Fatal("created device unexpectedly became current or reused identity")
	}
	h.request(t, "POST", "/api/admin/devices/"+created.Id+"/activate", nil, 200, &activated)
	if stored := storedDeviceProfile(t, dir); !activated.Current || activated.DeviceId != created.DeviceId || stored.IdmsProvisioned || stored.AmdProvisioned {
		t.Fatal("activate did not switch current device")
	}
}

func TestUnifiedDeviceLocaleValidationAndMetadata(t *testing.T) {
	dir := t.TempDir()
	h := adminHarness(t, dir, true)
	defer h.close()
	var list wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	id := list.Items[0].Id
	for _, locale := range []string{"en", "und-US", "ru_RU", "en-001", "en-ZZ", "en-US-u-ca-gregory", "xx-US", "en-US\r\nInjected: value"} {
		h.request(t, "PUT", "/api/admin/devices/"+id, wire.DeviceSettings{Model: "MacBookPro18,1", OsVersion: "26.5", Locale: locale, TimeZone: "UTC"}, 400, nil)
	}
	for _, platform := range []struct{ model, version string }{{"MacBookAir8,2", "15.7"}, {"MacBookAir9,1", "26.5"}, {"Mac17,3", "15.7"}, {"MacBookPro18,1", "26.5\r\nInjected: value"}} {
		h.request(t, "PUT", "/api/admin/devices/"+id, wire.DeviceSettings{Model: platform.model, OsVersion: platform.version, Locale: "en-US", TimeZone: "UTC"}, 400, nil)
	}
	for _, tc := range []struct {
		locale, canonical, language, appleLocale, region string
	}{
		{"en-gb", "en-GB", "en-gb", "en_GB", "GB"},
		{"sr-Latn-RS", "sr-Latn-RS", "sr-latn-rs", "sr_Latn_RS", "RS"},
		{"kk-KZ", "kk-KZ", "kk-kz", "kk_KZ", "KZ"},
	} {
		var profile wire.DeviceSummary
		h.request(t, "PUT", "/api/admin/devices/"+id, wire.DeviceSettings{Model: "MacBookPro18,1", OsVersion: "26.5", Locale: tc.locale, TimeZone: "UTC"}, 200, &profile)
		if profile.Settings.Locale != tc.canonical {
			t.Fatal("locale not canonicalized", profile.Settings)
		}
		device := storedDeviceProfile(t, dir)
		want := applekit.DeviceSettings{Model: "MacBookPro18,1", OsVersion: "26.5", Language: tc.language, Locale: tc.appleLocale, ComplianceId: tc.region, TimeZone: "UTC"}
		if device.Settings != want {
			t.Fatal("wrong Apple metadata", device.Settings)
		}
	}
}

func TestDeviceLocaleReadDoesNotRewriteAppleSettings(t *testing.T) {
	dir := t.TempDir()
	seeded := seedDevice(t, dir, applekit.DeviceSettings{Model: "MacBookPro18,1", OsVersion: "26.5", Language: "ru-ru", Locale: "ru_RU", ComplianceId: "KZ", TimeZone: "Asia/Almaty"})
	before := storedDeviceState(t, dir)
	h := adminHarness(t, dir, true)
	defer h.close()
	var list wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	profile := list.Items[0]
	if !bytes.Equal(before, storedDeviceState(t, dir)) || profile.DeviceId != seeded.Id || profile.Guid != seeded.Guid {
		t.Fatal("reading the unified locale changed the stored device")
	}
	if profile.Settings != (wire.DeviceSettings{Model: "MacBookPro18,1", OsVersion: "26.5", Locale: "ru-KZ", TimeZone: "Asia/Almaty"}) {
		t.Fatal("language and region not combined", profile.Settings)
	}
}

func TestDeviceChangesIgnoreAnotherSessionsQueue(t *testing.T) {
	dir := t.TempDir()
	h := adminHarness(t, dir, true)
	defer h.close()
	var list wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	var other wire.DeviceSummary
	h.request(t, "POST", "/api/admin/devices", nil, 201, &other)
	conn, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Exec("INSERT OR IGNORE INTO accounts(id) VALUES('other')")
	_, err = conn.Exec("INSERT INTO packages(id,app_id,account_id,name,created_at) VALUES('fixture',1,'other','Fixture','2026-11-03T00:00:00Z')")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec("INSERT INTO downloads(package_id,status) VALUES('fixture','queued')"); err != nil {
		t.Fatal(err)
	}
	h.request(t, "POST", "/api/admin/devices/"+other.Id+"/activate", nil, 200, nil)
}

func TestProfileSummaryIsLocalAndScopedToAccount(t *testing.T) {
	dir := t.TempDir()
	h := adminHarness(t, dir, false)
	defer h.close()
	h.request(t, "GET", "/api/profile", nil, 401, nil)
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "synthetic@example.test", Password: "private"}, 200, nil)
	conn, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, err = conn.Exec("INSERT INTO catalog(id,account_id,app_id,name,delisted) VALUES('first','owner',1,'First',1),('second','owner',2,'Second',0),('other','other',3,'Other',1)")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Exec("INSERT OR IGNORE INTO accounts(id) VALUES('other')")
	_, err = conn.Exec("INSERT INTO packages(id,app_id,name,account_id,bundle,version,size,created_at) VALUES('file1',1,'First','owner','test.first','1',123,'2026-11-03T00:00:00Z'),('file2',3,'Other','other','test.other','1',999,'2026-11-03T00:00:00Z')")
	if err != nil {
		t.Fatal(err)
	}
	var result wire.ProfileSummary
	raw := h.request(t, "GET", "/api/profile", nil, 200, &result)
	if result.CatalogApps != 2 || result.DelistedApps != 1 || result.SignedInAt != "2023-11-14T22:13:20Z" || result.PasswordSaved || result.Drm.Status != wire.DrmAbsent {
		t.Fatal("wrong account summary", result)
	}
	var doc map[string]any
	json.Unmarshal(raw, &doc)
	if len(doc) != 5 {
		t.Fatal("unexpected profile fields", len(doc), doc)
	}
}

func TestLocalMetadataChangesKeepSessionAndRegistration(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0700); err != nil {
		t.Fatal(err)
	}
	client := &timedApple{fakeApple{owner: "owner"}}
	restores := 0
	var restoredSettings applekit.DeviceSettings
	app, err := newTestServer(server.Config{DataDir: dir, Admin: true,
		Apple: &testApple{signIn: func(context.Context, string, string, string) (account.Session, error) {
			return client, nil
		}, open: func(db.Identity) (account.Session, error) {
			restores++
			restoredSettings = storedDeviceProfile(t, dir).Settings
			return client, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{app: app, http: httptest.NewServer(app.Handler()), client: &http.Client{Timeout: 5 * time.Second}, dist: httptest.NewServer(app.Distribution())}
	defer h.close()
	var state wire.State
	h.request(t, "GET", "/api/state", nil, 200, &state)
	h.csrf = state.Csrf
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "synthetic@example.test", Password: "fixture", Remember: true}, 200, nil)
	var list wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	before := list.Items[0]
	settings := before.Settings
	settings.Locale, settings.TimeZone = "ru-KZ", "Asia/Almaty"
	var after wire.DeviceSummary
	h.request(t, "PUT", "/api/admin/devices/"+before.Id, settings, 200, &after)
	h.request(t, "GET", "/api/state", nil, 200, &state)
	if after.DeviceId != before.DeviceId || after.Settings != settings || state.Account == nil || credentialCount(t, dir) != 1 {
		t.Fatal("metadata update changed the identity or ended the session")
	}
	if restores != 0 {
		t.Fatal("local metadata update opened Apple secrets")
	}
	h.refresh(t)
	if restores != 1 || restoredSettings.Locale != "ru_KZ" || restoredSettings.TimeZone != "Asia/Almaty" {
		t.Fatal("next Apple operation did not read the updated metadata")
	}
	stored := storedDeviceState(t, dir)
	conn := deviceDb(t, dir)
	if _, err := conn.Exec("CREATE TRIGGER reject_device BEFORE UPDATE ON devices BEGIN SELECT RAISE(FAIL,'synthetic storage failure'); END"); err != nil {
		t.Fatal(err)
	}
	settings.Locale, settings.TimeZone = "en-GB", "Europe/London"
	h.request(t, "PUT", "/api/admin/devices/"+before.Id, settings, 500, nil)
	if restores != 1 || !bytes.Equal(stored, storedDeviceState(t, dir)) {
		t.Fatal("failed metadata update was not rolled back")
	}
}

func TestLocalIdentityChangesSignOutAtomically(t *testing.T) {
	defaults := account.DeviceSettings(applekit.DefDeviceSettings())
	for _, action := range []string{"model", "activate"} {
		t.Run(action, func(t *testing.T) {
			dir := t.TempDir()
			h := adminHarness(t, dir, true)
			defer h.close()
			var list wire.DeviceList
			h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
			activeId := list.Items[0].Id
			settings := wire.DeviceSettings{Model: "MacBookAir9,1", OsVersion: "15.7", Locale: "en-US", TimeZone: "UTC"}
			var before, second, after wire.DeviceSummary
			h.request(t, "PUT", "/api/admin/devices/"+activeId, settings, 200, &before)
			if action == "activate" {
				h.request(t, "POST", "/api/admin/devices", nil, 201, &second)
			}
			h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "synthetic@example.test", Password: "fixture", Remember: true}, 200, nil)
			conn := deviceDb(t, dir)
			if _, err := conn.Exec("INSERT INTO packages(id,app_id,account_id,name,created_at) VALUES('fixture',1,'owner','Fixture','2026-11-03T00:00:00Z')"); err != nil {
				t.Fatal(err)
			}
			// Keep the fixture queued even if the login wake reaches the worker late.
			if _, err := conn.Exec("CREATE TRIGGER hold_fixture_queue BEFORE UPDATE OF status ON downloads WHEN OLD.package_id='fixture' AND NEW.status='downloading' BEGIN SELECT RAISE(FAIL,'hold synthetic queue'); END"); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec("INSERT INTO downloads(package_id,session_id,status) VALUES('fixture','local','queued')"); err != nil {
				t.Fatal(err)
			}
			method, path := "POST", "/api/admin/devices/"+second.Id+"/activate"
			var body any
			if action == "model" {
				method, path, body = "PUT", "/api/admin/devices/"+activeId, defaults
			}
			stored := storedDeviceState(t, dir)
			if _, err := conn.Exec("CREATE TRIGGER reject_signout BEFORE UPDATE OF secrets ON sessions WHEN NEW.secrets IS NULL BEGIN SELECT RAISE(FAIL,'synthetic storage failure'); END"); err != nil {
				t.Fatal(err)
			}
			h.request(t, method, path, body, 500, nil)
			var state wire.State
			h.request(t, "GET", "/api/state", nil, 200, &state)
			if state.Account == nil || credentialCount(t, dir) != 1 || !bytes.Equal(stored, storedDeviceState(t, dir)) {
				t.Fatal("failed identity change modified the device or signed out")
			}
			if _, err := conn.Exec("DROP TRIGGER reject_signout"); err != nil {
				t.Fatal(err)
			}
			h.request(t, method, path, body, 200, &after)
			h.request(t, "GET", "/api/state", nil, 200, &state)
			if after.DeviceId == before.DeviceId || after.Guid == before.Guid || state.Account != nil || credentialCount(t, dir) != 0 {
				t.Fatal("identity change retained the old identity or session")
			}
			var status string
			if err := conn.QueryRow("SELECT status FROM downloads WHERE package_id='fixture'").Scan(&status); err != nil || status != "canceled" {
				t.Fatal("identity change did not cancel the old queue", status, err)
			}
		})
	}
}

func TestSignedInOsChangesKeepSessionAndRollbackOnFailure(t *testing.T) {
	dir := t.TempDir()
	// Apple's language and compliance region may differ from the unified locale.
	seedDevice(t, dir, applekit.DeviceSettings{Model: "MacBookPro18,1", OsVersion: "26.5", Language: "en-gb", Locale: "en_GB", ComplianceId: "US", TimeZone: "UTC"})
	client := &timedApple{fakeApple{owner: "owner"}}
	restoredVersion := ""
	logins := 0

	open := func() *harness {
		app, err := newTestServer(server.Config{DataDir: dir, Admin: true,
			Apple: &testApple{signIn: func(context.Context, string, string, string) (account.Session, error) {
				logins++
				return client, nil
			}, open: func(record db.Identity) (account.Session, error) {
				restoredVersion = storedDeviceProfile(t, dir).Settings.OsVersion
				return client, nil
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		h := &harness{app: app, http: httptest.NewServer(app.Handler()), dist: httptest.NewServer(app.Distribution()), client: &http.Client{Timeout: 5 * time.Second}}
		var state wire.State
		h.request(t, "GET", "/api/state", nil, 200, &state)
		h.csrf = state.Csrf
		return h
	}

	h := open()
	defer func() { h.close() }()
	var list wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	before := list.Items[0]
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "synthetic@example.test", Password: "private", Remember: true}, 200, nil)
	settings := before.Settings
	settings.OsVersion = "27.2"
	var after wire.DeviceSummary
	h.request(t, "PUT", "/api/admin/devices/"+before.Id, settings, 200, &after)
	if after.DeviceId != before.DeviceId || after.Guid != before.Guid || after.Settings != settings || restoredVersion != "" || logins != 1 {
		t.Fatal("OS update replaced identity or session")
	}
	device := storedDeviceProfile(t, dir)
	if device.Settings.Language != "en-gb" || device.Settings.Locale != "en_GB" || device.Settings.ComplianceId != "US" {
		t.Fatal("OS update rewrote locale metadata")
	}
	var state wire.State
	h.request(t, "GET", "/api/state", nil, 200, &state)
	if state.Account == nil || state.Auth.State != wire.AuthReady || signedInAt(state) != "2023-11-14T22:13:20Z" {
		t.Fatal("OS update ended the session or changed its sign-in time")
	}
	h.refresh(t)
	if restoredVersion != "27.2" {
		t.Fatal("next Apple operation did not use the new OS version")
	}
	conn, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var session []byte

	if err := conn.QueryRow("SELECT secrets FROM sessions WHERE id='local'").Scan(&session); err != nil {
		t.Fatal(err)
	}
	if credentialCount(t, dir) != 1 {
		t.Fatal("OS update removed credentials")
	}
	raw := storedDeviceState(t, dir)
	settings.OsVersion = "15.7"
	// A failed device write must roll back session metadata too.
	if _, err := conn.Exec("CREATE TRIGGER reject_device BEFORE UPDATE ON devices BEGIN SELECT RAISE(FAIL,'synthetic storage failure'); END"); err != nil {
		t.Fatal(err)
	}
	h.request(t, "PUT", "/api/admin/devices/"+before.Id, settings, 500, nil)
	if _, err := conn.Exec("DROP TRIGGER reject_device"); err != nil {
		t.Fatal(err)
	}
	current := storedDeviceState(t, dir)
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	after = list.Items[0]
	if after.Settings.OsVersion != "27.2" {
		t.Fatal("failed OS update published draft device settings")
	}
	var saved []byte
	if err := conn.QueryRow("SELECT secrets FROM sessions WHERE id='local'").Scan(&saved); err != nil {
		t.Fatal(err)
	}
	if restoredVersion != "27.2" || !bytes.Equal(raw, current) || !bytes.Equal(session, saved) {
		t.Fatal("failed OS update changed device or session")
	}
	h.close()
	h = open()
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	after = list.Items[0]
	h.request(t, "GET", "/api/state", nil, 200, &state)
	if state.Account == nil || after.Id != before.Id || after.Settings.OsVersion != "27.2" || restoredVersion != "27.2" || logins != 1 {
		t.Fatal("OS update lost session on restart")
	}
}

func TestDeviceManagerLifecycleExportImportAndDelete(t *testing.T) {
	dir := t.TempDir()
	h := adminHarness(t, dir, true)
	defer h.close()

	var list wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 1 || !list.Items[0].Current {
		t.Fatalf("expected 1 current device, got %+v", list.Items)
	}
	first := list.Items[0]

	// Deleting current device is rejected with 409 device_in_use.
	var fail struct{ Code string }
	h.request(t, "POST", "/api/admin/devices/delete", wire.DeviceIdsRequest{Ids: []string{first.Id}}, 409, &fail)
	if fail.Code != "device_in_use" {
		t.Fatalf("expected device_in_use, got %+v", fail)
	}

	var second wire.DeviceSummary
	time.Sleep(15 * time.Millisecond)
	h.request(t, "POST", "/api/admin/devices", nil, 201, &second)
	if second.Current {
		t.Fatal("newly created second device should not auto-activate")
	}
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 2 || list.Items[0].Id != first.Id || !list.Items[0].Current {
		t.Fatalf("active device must remain first in list: %+v", list.Items)
	}

	// Single and batch export.
	var singleExp, batchExp wire.DeviceExport
	h.request(t, "POST", "/api/admin/devices/export", wire.DeviceIdsRequest{Ids: []string{first.Id}}, 200, &singleExp)
	if singleExp.Token == "" || singleExp.Json == "" || singleExp.Count != 1 {
		t.Fatalf("unexpected single export: %+v", singleExp)
	}
	h.request(t, "POST", "/api/admin/devices/export", wire.DeviceIdsRequest{Ids: []string{first.Id, second.Id}}, 200, &batchExp)
	if batchExp.Token != "" || batchExp.Json == "" || batchExp.Count != 2 {
		t.Fatalf("unexpected batch export: %+v", batchExp)
	}

	// Delete non-current device, then re-import via batch JSON and verify in-place update + creation.
	h.request(t, "POST", "/api/admin/devices/delete", wire.DeviceIdsRequest{Ids: []string{second.Id}}, 204, nil)
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 1 {
		t.Fatalf("expected 1 device after delete, got %d", len(list.Items))
	}

	h.request(t, "POST", "/api/admin/devices/import", wire.DeviceImportRequest{Data: "not-valid"}, 400, &fail)
	if fail.Code != "invalid_device_data" {
		t.Fatalf("expected invalid_device_data, got %+v", fail)
	}

	var imported wire.DeviceImportResult
	h.request(t, "POST", "/api/admin/devices/import", wire.DeviceImportRequest{Data: batchExp.Json}, 200, &imported)
	if len(imported.Items) != 2 {
		t.Fatalf("expected 2 imported items, got %+v", imported.Items)
	}
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 2 || list.Items[0].Id != first.Id {
		t.Fatalf("unexpected devices after batch import: %+v", list.Items)
	}

	// Activating an imported device before local login keeps it selected on login (not overridden by FindLoginDevice).
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "synthetic@example.test", Password: "fixture", Remember: true}, 200, nil)
	otherId := list.Items[1].Id
	h.request(t, "POST", "/api/admin/devices/"+otherId+"/activate", nil, 200, nil)
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "synthetic@example.test", Password: "fixture", Remember: true}, 200, nil)
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	if list.Items[0].Id != otherId || !list.Items[0].Current {
		t.Fatalf("local login overrode manually activated device: %+v", list.Items)
	}

	// Activating an unknown device returns 404 without ending the signed-in session.
	h.request(t, "POST", "/api/admin/devices/00000000-0000-4000-8000-999999999999/activate", nil, 404, nil)
	var state wire.State
	h.request(t, "GET", "/api/state", nil, 200, &state)
	if state.Account == nil {
		t.Fatal("failed device activation signed out the active session")
	}

	// Importing over the active device ends the active Apple session and updates its settings.
	var activeExp wire.DeviceExport
	h.request(t, "POST", "/api/admin/devices/export", wire.DeviceIdsRequest{Ids: []string{otherId}}, 200, &activeExp)
	var importedActive wire.DeviceImportResult
	h.request(t, "POST", "/api/admin/devices/import", wire.DeviceImportRequest{Data: activeExp.Token}, 200, &importedActive)
	if len(importedActive.Items) != 1 || !importedActive.Items[0].Current {
		t.Fatalf("expected active imported device summary, got %+v", importedActive.Items)
	}
	h.request(t, "GET", "/api/state", nil, 200, &state)
	if state.Account != nil {
		t.Fatal("importing over the active device retained the Apple session")
	}
}
