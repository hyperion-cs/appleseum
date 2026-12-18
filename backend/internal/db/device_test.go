package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/hyperion-cs/appleseum/applekit"
)

func TestDeviceStoreKeepsConcurrentRegistrationAndRejectsReplacedIdentity(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	created := s.Device("", "")
	auth, err := applekit.NewAuthenticator(applekit.AuthenticatorOptions{Store: created})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = auth.Device(); err != nil {
		t.Fatal(err)
	}
	one, two := s.Device(created.Id(), ""), s.Device(created.Id(), "")
	a, err := one.Load()
	if err != nil {
		t.Fatal(err)
	}
	b, err := two.Load()
	if err != nil {
		t.Fatal(err)
	}
	b.Idms, b.IdmsGeneration, b.Routing = []byte("synthetic-new-registration"), 9, 123
	b.Amd = []byte("synthetic-new-amd")
	if err = two.Save(b); err != nil {
		t.Fatal(err)
	}
	previousOs := a.Settings.OsVersion
	for _, version := range applekit.MacOsVersions() {
		candidate := a.Settings
		candidate.OsVersion = version.Version
		if candidate.OsVersion != previousOs && applekit.ValidDeviceSettings(candidate) {
			a.Settings = candidate
			break
		}
	}
	if a.Settings.OsVersion == previousOs {
		t.Fatal("test device has no alternate compatible macOS version")
	}
	if err = one.Save(a); err != nil {
		t.Fatal(err)
	}
	stored, err := ReadDevice(ctx, s.conn, one.Id())
	if err != nil || string(stored.Idms) != string(b.Idms) || stored.Routing != b.Routing || string(stored.Amd) != string(b.Amd) || stored.Settings.OsVersion != a.Settings.OsVersion {
		t.Fatal("stale settings clobbered a newer registration", err)
	}
	a.Uuid[15] ^= 1
	a.Idms, a.Amd = nil, nil
	a.IdmsGeneration, a.Routing = 0, 0
	if err = one.Save(a); err != nil {
		t.Fatal(err)
	}
	stored, err = ReadDevice(ctx, s.conn, one.Id())
	if err != nil || stored.Uuid != a.Uuid || len(stored.Idms) != 0 || len(stored.Amd) != 0 {
		t.Fatal("identity reset kept another identity's registration", err)
	}
	if err = two.Save(b); err == nil {
		t.Fatal("stale authentication overwrote a replaced device identity")
	}
}

func TestMigrationV6ToV7ScopesDevicesPerSession(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	rawDb, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db")+connectionPragmas)
	if err != nil {
		t.Fatal(err)
	}
	defer rawDb.Close()
	for _, name := range []string{"migrations/001.sql", "migrations/002.sql", "migrations/003.sql", "migrations/004.sql", "migrations/005.sql", "migrations/006.sql"} {
		script, readErr := migrations.ReadFile(name)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if _, execErr := rawDb.Exec(string(script)); execErr != nil {
			t.Fatal(name, execErr)
		}
	}
	rec, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDb.Exec(`INSERT INTO accounts(id) VALUES('acc1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := rawDb.Exec(`INSERT INTO devices(id,account_id,uuid,local_user_id,model,os_version,language,locale,compliance_id,time_zone,idms_generation,routing,storefront) VALUES('d1','acc1',?,?,'MacBookPro18,1','26.5','en-us','en_US','US','UTC',0,'0','')`, rec.Uuid[:], rec.LocalUser); err != nil {
		t.Fatal(err)
	}
	if _, err := rawDb.Exec(`INSERT INTO sessions(id,scope,device_id,csrf,expires_at,authenticated_at,last_success_at) VALUES('pub0','public','d1','csrf0',9999999999,'2026-12-01T09:00:00Z','2026-12-01T09:30:00Z'),('pub1','public','d1','csrf1',9999999999,'2026-12-01T10:00:00Z','2026-12-02T10:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	script7, err := migrations.ReadFile("migrations/007.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := rawDb.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(string(script7)); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	var version int
	if err := rawDb.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 7 {
		t.Fatalf("user_version = %d (%v), want 7", version, err)
	}
	s := New(rawDb, dir)
	ctx := context.Background()
	rows, currentId, err := s.ListDevices(ctx, "pub1")
	if err != nil || len(rows) != 1 || currentId != "d1" || rows[0].SessionId != "pub1" || rows[0].UpdatedAt != "2026-12-02T10:00:00Z" || rows[0].AccountId != "acc1" {
		t.Fatalf("migrated ListDevices = (%+v, %q, %v)", rows, currentId, err)
	}

	// The older session that shared d1 in v6 must be detached rather than left with a foreign device_id FK.
	if pub0Rows, pub0Cur, err := s.ListDevices(ctx, "pub0"); err != nil || len(pub0Rows) != 0 || pub0Cur != "" {
		t.Fatalf("stale shared session pub0 = (%+v, %q, %v)", pub0Rows, pub0Cur, err)
	}
	d2, activated, err := s.CreateDevice(ctx, "pub1", applekit.DeviceRecord{Uuid: [16]byte{9, 9, 9}, LocalUser: "u2", Settings: rec.Settings}, true)
	if err != nil || !activated {
		t.Fatalf("CreateDevice pub1 failed: %v", err)
	}
	if err := s.DeleteDevices(ctx, "pub1", []string{"d1"}); err != nil {
		t.Fatalf("DeleteDevices d1 after shared v6 migration failed: %v", err)
	}
	_ = d2

	// Same UUID is allowed in another session, but rejected within the same session.
	if _, err := rawDb.Exec(`INSERT INTO sessions(id,scope,csrf,expires_at) VALUES('pub2','public','csrf2',9999999999)`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateDevice(ctx, "pub2", rec, true); err != nil {
		t.Fatalf("same UUID in another session failed: %v", err)
	}
	if _, err := rawDb.Exec(`INSERT INTO devices(id,session_id,uuid,local_user_id,model,os_version,language,locale,compliance_id,time_zone) VALUES('dup','pub2',?,'u','MacBookPro18,1','26.5','en-us','en_US','US','UTC')`, rec.Uuid[:]); err == nil {
		t.Fatal("duplicate UUID in the same session succeeded")
	}
}
