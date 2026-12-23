package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/hyperion-cs/appleseum/applekit"
)

func TestDeviceStoreKeepsConcurrentRegistrationAndRejectsReplacedIdentity(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	created := s.Device("", "")
	auth, err := applekit.NewAuthenticator(applekit.AuthenticatorOptions{Store: created, Model: "MacBookPro18,1", OsVersion: "26.5"})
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
		a.Settings.TimeZone = "Europe/Berlin"
	}
	if err = one.Save(a); err != nil {
		t.Fatal(err)
	}
	stored, err := ReadDevice(ctx, s.conn, one.Id())
	if err != nil || string(stored.Idms) != string(b.Idms) || stored.Routing != b.Routing || string(stored.Amd) != string(b.Amd) || stored.Settings != a.Settings {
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

func TestMigrationV11ToV12ReplacesUnsupportedDevices(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	rawDb, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db")+connectionPragmas)
	if err != nil {
		t.Fatal(err)
	}
	for v := 1; v <= 11; v++ {
		name := fmt.Sprintf("migrations/%03d.sql", v)
		script, readErr := migrations.ReadFile(name)
		if readErr != nil {
			rawDb.Close()
			t.Fatal(readErr)
		}
		if _, execErr := rawDb.Exec(string(script)); execErr != nil {
			rawDb.Close()
			t.Fatal(name, execErr)
		}
	}
	uuid178 := []byte{0x17, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuid1410 := []byte{0x14, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuid18 := []byte{0x18, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuid177 := []byte{0x77, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuid157 := []byte{0x57, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuid266 := []byte{0x66, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuidBad := []byte{0x99, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuid15 := []byte{0x15, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	if _, err := rawDb.Exec(`INSERT INTO accounts(id) VALUES('acc1'),('acc2'),('acc3'),('acc4');
		INSERT INTO devices(id,session_id,account_id,uuid,local_user_id,model,os_version,language,locale,compliance_id,time_zone,idms_generation,idms,routing,amd,storefront,updated_at) VALUES
			('d178','local','acc1',?,'lu178','Mac17,8','27.2','ru-ru','ru_RU','RU','Europe/Moscow',2,X'0102','84215040',X'0304','143469','2026-12-22T00:00:00Z'),
			('d1410','local',NULL,?,'lu1410','Mac14,10','15.7','en-us','en_US','US','UTC',2,X'0203','67437824',X'0B0C','143469','2026-12-22T00:00:00Z'),
			('d18','local','acc4',?,'lu18','Mac18,1','27.3.1','en-us','en_US','US','UTC',2,X'0506','67437824',X'0A0B','143441','2026-12-22T00:00:00Z'),
			('d177','local',NULL,?,'lu177','Mac17,7','26.5','en-us','en_US','US','UTC',2,X'0909','67437824',NULL,'','2026-12-23T00:00:00Z'),
			('d157','local',NULL,?,'lu157','MacBookAir9,1','15.7','en-us','en_US','US','UTC',2,X'0B0C','67437824',NULL,'','2026-12-23T00:00:00Z'),
			('d266','local',NULL,?,'lu266','Mac15,13','26.6.2','en-us','en_US','US','UTC',2,X'0D0E','67437824',NULL,'','2026-12-23T00:00:00Z'),
			('dbad','pub_bad','acc3',?,'lubad','Mac99,1','99.9','ru-ru','ru_RU','RU','Europe/Moscow',2,X'0F10','67437824',NULL,'143469','2026-12-23T00:00:00Z'),
			('d15','pub1','acc2',?,'lu15','Mac15,13','26.5','en-us','en_US','US','UTC',2,X'0708','67437824',X'090A','143441','2026-12-22T00:00:00Z');
		INSERT INTO sessions(id,scope,device_id,csrf,secrets,password_saved,expires_at) VALUES
			('local','local','d178','csrf1',X'AABB',1,9999999999),
			('pub_max','public','d18','csrf_max',X'1122',1,9999999999),
			('pub_bad','public','dbad','csrf_bad',X'DDEE',1,9999999999),
			('pub1','public','d15','csrf2',X'CCDD',0,9999999999);`, uuid178, uuid1410, uuid18, uuid177, uuid157, uuid266, uuidBad, uuid15); err != nil {
		rawDb.Close()
		t.Fatal(err)
	}
	rawDb.Close()

	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open after v11 seed failed: %v", err)
	}
	defer s.Close()

	var version int
	if err := s.conn.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("user_version = %d (%v), want %d", version, err, schemaVersion)
	}
	ctx := context.Background()
	localRows, currentId, err := s.ListDevices(ctx, "local")
	if err != nil || len(localRows) != 6 || currentId != "d178" {
		t.Fatalf("ListDevices(local) = (%+v, %q, %v)", localRows, currentId, err)
	}
	byId := map[string]DeviceRow{}
	for _, r := range localRows {
		byId[r.Id] = r
	}
	// Signed-in device with supported model + old OS upgrades os_version to 26.5 in place, preserving identity and session.
	d178 := byId["d178"]
	if d178.Record.Settings.Model != "Mac17,8" || d178.Record.Settings.OsVersion != "26.5" || string(d178.Record.Uuid[:]) != string(uuid178) || d178.AccountId != "acc1" || string(d178.Record.Idms) != "\x01\x02" || string(d178.Record.Amd) != "\x03\x04" {
		t.Fatalf("signed-in supported d178 was not upgraded cleanly: %+v", d178)
	}
	var localSecrets []byte
	var localPwdSaved int
	if err := s.conn.QueryRow("SELECT secrets,password_saved FROM sessions WHERE id='local'").Scan(&localSecrets, &localPwdSaved); err != nil || string(localSecrets) != "\xAA\xBB" || localPwdSaved != 1 {
		t.Fatalf("local session for upgraded supported device altered: secrets=%x pwdSaved=%d err=%v", localSecrets, localPwdSaved, err)
	}

	// Unauthenticated trusted backup (amd/storefront present) with supported model + old OS preserves Apple state on 26.5.
	d1410 := byId["d1410"]
	if d1410.Record.Settings.Model != "Mac14,10" || d1410.Record.Settings.OsVersion != "26.5" || string(d1410.Record.Uuid[:]) != string(uuid1410) || string(d1410.Record.Idms) != "\x02\x03" || string(d1410.Record.Amd) != "\x0b\x0c" || d1410.Record.Storefront != "143469" {
		t.Fatalf("trusted backup d1410 was not preserved cleanly: %+v", d1410)
	}

	// Signed-in device with excluded model (Mac18,1) must be replaced with fresh UUID and signed out.
	d18 := byId["d18"]
	if d18.Record.Settings.Model == "Mac18,1" || d18.Record.Settings.OsVersion != "26.5" || !applekit.ValidDeviceSettings(d18.Record.Settings) || string(d18.Record.Uuid[:]) == string(uuid18) || d18.Record.LocalUser == "lu18" || d18.AccountId != "" || len(d18.Record.Idms) != 0 || d18.Record.IdmsGeneration != 0 {
		t.Fatalf("d18 not replaced cleanly: %+v", d18)
	}
	var maxSecrets []byte
	var maxPwdSaved int
	if err := s.conn.QueryRow("SELECT secrets,password_saved FROM sessions WHERE id='pub_max'").Scan(&maxSecrets, &maxPwdSaved); err != nil || maxSecrets != nil || maxPwdSaved != 0 {
		t.Fatalf("pub_max session not signed out: secrets=%x pwdSaved=%d err=%v", maxSecrets, maxPwdSaved, err)
	}

	// Unauthenticated excluded models (Max Mac17,7 and Intel MacBookAir9,1) must be replaced with fresh UUID.
	d177 := byId["d177"]
	if d177.Record.Settings.Model == "Mac17,7" || d177.Record.Settings.OsVersion != "26.5" || !applekit.ValidDeviceSettings(d177.Record.Settings) || string(d177.Record.Uuid[:]) == string(uuid177) || len(d177.Record.Idms) != 0 {
		t.Fatalf("d177 not replaced cleanly: %+v", d177)
	}

	d157 := byId["d157"]
	if d157.Record.Settings.Model == "MacBookAir9,1" || d157.Record.Settings.OsVersion != "26.5" || !applekit.ValidDeviceSettings(d157.Record.Settings) || string(d157.Record.Uuid[:]) == string(uuid157) || len(d157.Record.Idms) != 0 {
		t.Fatalf("d157 not replaced cleanly: %+v", d157)
	}

	// Unauthenticated supported model with old OS upgrades os_version to 26.5, keeps model/UUID, and clears stale idms.
	d266 := byId["d266"]
	if d266.Record.Settings.Model != "Mac15,13" || d266.Record.Settings.OsVersion != "26.5" || !applekit.ValidDeviceSettings(d266.Record.Settings) || string(d266.Record.Uuid[:]) != string(uuid266) || len(d266.Record.Idms) != 0 || d266.Record.IdmsGeneration != 0 {
		t.Fatalf("d266 not upgraded cleanly: %+v", d266)
	}

	// Completely unknown model/OS must be replaced even when signed in, preserving locale/timezone and signing out.
	badRows, badCurrent, err := s.ListDevices(ctx, "pub_bad")
	if err != nil || len(badRows) != 1 || badCurrent != "dbad" {
		t.Fatalf("ListDevices(pub_bad) = (%+v, %q, %v)", badRows, badCurrent, err)
	}
	dbad := badRows[0]
	if dbad.Record.Settings.Model == "Mac99,1" || !applekit.ValidDeviceSettings(dbad.Record.Settings) {
		t.Fatalf("dbad model not replaced validly: %+v", dbad.Record.Settings)
	}
	if string(dbad.Record.Uuid[:]) == string(uuidBad) || dbad.Record.LocalUser == "lubad" || dbad.AccountId != "" || len(dbad.Record.Idms) != 0 || dbad.Record.Routing != 0 || dbad.Record.IdmsGeneration != 0 || dbad.Record.Storefront != "" {
		t.Fatalf("dbad identity or Apple state not reset: %+v", dbad)
	}
	if dbad.Record.Settings.Language != "ru-ru" || dbad.Record.Settings.Locale != "ru_RU" || dbad.Record.Settings.ComplianceId != "RU" || dbad.Record.Settings.TimeZone != "Europe/Moscow" {
		t.Fatalf("dbad locale/timezone not preserved: %+v", dbad.Record.Settings)
	}
	var badSecrets []byte
	var badPwdSaved int
	if err := s.conn.QueryRow("SELECT secrets,password_saved FROM sessions WHERE id='pub_bad'").Scan(&badSecrets, &badPwdSaved); err != nil || badSecrets != nil || badPwdSaved != 0 {
		t.Fatalf("pub_bad session not signed out: secrets=%x pwdSaved=%d err=%v", badSecrets, badPwdSaved, err)
	}

	pubRows, pubCurrent, err := s.ListDevices(ctx, "pub1")
	if err != nil || len(pubRows) != 1 || pubCurrent != "d15" {
		t.Fatalf("ListDevices(pub1) = (%+v, %q, %v)", pubRows, pubCurrent, err)
	}
	d15 := pubRows[0]
	if d15.Record.Settings.Model != "Mac15,13" || string(d15.Record.Uuid[:]) != string(uuid15) || d15.AccountId != "acc2" || string(d15.Record.Idms) != "\x07\x08" || string(d15.Record.Amd) != "\x09\x0a" {
		t.Fatalf("supported d15 was modified: %+v", d15)
	}
	var pubSecrets []byte
	if err := s.conn.QueryRow("SELECT secrets FROM sessions WHERE id='pub1'").Scan(&pubSecrets); err != nil || string(pubSecrets) != "\xCC\xDD" {
		t.Fatalf("pub1 session altered: secrets=%x err=%v", pubSecrets, err)
	}
}
