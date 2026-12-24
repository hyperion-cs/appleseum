package integration_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	server "appleseum/backend/internal/app"
	"appleseum/backend/internal/db"
	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

func deviceDb(t *testing.T, dir string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func storedDeviceRecord(t *testing.T, dir string) applekit.DeviceRecord {
	t.Helper()
	key, err := vault.LoadLocalKey(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(key)
	sv, ok := localSessionVault(t, dir)
	if !ok {
		t.Fatal("local session vault missing")
	}
	defer sv.Clear()
	for _, entry := range sv.GuestDevices {
		if entry.Id == sv.DeviceId {
			return entry.Clone().Record
		}
	}
	if sv.Auth != nil {
		var sealedAv []byte
		if err := deviceDb(t, dir).QueryRow("SELECT vault FROM accounts WHERE anch=?", sv.Auth.AccountAnch).Scan(&sealedAv); err != nil {
			t.Fatal(err)
		}
		av, err := vault.OpenAccountVault(key, sv.Auth.AccountAnch, sealedAv)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range av.Devices {
			if entry.Id == sv.DeviceId {
				return entry.Clone().Record
			}
		}
	}
	t.Fatalf("active device %q not found in local vaults", sv.DeviceId)
	return applekit.DeviceRecord{}
}

func storedDeviceState(t *testing.T, dir string) []byte {
	t.Helper()
	raw, err := json.Marshal(storedDeviceRecord(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type seededDevice struct{ record *applekit.DeviceRecord }

func (d *seededDevice) Load() (applekit.DeviceRecord, error) {
	if d.record == nil {
		return applekit.DeviceRecord{}, os.ErrNotExist
	}
	return *d.record, nil
}

func (d *seededDevice) Save(record applekit.DeviceRecord) error { d.record = &record; return nil }

// seedDevice makes a device with exactly these Apple settings the local session's device.
func seedDevice(t *testing.T, dir string, settings applekit.DeviceSettings) applekit.DeviceProfile {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	app, err := newTestServer(server.Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	app.Close()
	seed := &seededDevice{}
	auth, err := applekit.NewAuthenticator(applekit.AuthenticatorOptions{Store: seed})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := auth.SetDeviceSettings(settings)
	if err != nil {
		t.Fatal(err)
	}
	key, err := vault.LoadLocalKey(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(key)
	deviceId := db.NewId()
	sv := vault.SessionVault{
		DeviceId: deviceId,
		GuestDevices: []vault.DeviceEntry{{
			Id:        deviceId,
			Record:    *seed.record,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		}},
	}
	sealedSv, err := vault.SealSessionVault(key, "local", sv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deviceDb(t, dir).Exec("UPDATE sessions SET vault=? WHERE id='local'", sealedSv); err != nil {
		t.Fatal(err)
	}
	return profile
}

type deviceSnapshot []byte

func (s deviceSnapshot) Load() (applekit.DeviceRecord, error) {
	var d applekit.DeviceRecord
	err := json.Unmarshal(s, &d)
	return d, err
}

func (s deviceSnapshot) Save(applekit.DeviceRecord) error { return errors.New("fixture is read-only") }

func storedDeviceProfile(t *testing.T, dir string) applekit.DeviceProfile {
	t.Helper()
	a, err := applekit.NewAuthenticator(applekit.AuthenticatorOptions{Store: deviceSnapshot(storedDeviceState(t, dir))})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := a.Device()
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

func assertNoStoredDevice(t *testing.T, dir string) {
	t.Helper()
	sv, ok := localSessionVault(t, dir)
	if ok && (len(sv.GuestDevices) > 0 || sv.DeviceId != "") {
		t.Fatalf("unexpected guest device state: %+v", sv)
	}
	var count int
	if err := deviceDb(t, dir).QueryRow("SELECT COUNT(*) FROM accounts").Scan(&count); err != nil || count != 0 {
		t.Fatalf("unexpected account state: count=%d err=%v", count, err)
	}
}

func TestSqliteDeviceIdentityIsUniqueAndModelLocking(t *testing.T) {
	var previous wire.DeviceSummary
	for range 2 {
		dir := t.TempDir()
		h := adminHarness(t, dir, true)
		var list wire.DeviceList
		h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
		if len(list.Items) != 1 {
			t.Fatalf("expected 1 initial device, got %d", len(list.Items))
		}
		first := list.Items[0]
		if first.DeviceId == previous.DeviceId || first.Guid == previous.Guid {
			t.Fatal("independent databases shared a device")
		}
		if first.ModelLocked {
			t.Fatalf("fresh unprovisioned device should have modelLocked=false: %+v", first)
		}
		before := storedDeviceState(t, dir)
		h.close()
		h = adminHarness(t, dir, true)
		h.request(t, "GET", "/api/admin/devices", nil, 200, &list)
		if len(list.Items) != 1 || !bytes.Equal(before, storedDeviceState(t, dir)) || list.Items[0].Settings != first.Settings || list.Items[0].Id != first.Id {
			t.Fatal("initial profile changed after restart")
		}
		// Changing model on an unprovisioned device succeeds without rotating identity.
		alt := first.Settings
		foundAlt := false
		for _, m := range list.Models {
			if m.Id == first.Settings.Model {
				continue
			}
			for _, v := range list.OsVersions {
				candidate := alt
				candidate.Model = m.Id
				candidate.OsVersion = v.Version
				if parsed, err := account.AppleSettings(candidate); err == nil && applekit.ValidDeviceSettings(parsed) {
					alt = candidate
					foundAlt = true
					break
				}
			}
			if foundAlt {
				break
			}
		}
		if !foundAlt {
			t.Fatal("no alternate compatible device model found")
		}
		var remodeled wire.DeviceSummary
		h.request(t, "PUT", "/api/admin/devices/"+first.Id, alt, 200, &remodeled)
		if remodeled.DeviceId != first.DeviceId || remodeled.Guid != first.Guid || remodeled.Settings != alt || remodeled.ModelLocked {
			t.Fatalf("unexpected remodeled device: %+v", remodeled)
		}
		settings := remodeled.Settings
		for _, v := range list.OsVersions {
			if v.Version == remodeled.Settings.OsVersion {
				continue
			}
			candidate := settings
			candidate.OsVersion = v.Version
			if parsed, err := account.AppleSettings(candidate); err == nil && applekit.ValidDeviceSettings(parsed) {
				settings = candidate
				break
			}
		}
		settings.Locale = "en-GB"
		settings.TimeZone = "Europe/London"
		var matching wire.DeviceSummary
		h.request(t, "PUT", "/api/admin/devices/"+first.Id, settings, 200, &matching)
		if matching.DeviceId != first.DeviceId || matching.Guid != first.Guid {
			t.Fatal("settings update replaced device identity")
		}
		var created, activated wire.DeviceSummary
		h.request(t, "POST", "/api/admin/devices", nil, 201, &created)
		h.request(t, "POST", "/api/admin/devices/"+created.Id+"/activate", nil, 200, &activated)
		if activated.DeviceId == matching.DeviceId || activated.Guid == matching.Guid || !activated.Current {
			t.Fatal("new device kept old identity or failed to activate")
		}
		previous = activated
		h.close()
	}
}
