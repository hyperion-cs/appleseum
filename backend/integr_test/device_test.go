package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	server "appleseum/backend/internal/app"
	"appleseum/backend/internal/vault"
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
	seedDevice(t, dir, applekit.DeviceSettings{Model: "MacBookPro18,1", OsVersion: "26.5", Language: "en-us", Locale: "en_US", ComplianceId: "US", TimeZone: "UTC"})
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
	if first.Id == "" || first.DeviceId == "" || first.Settings.Model != "MacBookPro18,1" || first.Settings.OsVersion != "26.5" || first.Settings.Locale != "en-US" || first.Settings.TimeZone != "UTC" || !first.Current {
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
	// Unprovisioned, signed-out device allows changing hardware model without rotating identity.
	if first.ModelLocked {
		t.Fatal("fresh unprovisioned device should not have modelLocked")
	}
	d = first.Settings
	nextModel := "Mac15,13"
	if first.Settings.Model == nextModel {
		nextModel = "Mac14,2"
	}
	d.Model, d.OsVersion = nextModel, "26.5"
	var remodeled wire.DeviceSummary
	h.request(t, "PUT", "/api/admin/devices/"+first.Id, d, 200, &remodeled)
	if remodeled.DeviceId != first.DeviceId || remodeled.Guid != first.Guid || remodeled.Settings != d || remodeled.ModelLocked {
		t.Fatalf("unexpected remodeled device: %+v", remodeled)
	}
	if len(first.SerialNumber) != 10 || remodeled.SerialNumber != first.SerialNumber {
		t.Fatalf("unexpected serialNumber: before=%q after=%q", first.SerialNumber, remodeled.SerialNumber)
	}
	if remodeled.ModelName == first.ModelName || remodeled.MachineName != first.MachineName {
		t.Fatalf("unexpected display names after model change: before=%+v after=%+v", first, remodeled)
	}
	d.Locale = "ru-KZ"
	d.TimeZone = "Asia/Almaty"
	var updated wire.DeviceSummary
	h.request(t, "PUT", "/api/admin/devices/"+first.Id, d, 200, &updated)
	if updated.DeviceId != first.DeviceId || updated.Guid != first.Guid || updated.Settings != d {
		t.Fatal("settings update replaced identity or failed to persist", updated)
	}
	rawDevice := storedDeviceProfile(t, dir)
	if rawDevice.Settings != (applekit.DeviceSettings{Model: nextModel, OsVersion: "26.5", Language: "ru-kz", Locale: "ru_KZ", ComplianceId: "KZ", TimeZone: "Asia/Almaty"}) {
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
	// Once signed in on the active device, modelLocked becomes true and model changes are rejected.
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "person@example.test", Password: "fixture"}, 200, nil)
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	var signedInDev wire.DeviceSummary
	for _, item := range list.Items {
		if item.Id == activated.Id {
			signedInDev = item
		}
	}
	if !signedInDev.ModelLocked {
		t.Fatalf("signed-in active device should have modelLocked=true: %+v", signedInDev)
	}
	badModel := signedInDev.Settings
	badModel.Model, badModel.OsVersion = "Mac15,13", "26.5"
	if badModel.Model == signedInDev.Settings.Model {
		badModel.Model, badModel.OsVersion = "MacBookPro18,1", "26.5"
	}
	var fail struct{ Code string }
	h.request(t, "PUT", "/api/admin/devices/"+signedInDev.Id, badModel, 400, &fail)
	if fail.Code != "invalid_device_settings" {
		t.Fatalf("expected invalid_device_settings on locked model change, got %+v", fail)
	}
}

func TestUnifiedDeviceLocaleValidationAndMetadata(t *testing.T) {
	dir := t.TempDir()
	seedDevice(t, dir, applekit.DeviceSettings{Model: "MacBookPro18,1", OsVersion: "26.5", Language: "en-us", Locale: "en_US", ComplianceId: "US", TimeZone: "UTC"})
	h := adminHarness(t, dir, true)
	defer h.close()
	var list wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	id := list.Items[0].Id
	for _, locale := range []string{"en", "und-US", "ru_RU", "en-001", "en-ZZ", "en-US-u-ca-gregory", "xx-US", "en-US\r\nInjected: value"} {
		h.request(t, "PUT", "/api/admin/devices/"+id, wire.DeviceSettings{Model: "MacBookPro18,1", OsVersion: "26.5", Locale: locale, TimeZone: "UTC"}, 400, nil)
	}
	for _, platform := range []struct{ model, version string }{{"MacBookAir8,2", "15.7"}, {"MacBookAir9,1", "15.7"}, {"MacBookAir9,1", "26.5"}, {"Mac15,13", "15.7"}, {"Mac15,13", "26.6.2"}, {"Mac17,7", "26.5"}, {"Mac17,3", "15.7"}, {"Mac18,1", "27.3.1"}, {"MacBookPro18,1", "27.2"}, {"MacBookPro18,1", "26.5\r\nInjected: value"}} {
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
	if len(list.Items) != 0 {
		t.Fatalf("expected 0 devices before creation, got %d", len(list.Items))
	}
	var createdFirst wire.DeviceSummary
	h.request(t, "POST", "/api/admin/devices", nil, 201, &createdFirst)
	var other wire.DeviceSummary
	h.request(t, "POST", "/api/admin/devices", nil, 201, &other)
	conn, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Exec("INSERT OR IGNORE INTO accounts(anch,vault) VALUES('other',X'')")
	_, err = conn.Exec("INSERT INTO packages(id,app_id,account_anch,name,created_at) VALUES('fixture',1,'other','Fixture','2026-11-03T00:00:00Z')")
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
	var ownerAnch string
	if err := conn.QueryRow("SELECT anch FROM accounts LIMIT 1").Scan(&ownerAnch); err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec("INSERT INTO catalog(id,account_anch,app_id,name,delisted) VALUES('first',?,1,'First',1),('second',?,2,'Second',0),('other','other',3,'Other',1)", ownerAnch, ownerAnch)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Exec("INSERT OR IGNORE INTO accounts(anch,vault) VALUES('other',X'')")
	_, err = conn.Exec("INSERT INTO packages(id,app_id,name,account_anch,bundle,version,size,created_at) VALUES('file1',1,'First',?,'test.first','1',123,'2026-11-03T00:00:00Z'),('file2',3,'Other','other','test.other','1',999,'2026-11-03T00:00:00Z')", ownerAnch)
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
	if len(doc) != 6 {
		t.Fatal("unexpected profile fields", len(doc), doc)
	}
	if len(result.Logins) != 2 {
		t.Fatal("unexpected profile logins", result.Logins)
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
		}, open: func(account.Identity) (account.Session, error) {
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
	if len(list.Items) != 1 {
		t.Fatalf("expected 1 device after login, got %d", len(list.Items))
	}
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
	if _, err := conn.Exec("CREATE TRIGGER reject_device BEFORE UPDATE ON sessions BEGIN SELECT RAISE(FAIL,'synthetic storage failure'); END"); err != nil {
		t.Fatal(err)
	}
	settings.Locale, settings.TimeZone = "en-GB", "Europe/London"
	h.request(t, "PUT", "/api/admin/devices/"+before.Id, settings, 500, nil)
	if restores != 1 || !bytes.Equal(stored, storedDeviceState(t, dir)) {
		t.Fatal("failed metadata update was not rolled back")
	}
}

func TestLocalIdentityChangesSignOutAtomically(t *testing.T) {
	dir := t.TempDir()
	seedDevice(t, dir, applekit.DeviceSettings{Model: "Mac15,13", OsVersion: "26.5", Language: "en-us", Locale: "en_US", ComplianceId: "US", TimeZone: "UTC"})
	h := adminHarness(t, dir, true)
	defer h.close()
	var list wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	before := list.Items[0]
	var second, after wire.DeviceSummary
	h.request(t, "POST", "/api/admin/devices", nil, 201, &second)
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "synthetic@example.test", Password: "fixture", Remember: true}, 200, nil)
	conn := deviceDb(t, dir)
	var ownerAnch string
	if err := conn.QueryRow("SELECT anch FROM accounts LIMIT 1").Scan(&ownerAnch); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("INSERT INTO packages(id,app_id,account_anch,name,created_at) VALUES('fixture',1,?,'Fixture','2026-11-03T00:00:00Z')", ownerAnch); err != nil {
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
	stored := storedDeviceState(t, dir)
	if _, err := conn.Exec("CREATE TRIGGER reject_signout BEFORE UPDATE OF vault ON sessions BEGIN SELECT RAISE(FAIL,'synthetic storage failure'); END"); err != nil {
		t.Fatal(err)
	}
	h.request(t, method, path, nil, 500, nil)
	var state wire.State
	h.request(t, "GET", "/api/state", nil, 200, &state)
	if state.Account == nil || credentialCount(t, dir) != 1 || !bytes.Equal(stored, storedDeviceState(t, dir)) {
		t.Fatal("failed identity change modified the device or signed out")
	}
	if _, err := conn.Exec("DROP TRIGGER reject_signout"); err != nil {
		t.Fatal(err)
	}
	h.request(t, method, path, nil, 200, &after)
	h.request(t, "GET", "/api/state", nil, 200, &state)
	if after.DeviceId == before.DeviceId || after.Guid == before.Guid || state.Account != nil || credentialCount(t, dir) != 0 {
		t.Fatal("identity change retained the old identity or session")
	}
	var status string
	if err := conn.QueryRow("SELECT status FROM downloads WHERE package_id='fixture'").Scan(&status); err != nil || status != "canceled" {
		t.Fatal("identity change did not cancel the old queue", status, err)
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
			}, open: func(record account.Identity) (account.Session, error) {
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
	targetOs := before.Settings.OsVersion
	for _, version := range applekit.MacOsVersions() {
		candidate := applekit.DeviceSettings{Model: before.Settings.Model, OsVersion: version.Version, Language: "en-gb", Locale: "en_GB", ComplianceId: "US", TimeZone: "UTC"}
		if version.Version != before.Settings.OsVersion && applekit.ValidDeviceSettings(candidate) {
			targetOs = version.Version
			break
		}
	}
	settings := before.Settings
	settings.OsVersion = targetOs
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
	if restoredVersion != targetOs {
		t.Fatal("next Apple operation did not use the new OS version")
	}
	conn, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var session []byte

	if err := conn.QueryRow("SELECT vault FROM sessions WHERE id='local'").Scan(&session); err != nil {
		t.Fatal(err)
	}
	if credentialCount(t, dir) != 1 {
		t.Fatal("OS update removed credentials")
	}
	raw := storedDeviceState(t, dir)
	failed := settings
	if targetOs != before.Settings.OsVersion {
		failed.OsVersion = before.Settings.OsVersion
	} else {
		failed.TimeZone = "Europe/Berlin"
	}
	// A failed device write must roll back session metadata too.
	if _, err := conn.Exec("CREATE TRIGGER reject_device BEFORE UPDATE ON sessions BEGIN SELECT RAISE(FAIL,'synthetic storage failure'); END"); err != nil {
		t.Fatal(err)
	}
	h.request(t, "PUT", "/api/admin/devices/"+before.Id, failed, 500, nil)
	if _, err := conn.Exec("DROP TRIGGER reject_device"); err != nil {
		t.Fatal(err)
	}
	current := storedDeviceState(t, dir)
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	after = list.Items[0]
	if after.Settings != settings {
		t.Fatal("failed OS update published draft device settings")
	}
	var saved []byte
	if err := conn.QueryRow("SELECT vault FROM sessions WHERE id='local'").Scan(&saved); err != nil {
		t.Fatal(err)
	}
	if restoredVersion != targetOs || !bytes.Equal(raw, current) || !bytes.Equal(session, saved) {
		t.Fatal("failed OS update changed device or session")
	}
	h.close()
	h = open()
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	after = list.Items[0]
	h.request(t, "GET", "/api/state", nil, 200, &state)
	if state.Account == nil || after.Id != before.Id || after.Settings != settings || restoredVersion != targetOs || logins != 1 {
		t.Fatal("OS update lost session on restart")
	}
}

func TestDeviceManagerLifecycleExportImportAndDelete(t *testing.T) {
	dir := t.TempDir()
	h := adminHarness(t, dir, true)
	defer h.close()

	var list wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 0 {
		t.Fatalf("expected 0 initial devices, got %+v", list.Items)
	}
	var first wire.DeviceSummary
	h.request(t, "POST", "/api/admin/devices", nil, 201, &first)
	if !first.Current {
		t.Fatalf("expected first created device to be current, got %+v", first)
	}

	// Deleting pinned device while signed out succeeds and clears sv.DeviceId.
	h.request(t, "POST", "/api/admin/devices/delete", wire.DeviceIdsRequest{Ids: []string{first.Id}}, 204, nil)
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 0 {
		t.Fatalf("expected 0 devices after deleting guest current device, got %+v", list.Items)
	}
	h.request(t, "POST", "/api/admin/devices", nil, 201, &first)

	var fail struct{ Code string }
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

	// Activating an imported device before local login keeps it selected on login (not overridden by LastDeviceId).
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "synthetic@example.test", Password: "fixture", Remember: true}, 200, nil)
	// Deleting current device while signed in is rejected with 409 device_in_use.
	h.request(t, "POST", "/api/admin/devices/delete", wire.DeviceIdsRequest{Ids: []string{first.Id}}, 409, &fail)
	if fail.Code != "device_in_use" {
		t.Fatalf("expected device_in_use, got %+v", fail)
	}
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

func TestLocalSignedInDeleteGuestAndOtherAccountDevices(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0700); err != nil {
		t.Fatal(err)
	}
	app, err := newTestServer(server.Config{DataDir: dir, Admin: true, Apple: &testApple{signIn: func(_ context.Context, login, _, _ string) (account.Session, error) {
		return &timedApple{fakeApple{owner: strings.Split(login, "@")[0]}}, nil
	}}})
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{app: app, http: httptest.NewServer(app.Handler()), dist: httptest.NewServer(app.Distribution()), client: &http.Client{Timeout: 5 * time.Second}}
	defer h.close()
	var state wire.State
	h.request(t, "GET", "/api/state", nil, 200, &state)
	h.csrf = state.Csrf

	// Sign in as account alpha and create a spare device.
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "alpha@example.test", Password: "fixture", Remember: true}, 200, nil)
	var alphaSpare wire.DeviceSummary
	h.request(t, "POST", "/api/admin/devices", nil, 201, &alphaSpare)

	// Sign out, create (must NOT auto-activate since pool is non-empty), activate explicitly, then sign in as beta.
	h.request(t, "POST", "/api/logout", nil, 204, nil)
	var betaDev wire.DeviceSummary
	h.request(t, "POST", "/api/admin/devices", nil, 201, &betaDev)
	if betaDev.Current {
		t.Fatalf("device created while signed out with non-empty pool should not auto-activate: %+v", betaDev)
	}
	h.request(t, "POST", "/api/admin/devices/"+betaDev.Id+"/activate", nil, 200, &betaDev)
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "beta@example.test", Password: "fixture", Remember: true}, 200, nil)

	// Seed an extra device directly into local sessionVault while signed in as beta.
	localKey, err := vault.LoadLocalKey(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	conn := deviceDb(t, dir)
	var sealedSv []byte
	if err := conn.QueryRow("SELECT vault FROM sessions WHERE id='local'").Scan(&sealedSv); err != nil {
		t.Fatal(err)
	}
	sv, err := vault.OpenSessionVault(localKey, "local", sealedSv)
	if err != nil {
		t.Fatal(err)
	}
	guestRec, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	guestId := "01900000-0000-7000-8000-000000000099"
	sv.Devices = append(sv.Devices, vault.DeviceEntry{Id: guestId, Record: guestRec, UpdatedAt: "2026-11-03T00:00:00Z"})
	updatedSv, err := vault.SealSessionVault(localKey, "local", sv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("UPDATE sessions SET vault=? WHERE id='local'", updatedSv); err != nil {
		t.Fatal(err)
	}

	// Deleting both another local account's device and a guest device succeeds while signed in.
	h.request(t, "POST", "/api/admin/devices/delete", wire.DeviceIdsRequest{Ids: []string{alphaSpare.Id, guestId}}, 204, nil)
	var list wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	for _, item := range list.Items {
		if item.Id == alphaSpare.Id || item.Id == guestId {
			t.Fatalf("deleted device still listed: %+v", item)
		}
	}
}

func TestLocalSwitchAccountDoesNotDuplicateDevice(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0700); err != nil {
		t.Fatal(err)
	}
	app, err := newTestServer(server.Config{DataDir: dir, Admin: true, Apple: &testApple{signIn: func(_ context.Context, login, _, _ string) (account.Session, error) {
		return &timedApple{fakeApple{owner: strings.Split(login, "@")[0]}}, nil
	}}})
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{app: app, http: httptest.NewServer(app.Handler()), dist: httptest.NewServer(app.Distribution()), client: &http.Client{Timeout: 5 * time.Second}}
	defer h.close()
	var state wire.State
	h.request(t, "GET", "/api/state", nil, 200, &state)
	h.csrf = state.Csrf

	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "alpha@example.test", Password: "fixture", Remember: true}, 200, nil)
	var listAlpha wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &listAlpha)
	if len(listAlpha.Items) != 1 {
		t.Fatalf("expected 1 device for alpha, got %d", len(listAlpha.Items))
	}
	alphaDev := listAlpha.Items[0]

	h.request(t, "POST", "/api/logout", nil, 204, nil)
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "beta@example.test", Password: "fixture", Remember: true}, 200, nil)

	var listBeta wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &listBeta)
	if len(listBeta.Items) != 2 {
		t.Fatalf("expected 2 distinct devices after switching local account, got %d: %+v", len(listBeta.Items), listBeta.Items)
	}
	if listBeta.Items[0].Id == listBeta.Items[1].Id || listBeta.Items[0].DeviceId == listBeta.Items[1].DeviceId {
		t.Fatalf("switching local account cloned device id/uuid: %+v", listBeta.Items)
	}
	// Deleting alpha's device while signed in as beta succeeds instead of returning 404 from duplicate ids.
	h.request(t, "POST", "/api/admin/devices/delete", wire.DeviceIdsRequest{Ids: []string{alphaDev.Id}}, 204, nil)
}

func TestLocalListDevicesStartsEmptyAndPreLoginImportBecomesCurrent(t *testing.T) {
	dir := t.TempDir()
	h := adminHarness(t, dir, true)
	defer h.close()

	var list wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 0 {
		t.Fatalf("expected empty list on fresh local DB, got %+v", list.Items)
	}

	rec, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := account.EncodePortableDevices([]applekit.DeviceRecord{rec})
	if err != nil {
		t.Fatal(err)
	}
	var imported wire.DeviceImportResult
	h.request(t, "POST", "/api/admin/devices/import", wire.DeviceImportRequest{Data: token}, 200, &imported)
	if len(imported.Items) != 1 || !imported.Items[0].Current {
		t.Fatalf("expected pre-login imported device to become current: %+v", imported.Items)
	}
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "imp@example.test", Password: "fixture", Remember: true}, 200, nil)
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Items) != 1 || list.Items[0].Id != imported.Items[0].Id || !list.Items[0].Current {
		t.Fatalf("expected login to reuse imported device without creating another: %+v", list.Items)
	}
}

func TestLocalThreeNewAccountsLastDevicePinAndDeleteCleanup(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	app, err := newTestServer(server.Config{DataDir: dir, Admin: true, Apple: &testApple{signIn: func(_ context.Context, login, _, _ string) (account.Session, error) {
		return &timedApple{fakeApple{owner: strings.Split(login, "@")[0]}}, nil
	}}})
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{app: app, http: httptest.NewServer(app.Handler()), dist: httptest.NewServer(app.Distribution()), client: &http.Client{Timeout: 5 * time.Second}}
	defer h.close()
	var state wire.State
	h.request(t, "GET", "/api/state", nil, 200, &state)
	h.csrf = state.Csrf

	currentOf := func() wire.DeviceSummary {
		t.Helper()
		var list wire.DeviceList
		h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
		for _, item := range list.Items {
			if item.Current {
				return item
			}
		}
		t.Fatalf("no current device in %+v", list.Items)
		return wire.DeviceSummary{}
	}
	assertNoCurrent := func() {
		t.Helper()
		var list wire.DeviceList
		h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
		for _, item := range list.Items {
			if item.Current {
				t.Fatalf("expected no current device after logout, got %+v", item)
			}
		}
	}

	// 3 new Apple IDs -> 3 distinct virtual devices; no current badge after logout.
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "a@example.test", Password: "pw", Remember: true}, 200, nil)
	devA := currentOf()
	// Add and edit a spare device: must NOT override A's LastDeviceId.
	var spare wire.DeviceSummary
	time.Sleep(15 * time.Millisecond)
	h.request(t, "POST", "/api/admin/devices", nil, 201, &spare)
	spareSettings := spare.Settings
	spareSettings.Locale = "en-GB"
	h.request(t, "PUT", "/api/admin/devices/"+spare.Id, spareSettings, 200, nil)
	h.request(t, "POST", "/api/logout", nil, 204, nil)
	assertNoCurrent()

	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "b@example.test", Password: "pw", Remember: true}, 200, nil)
	devB := currentOf()
	h.request(t, "POST", "/api/logout", nil, 204, nil)
	assertNoCurrent()

	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "c@example.test", Password: "pw", Remember: true}, 200, nil)
	devC := currentOf()
	if devA.Id == devB.Id || devB.Id == devC.Id || devA.Id == devC.Id {
		t.Fatalf("expected 3 distinct devices, got A=%s B=%s C=%s", devA.Id, devB.Id, devC.Id)
	}
	h.request(t, "POST", "/api/logout", nil, 204, nil)
	assertNoCurrent()

	// Creating or importing a device while signed out with a non-empty pool must NOT auto-pin it
	// (otherwise re-login into an existing account would hijack its LastDeviceId).
	var signedOutCreated wire.DeviceSummary
	h.request(t, "POST", "/api/admin/devices", nil, 201, &signedOutCreated)
	if signedOutCreated.Current {
		t.Fatalf("creating device while signed out with non-empty pool auto-pinned it: %+v", signedOutCreated)
	}
	freshRec, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	freshToken, _, err := account.EncodePortableDevices([]applekit.DeviceRecord{freshRec})
	if err != nil {
		t.Fatal(err)
	}
	var signedOutImported wire.DeviceImportResult
	h.request(t, "POST", "/api/admin/devices/import", wire.DeviceImportRequest{Data: freshToken}, 200, &signedOutImported)
	if len(signedOutImported.Items) != 1 || signedOutImported.Items[0].Current {
		t.Fatalf("importing device while signed out with non-empty pool auto-pinned it: %+v", signedOutImported.Items)
	}
	assertNoCurrent()

	// Re-login into A reuses devA (LastDeviceId), NOT the newer spare or signed-out created/imported devices.
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "a@example.test", Password: "pw", Remember: true}, 200, nil)
	if got := currentOf(); got.Id != devA.Id {
		t.Fatalf("re-login A picked %s, want LastDeviceId %s (spare=%s)", got.Id, devA.Id, spare.Id)
	}

	// Activate devB while signed in as A -> signs out, pins devB as Current even while signed out;
	// next login into new D reuses devB without duplicating it; re-login into B also keeps devB.
	h.request(t, "POST", "/api/admin/devices/"+devB.Id+"/activate", nil, 200, nil)
	if got := currentOf(); got.Id != devB.Id {
		t.Fatalf("pinned devB not marked current after activate: %+v", got)
	}
	var beforePin wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &beforePin)
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "d@example.test", Password: "pw", Remember: true}, 200, nil)
	if got := currentOf(); got.Id != devB.Id {
		t.Fatalf("login D ignored pinned devB: got %s want %s", got.Id, devB.Id)
	}
	var afterPin wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &afterPin)
	if len(afterPin.Items) != len(beforePin.Items) {
		t.Fatalf("pinning devB duplicated devices: before=%d after=%d", len(beforePin.Items), len(afterPin.Items))
	}

	// Export -> import while signed in updates in-place with zero duplicates.
	var exp wire.DeviceExport
	h.request(t, "POST", "/api/admin/devices/export", wire.DeviceIdsRequest{Ids: []string{devA.Id}}, 200, &exp)
	var impRes wire.DeviceImportResult
	h.request(t, "POST", "/api/admin/devices/import", wire.DeviceImportRequest{Data: exp.Token}, 200, &impRes)
	var afterImp wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &afterImp)
	if len(afterImp.Items) != len(afterPin.Items) || impRes.Items[0].Id != devA.Id {
		t.Fatalf("re-import duplicated device: before=%d after=%d imp=%+v", len(afterPin.Items), len(afterImp.Items), impRes.Items)
	}

	// Logout, pin devB, then delete devB while signed out -> clears sv.DeviceId and clears LastDeviceId for B and D.
	h.request(t, "POST", "/api/logout", nil, 204, nil)
	h.request(t, "POST", "/api/admin/devices/"+devB.Id+"/activate", nil, 200, nil)
	h.request(t, "POST", "/api/admin/devices/delete", wire.DeviceIdsRequest{Ids: []string{devB.Id}}, 204, nil)
	assertNoCurrent()

	localKey, err := vault.LoadLocalKey(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	conn := deviceDb(t, dir)
	rows, err := conn.Query("SELECT anch,vault FROM accounts WHERE length(vault)>0")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var anch string
		var sealed []byte
		if err := rows.Scan(&anch, &sealed); err != nil {
			t.Fatal(err)
		}
		av, err := vault.OpenAccountVault(localKey, anch, sealed)
		if err != nil {
			t.Fatal(err)
		}
		if av.LastDeviceId == devB.Id {
			t.Fatalf("account %s still references deleted devB in LastDeviceId", anch)
		}
	}

	// Next login into B creates a fresh device since devB was deleted.
	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "b@example.test", Password: "pw", Remember: true}, 200, nil)
	if got := currentOf(); got.Id == devB.Id || got.Id == devA.Id || got.Id == devC.Id {
		t.Fatalf("expected fresh device for B after deleting devB, got %s", got.Id)
	}
}

func TestTrustedUnsafeDeviceImportUpdateAndExport(t *testing.T) {
	dir := t.TempDir()
	h := adminHarness(t, dir, true)
	defer h.close()

	idms := make([]byte, 0, 4+560)
	idms = append(idms, "IDM1"...)
	idms = binary.BigEndian.AppendUint32(idms, 1)
	idms = binary.BigEndian.AppendUint32(idms, 0x30392033)
	idms = binary.BigEndian.AppendUint32(idms, 548)
	appendField := func(tag uint32, body []byte) {
		idms = binary.BigEndian.AppendUint32(idms, tag)
		idms = binary.BigEndian.AppendUint32(idms, uint32(len(body)))
		idms = append(idms, body...)
	}
	var accountId [8]byte
	binary.BigEndian.PutUint64(accountId[:], ^uint64(1))
	appendField(0x34203837, accountId[:])
	appendField(0x20356520, make([]byte, 60))
	appendField(0x63332035, make([]byte, 400))
	appendField(0x320a3030, make([]byte, 32))
	appendField(0x8f72b01c, make([]byte, 8))

	rec, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	rec.Settings.Model, rec.Settings.OsVersion = "Mac17,8", "27.2"
	rec.IdmsGeneration = 2
	rec.Idms = idms
	rec.Routing = 67_437_824

	// Excluded model backup must be rejected even with trusted state.
	rawExcluded, _ := json.Marshal(map[string]any{
		"v":              1,
		"uuid":           "11111111-2222-4333-8444-555555555555",
		"localUser":      rec.LocalUser,
		"settings":       applekit.DeviceSettings{Model: "Mac18,1", OsVersion: "27.3.1", Language: rec.Settings.Language, Locale: rec.Settings.Locale, TimeZone: rec.Settings.TimeZone, ComplianceId: rec.Settings.ComplianceId},
		"idmsGeneration": 2,
		"idms":           idms,
		"routing":        "67437824",
		"storefront":     "143469",
	})
	h.request(t, "POST", "/api/admin/devices/import", wire.DeviceImportRequest{Data: string(rawExcluded)}, 400, nil)

	// Supported model backup with older/newer OS version imports cleanly and normalizes OS to 26.5.
	rawLegacy, _ := json.Marshal(map[string]any{
		"v":              1,
		"uuid":           "22222222-3333-4444-8555-666666666666",
		"localUser":      rec.LocalUser,
		"settings":       applekit.DeviceSettings{Model: "Mac17,8", OsVersion: "27.2", Language: rec.Settings.Language, Locale: rec.Settings.Locale, TimeZone: rec.Settings.TimeZone, ComplianceId: rec.Settings.ComplianceId},
		"idmsGeneration": 2,
		"idms":           idms,
		"routing":        "67437824",
		"storefront":     "143469",
	})
	var imported wire.DeviceImportResult
	h.request(t, "POST", "/api/admin/devices/import", wire.DeviceImportRequest{Data: string(rawLegacy)}, 200, &imported)
	if len(imported.Items) != 1 || imported.Items[0].Settings.Model != "Mac17,8" || imported.Items[0].Settings.OsVersion != "26.5" {
		t.Fatalf("unexpected imported legacy device: %+v", imported.Items)
	}
	legacyDev := imported.Items[0]
	if !legacyDev.ModelLocked {
		t.Fatalf("provisioned imported device should have modelLocked=true: %+v", legacyDev)
	}

	var list wire.DeviceList
	h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
	if len(list.Models) != 27 || len(list.OsVersions) != 1 {
		t.Fatalf("unexpected catalog sizes: %d models, %d versions", len(list.Models), len(list.OsVersions))
	}
	if legacyDev.ModelName != "MacBook Pro (16″, M5 Pro, 2026)" {
		t.Fatalf("model name mismatch: %q", legacyDev.ModelName)
	}

	// Updating locale/timezone preserves identity and platform.
	meta := legacyDev.Settings
	meta.Locale, meta.TimeZone = "ru-RU", "Europe/Moscow"
	var updated wire.DeviceSummary
	h.request(t, "PUT", "/api/admin/devices/"+legacyDev.Id, meta, 200, &updated)
	if updated.DeviceId != legacyDev.DeviceId || updated.Settings != meta {
		t.Fatalf("metadata update failed: %+v", updated)
	}

	// Changing OS or model to an excluded value is rejected.
	badOs := meta
	badOs.OsVersion = "27.3.1"
	h.request(t, "PUT", "/api/admin/devices/"+legacyDev.Id, badOs, 400, nil)
	badModel := meta
	badModel.Model = "Mac17,7"
	h.request(t, "PUT", "/api/admin/devices/"+legacyDev.Id, badModel, 400, nil)

	// Re-exporting the normalized device succeeds.
	var exported wire.DeviceExport
	h.request(t, "POST", "/api/admin/devices/export", wire.DeviceIdsRequest{Ids: []string{legacyDev.Id}}, 200, &exported)
	if exported.Token == "" {
		t.Fatal("failed to re-export normalized device")
	}
}
