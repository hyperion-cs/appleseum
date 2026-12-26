package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/gob"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

func sealLegacyForTest(t *testing.T, key []byte, aad string, value any) []byte {
	t.Helper()
	box, err := vault.Cipher(key)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(value); err != nil {
		t.Fatal(err)
	}
	return box.Seal(nil, nil, buf.Bytes(), []byte(aad))
}

func seedV12Database(t *testing.T, dir string, public bool) (localKey []byte, devUuid [16]byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	if !public {
		var err error
		localKey, err = vault.LoadLocalKey(dir, false)
		if err != nil {
			t.Fatal(err)
		}
	}
	conn, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db")+connectionPragmas)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	ctx := context.Background()
	for v := 1; v <= 12; v++ {
		script, err := migrations.ReadFile(filepath.Join("migrations", fileNameForMigration(v)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, string(script)); err != nil {
			t.Fatalf("migration %d: %v", v, err)
		}
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA user_version=12"); err != nil {
		t.Fatal(err)
	}

	copy(devUuid[:], []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x47, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x01})
	nowText := "2026-10-01T12:00:00Z"

	if _, err := conn.ExecContext(ctx, "INSERT INTO accounts(id,name) VALUES('123456789','Alice Example'),('','')"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO account_logins(login,account_id) VALUES('alice@example.com','123456789'),('79991112233','123456789')"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO catalog(id,account_id,app_id,name,delisted,purchased_at) VALUES('cat-1','123456789',100,'Test App',0,?)", nowText); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO packages(id,account_id,app_id,name,created_at,size,source) VALUES('pkg-1','123456789',100,'Test App',?,1234,'appstore'),('pkg-unowned','',200,'Imported App',?,5678,'import')", nowText, nowText); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO bundle_meta(owner_id,bundle_id,custom_name) VALUES('account:123456789','com.example.app','Custom App')"); err != nil {
		t.Fatal(err)
	}

	if public {
		expires := time.Now().Add(24 * time.Hour).Unix()
		if _, err := conn.ExecContext(ctx, "INSERT INTO sessions(id,scope,csrf,expires_at) VALUES('pub-sess-1','public','csrf-pub',?),('pub-sess-2','public','csrf-pub-2',?)", expires, expires); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, "INSERT INTO hostings(id,created_at,owner_id,owner_name,target_dsid,target_account,auto_stop,creator_session_id) VALUES('host-1',?,'account:123456789','host-owner-label','555000111','recipient@example.com',1,'pub-sess-1')", nowText); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO devices(id,session_id,account_id,updated_at,uuid,local_user_id,model,os_version,language,locale,compliance_id,time_zone,idms_generation,idms,routing,amd,storefront)
			VALUES('dev-pub-1','pub-sess-1','123456789',?,?,'appleseum','MacBookPro18,1','26.5','en','en-US','US','America/New_York',1,X'0102','42',X'0304','143441'),
			      ('dev-pub-2','pub-sess-2','123456789','2026-10-02T12:00:00Z',?,'appleseum','MacBookPro18,1','26.5','en','en-US','US','America/New_York',2,X'0506','99',X'0708','143441')`, nowText, devUuid[:], devUuid[:]); err != nil {
			t.Fatal(err)
		}
	} else {
		if _, err := conn.ExecContext(ctx, "INSERT INTO sessions(id,scope,csrf,expires_at) VALUES('local','local','csrf-local',0)"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, "INSERT INTO hostings(id,created_at,owner_id,owner_name,target_dsid,target_account,auto_stop,creator_session_id) VALUES('host-1',?,'account:123456789','alice@example.com','123456789','alice@example.com',1,'local')", nowText); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO devices(id,session_id,account_id,updated_at,uuid,local_user_id,model,os_version,language,locale,compliance_id,time_zone,idms_generation,idms,routing,amd,storefront)
			VALUES('dev-1','local','123456789',?,?,'appleseum','MacBookPro18,1','26.5','en','en-US','US','America/New_York',1,X'0102','42',X'0304','143441')`, nowText, devUuid[:]); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO devices(id,session_id,account_id,updated_at,uuid,local_user_id,model,os_version,language,locale,compliance_id,time_zone,idms_generation,idms,routing,amd,storefront)
			VALUES('dev-spare','local','123456789','2026-12-01T00:00:00Z',?,'appleseum','MacBookPro18,1','26.5','en','en-US','US','America/New_York',0,NULL,'0',NULL,'')`, bytes.Repeat([]byte{0x33}, 16)); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO devices(id,session_id,account_id,updated_at,uuid,local_user_id,model,os_version,language,locale,compliance_id,time_zone,idms_generation,idms,routing,amd,storefront)
			VALUES('dev-guest','local',NULL,?,?,'appleseum','MacBookPro18,1','26.5','en','en-US','US','America/New_York',0,NULL,'0',NULL,'')`, nowText, bytes.Repeat([]byte{0x22}, 16)); err != nil {
			t.Fatal(err)
		}
		sealedSecrets := sealLegacyForTest(t, localKey, "local", vault.LegacySecrets{
			Password:      "secret-pass",
			PasswordToken: "tok-123",
			Cookies: []applekit.SessionCookie{
				{
					Created: 1,
					URL:     "https://buy.itunes.apple.com/auth/login",
					Cookie:  http.Cookie{Name: "myacinfo", Value: "tok-cookie", Domain: ".apple.com", Path: "/"},
				},
			},
		})
		if _, err := conn.ExecContext(ctx, `UPDATE sessions SET device_id='dev-1',authenticated_at=?,last_success_at=?,storefront='143441',pod='p1',secrets=? WHERE id='local'`,
			nowText, nowText, sealedSecrets); err != nil {
			t.Fatal(err)
		}
		var modelKey [16]byte
		copy(modelKey[:], []byte("0123456789abcdef"))
		sealedDrm := sealLegacyForTest(t, localKey, "drm_key:local:123456789", vault.LegacyDrmKeySecret{
			Dsid: 123_456_789,
			User: 77,
			Keys: []vault.DrmKeyModel{{KeyId: 5, ModelKey: modelKey}},
		})
		if _, err := conn.ExecContext(ctx, `INSERT INTO drm_keys(session_id,dsid,user_id,label,source,secrets,status,updated_at) VALUES('local','123456789',77,'alice@example.com','auto',?,'ready',?)`, sealedDrm, nowText); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO drm_keys(session_id,dsid,user_id,label,source,secrets,status,updated_at) VALUES('local','987654321',0,'deleted@example.com','auto',X'','absent',?)`, nowText); err != nil {
			t.Fatal(err)
		}
	}
	return localKey, devUuid
}

func fileNameForMigration(v int) string {
	return string([]byte{'0' + byte(v/100), '0' + byte((v/10)%10), '0' + byte(v%10)}) + ".sql"
}

func TestMigrateV12ToV13Local(t *testing.T) {
	dir := t.TempDir()
	localKey, devUuid := seedV12Database(t, dir, false)

	d, err := OpenWith(dir, OpenOptions{Public: false})
	if err != nil {
		t.Fatalf("OpenWith local: %v", err)
	}
	defer d.Close()

	ctx := context.Background()
	var version int
	if err := d.conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 13 {
		t.Fatalf("user_version = %d, err = %v", version, err)
	}
	if err := d.verifyForeignKeys(ctx); err != nil {
		t.Fatalf("foreign_key_check: %v", err)
	}
	salt, params := d.Kdf()
	if len(salt) != vault.SaltSize || params.Mode != vault.LocalKdfMode {
		t.Fatalf("unexpected kdf meta: len=%d params=%+v", len(salt), params)
	}

	// Verify session vault holds auth, guest device, DRM key, and deletion tombstone.
	sealedSv, err := d.ReadSessionVault(ctx, LocalSessionId)
	if err != nil {
		t.Fatalf("ReadSessionVault: %v", err)
	}
	sv, err := vault.OpenSessionVault(localKey, LocalSessionId, sealedSv)
	if err != nil {
		t.Fatalf("OpenSessionVault: %v", err)
	}
	if sv.DeviceId != "dev-1" {
		t.Fatalf("sv.DeviceId = %q, want dev-1", sv.DeviceId)
	}
	if len(sv.GuestDevices) != 3 {
		t.Fatalf("sv.GuestDevices len = %d, want 3: %+v", len(sv.GuestDevices), sv.GuestDevices)
	}
	if find := func(id string) bool {
		for _, d := range sv.GuestDevices {
			if d.Id == id {
				return true
			}
		}
		return false
	}; !find("dev-1") || !find("dev-spare") || !find("dev-guest") {
		t.Fatalf("sv.GuestDevices missing dev-1, dev-spare or dev-guest: %+v", sv.GuestDevices)
	}
	if sv.Auth == nil || sv.Auth.Password != "secret-pass" || sv.Auth.PasswordToken != "tok-123" || sv.Auth.Dsid != "123456789" {
		t.Fatalf("unexpected sv.Auth: %+v", sv.Auth)
	}
	if len(sv.Auth.Cookies) != 1 || sv.Auth.Cookies[0].Created != 1 || sv.Auth.Cookies[0].URL != "https://buy.itunes.apple.com/auth/login" || sv.Auth.Cookies[0].Cookie.Name != "myacinfo" || sv.Auth.Cookies[0].Cookie.Value != "tok-cookie" {
		t.Fatalf("unexpected migrated cookies: %+v", sv.Auth.Cookies)
	}
	anch := sv.Auth.AccountAnch
	if anch == "" || anch == "123456789" {
		t.Fatalf("expected random accountAnch, got %q", anch)
	}
	if len(sv.DrmKeys) != 2 {
		t.Fatalf("len(sv.DrmKeys) = %d, want 2", len(sv.DrmKeys))
	}
	var gotReady, gotTombstone bool
	for _, k := range sv.DrmKeys {
		if k.Dsid == 123_456_789 && len(k.Keys) == 1 && k.Keys[0].KeyId == 5 && k.UserId == 77 {
			gotReady = true
		}
		if k.Dsid == 987_654_321 && len(k.Keys) == 0 && k.Source == wire.DrmKeySource("auto") {
			gotTombstone = true
		}
	}
	if !gotReady || !gotTombstone {
		t.Fatalf("drm keys missing ready=%t tombstone=%t: %+v", gotReady, gotTombstone, sv.DrmKeys)
	}

	// Keep test using devUuid variable.
	_ = devUuid
	// Verify account vault and login envelopes.
	sealedAv, err := d.ReadAccountVault(ctx, anch)
	if err != nil {
		t.Fatalf("ReadAccountVault: %v", err)
	}
	av, err := vault.OpenAccountVault(localKey, anch, sealedAv)
	if err != nil {
		t.Fatalf("OpenAccountVault: %v", err)
	}
	if len(av.Devices) != 0 || av.LastDeviceId != "dev-1" {
		t.Fatalf("unexpected local account vault: Devices=%+v LastDeviceId=%q", av.Devices, av.LastDeviceId)
	}
	for _, probe := range []struct {
		domain vault.LoginDomain
		value  string
	}{{vault.DomainLogin, "alice@example.com"}, {vault.DomainLogin, "79991112233"}, {vault.DomainDsid, "123456789"}} {
		hash, outerKey, err := vault.DeriveLogin(ctx, probe.domain, probe.value, salt, params)
		if err != nil {
			t.Fatal(err)
		}
		gotAnch, sealedInner, err := d.LookupLoginKey(ctx, hash)
		if err != nil || gotAnch != anch {
			t.Fatalf("LookupLoginKey(%s:%s) = (%q, %v), want %q", probe.domain, probe.value, gotAnch, err, anch)
		}
		inner, err := vault.OpenInnerKey(outerKey, gotAnch, sealedInner)
		if err != nil || !bytes.Equal(inner, localKey) {
			t.Fatalf("OpenInnerKey(%s:%s) failed: err=%v", probe.domain, probe.value, err)
		}
	}

	// Verify non-vault tables migrated to account_anch / owner_anch.
	for _, q := range []string{
		"SELECT account_anch FROM catalog LIMIT 1",
		"SELECT account_anch FROM packages WHERE id='pkg-1'",
	} {
		var got string
		if err := d.conn.QueryRowContext(ctx, q).Scan(&got); err != nil || got != anch {
			t.Fatalf("%s = (%q, %v), want %q", q, got, err, anch)
		}
	}
	for _, q := range []string{
		"SELECT owner_anch FROM hostings WHERE id='host-1'",
		"SELECT owner_anch FROM bundle_meta WHERE bundle_id='com.example.app'",
	} {
		var got string
		if err := d.conn.QueryRowContext(ctx, q).Scan(&got); err != nil || got != "account:"+anch {
			t.Fatalf("%s = (%q, %v), want account:%s", q, got, err, anch)
		}
	}

	// Verify unowned sentinel account row ('') stays empty with zero envelopes.
	var unownedVault []byte
	if err := d.conn.QueryRowContext(ctx, "SELECT vault FROM accounts WHERE anch=''").Scan(&unownedVault); err != nil || len(unownedVault) != 0 {
		t.Fatalf("unowned sentinel vault = len %d, err=%v; want empty", len(unownedVault), err)
	}
	var unownedPkgAnch string
	if err := d.conn.QueryRowContext(ctx, "SELECT account_anch FROM packages WHERE id='pkg-unowned'").Scan(&unownedPkgAnch); err != nil || unownedPkgAnch != "" {
		t.Fatalf("pkg-unowned account_anch = %q, err=%v; want ''", unownedPkgAnch, err)
	}
	var envCount int
	if err := d.conn.QueryRowContext(ctx, "SELECT count(*) FROM account_logins").Scan(&envCount); err != nil || envCount != 3 {
		t.Fatalf("account_logins count = %d, err=%v; want 3", envCount, err)
	}

	// Reopening local DB in public mode must be rejected.
	d.Close()
	if _, err := OpenWith(dir, OpenOptions{Public: true}); err == nil {
		t.Fatal("expected error opening local DB in public mode")
	}
}

func TestMigrateV12ToV13Public(t *testing.T) {
	dir := t.TempDir()
	_, devUuid := seedV12Database(t, dir, true)

	d, err := OpenWith(dir, OpenOptions{Public: true})
	if err != nil {
		t.Fatalf("OpenWith public: %v", err)
	}
	ctx := context.Background()
	var version int
	if err := d.conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 13 {
		t.Fatalf("user_version = %d, err = %v", version, err)
	}
	if err := d.verifyForeignKeys(ctx); err != nil {
		t.Fatalf("foreign_key_check: %v", err)
	}
	salt, params := d.Kdf()
	if params.Mode != vault.PublicKdfMode {
		t.Fatalf("unexpected kdf mode: %+v", params)
	}

	// Old public session must be revoked (expires_at=0, vault=NULL).
	var expires int64
	var svBlob []byte
	if err := d.conn.QueryRowContext(ctx, "SELECT expires_at,vault FROM sessions WHERE id='pub-sess-1'").Scan(&expires, &svBlob); err != nil {
		t.Fatalf("read old public session: %v", err)
	}
	if expires != 0 || len(svBlob) != 0 {
		t.Fatalf("expected revoked public session, got expires=%d len(vault)=%d", expires, len(svBlob))
	}

	// Login envelopes must open accountVault with the migrated device.
	hash, outerKey, err := vault.DeriveLogin(ctx, vault.DomainLogin, "alice@example.com", salt, params)
	if err != nil {
		t.Fatal(err)
	}
	anch, sealedInner, err := d.LookupLoginKey(ctx, hash)
	if err != nil || anch == "123456789" {
		t.Fatalf("LookupLoginKey = (%q, %v)", anch, err)
	}
	innerKey, err := vault.OpenInnerKey(outerKey, anch, sealedInner)
	if err != nil {
		t.Fatalf("OpenInnerKey: %v", err)
	}
	sealedAv, err := d.ReadAccountVault(ctx, anch)
	if err != nil {
		t.Fatal(err)
	}
	av, err := vault.OpenAccountVault(innerKey, anch, sealedAv)
	if err != nil {
		t.Fatal(err)
	}
	if len(av.Devices) != 1 || av.Devices[0].Id != "dev-pub-2" || av.LastDeviceId != "dev-pub-2" || av.Devices[0].Record.Uuid != devUuid || string(av.Devices[0].Record.Idms) != "\x05\x06" {
		t.Fatalf("expected deduplicated newer device dev-pub-2, got %+v last=%q", av.Devices, av.LastDeviceId)
	}

	// Verify unowned sentinel account row ('') stays empty with zero envelopes.
	var unownedVault []byte
	if err := d.conn.QueryRowContext(ctx, "SELECT vault FROM accounts WHERE anch=''").Scan(&unownedVault); err != nil || len(unownedVault) != 0 {
		t.Fatalf("unowned sentinel vault = len %d, err=%v; want empty", len(unownedVault), err)
	}
	var unownedPkgAnch string
	if err := d.conn.QueryRowContext(ctx, "SELECT account_anch FROM packages WHERE id='pkg-unowned'").Scan(&unownedPkgAnch); err != nil || unownedPkgAnch != "" {
		t.Fatalf("pkg-unowned account_anch = %q, err=%v; want ''", unownedPkgAnch, err)
	}
	var envCount int
	if err := d.conn.QueryRowContext(ctx, "SELECT count(*) FROM account_logins").Scan(&envCount); err != nil || envCount != 3 {
		t.Fatalf("account_logins count = %d, err=%v; want 3", envCount, err)
	}

	// Verify signed-out local upgrade with an account-owned device clears sv.DeviceId,
	// while keeping all local devices in sv.GuestDevices and setting av.LastDeviceId.
	t.Run("signed out account-owned device resets DeviceId", func(t *testing.T) {
		dir2 := t.TempDir()
		localKey2, _ := seedV12Database(t, dir2, false)
		rawConn, err := sql.Open("sqlite", filepath.Join(dir2, "metadata.db")+connectionPragmas)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rawConn.Exec("UPDATE sessions SET secrets=NULL WHERE id='local'"); err != nil {
			rawConn.Close()
			t.Fatal(err)
		}
		rawConn.Close()

		d2, err := OpenWith(dir2, OpenOptions{Public: false})
		if err != nil {
			t.Fatal(err)
		}
		defer d2.Close()
		sealedSv2, err := d2.ReadSessionVault(context.Background(), LocalSessionId)
		if err != nil {
			t.Fatal(err)
		}
		sv2, err := vault.OpenSessionVault(localKey2, LocalSessionId, sealedSv2)
		if err != nil {
			t.Fatal(err)
		}
		if sv2.DeviceId != "" {
			t.Fatalf("signed-out account-owned DeviceId should be cleared, got %q", sv2.DeviceId)
		}
		if len(sv2.GuestDevices) != 3 {
			t.Fatalf("expected 3 local devices in pool, got %+v", sv2.GuestDevices)
		}
		accounts2, err := d2.ListAccounts(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range accounts2 {
			if len(row.Vault) == 0 {
				continue
			}
			av2, err := vault.OpenAccountVault(localKey2, row.Anch, row.Vault)
			if err != nil {
				t.Fatal(err)
			}
			if len(av2.Devices) != 0 || av2.LastDeviceId != "dev-spare" {
				t.Fatalf("unexpected account vault: %+v", av2)
			}
		}
	})

	// Close so WAL checkpoints into metadata.db, then verify no old plaintext remains on disk.
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	rawDb, err := os.ReadFile(filepath.Join(dir, "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"Alice Example", "alice@example.com", "79991112233", "123456789"} {
		if strings.Contains(string(rawDb), needle) {
			t.Fatalf("plaintext %q remained in metadata.db after v13 migration + VACUUM", needle)
		}
	}
	if bytes.Contains(rawDb, devUuid[:]) {
		t.Fatal("raw device UUID remained in metadata.db after v13 migration + VACUUM")
	}

	// Reopening public DB in local mode must be rejected.
	if _, err := OpenWith(dir, OpenOptions{Public: false}); err == nil {
		t.Fatal("expected error opening public DB in local mode")
	}
}

func TestMigrateV11ToV13NormalizesUnsupportedDevices(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	localKey, err := vault.LoadLocalKey(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	rawDb, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db")+connectionPragmas)
	if err != nil {
		t.Fatal(err)
	}
	rawDb.SetMaxOpenConns(1)
	for v := 1; v <= 11; v++ {
		script, readErr := migrations.ReadFile(filepath.Join("migrations", fileNameForMigration(v)))
		if readErr != nil {
			rawDb.Close()
			t.Fatal(readErr)
		}
		if _, execErr := rawDb.Exec(string(script)); execErr != nil {
			rawDb.Close()
			t.Fatalf("migration %d: %v", v, execErr)
		}
	}
	if _, err := rawDb.Exec("PRAGMA user_version=11"); err != nil {
		rawDb.Close()
		t.Fatal(err)
	}
	uuid178 := []byte{0x17, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuid1410 := []byte{0x14, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuid18 := []byte{0x18, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuid177 := []byte{0x77, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuid157 := []byte{0x57, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuid266 := []byte{0x66, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuidBad := []byte{0x99, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	uuid15 := []byte{0x15, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	localSecrets := sealLegacyForTest(t, localKey, "local", vault.LegacySecrets{Password: "keep-me", PasswordToken: "tok"})
	if _, err := rawDb.Exec(`INSERT INTO accounts(id,name) VALUES('acc1','A1'),('acc2','A2'),('acc3','A3'),('acc4','A4')`); err != nil {
		rawDb.Close()
		t.Fatal(err)
	}
	if _, err := rawDb.Exec(`INSERT INTO devices(id,session_id,account_id,uuid,local_user_id,model,os_version,language,locale,compliance_id,time_zone,idms_generation,idms,routing,amd,storefront,updated_at) VALUES
			('d178','local','acc1',?,'lu178','Mac17,8','27.2','ru-ru','ru_RU','RU','Europe/Moscow',2,X'0102','84215040',X'0304','143469','2026-12-22T00:00:00Z'),
			('d1410','local',NULL,?,'lu1410','Mac14,10','15.7','en-us','en_US','US','UTC',2,X'0203','67437824',X'0B0C','143469','2026-12-22T00:00:00Z'),
			('d18','local','acc4',?,'lu18','Mac18,1','27.3.1','en-us','en_US','US','UTC',2,X'0506','67437824',X'0A0B','143441','2026-12-22T00:00:00Z'),
			('d177','local',NULL,?,'lu177','Mac17,7','26.5','en-us','en_US','US','UTC',2,X'0909','67437824',NULL,'','2026-12-23T00:00:00Z'),
			('d157','local',NULL,?,'lu157','MacBookAir9,1','15.7','en-us','en_US','US','UTC',2,X'0B0C','67437824',NULL,'','2026-12-23T00:00:00Z'),
			('d266','local',NULL,?,'lu266','Mac15,13','26.6.2','en-us','en_US','US','UTC',2,X'0D0E','67437824',NULL,'','2026-12-23T00:00:00Z'),
			('dbad','local','acc3',?,'lubad','Mac99,1','99.9','ru-ru','ru_RU','RU','Europe/Moscow',2,X'0F10','67437824',NULL,'143469','2026-12-23T00:00:00Z'),
			('d15','local','acc2',?,'lu15','Mac15,13','26.5','en-us','en_US','US','UTC',2,X'0708','67437824',X'090A','143441','2026-12-22T00:00:00Z')`,
		uuid178, uuid1410, uuid18, uuid177, uuid157, uuid266, uuidBad, uuid15); err != nil {
		rawDb.Close()
		t.Fatal(err)
	}
	if _, err := rawDb.Exec(`INSERT INTO sessions(id,scope,device_id,csrf,secrets,password_saved,expires_at) VALUES('local','local','d178','csrf1',?,1,0)`, localSecrets); err != nil {
		rawDb.Close()
		t.Fatal(err)
	}
	rawDb.Close()

	d, err := OpenWith(dir, OpenOptions{Public: false})
	if err != nil {
		t.Fatalf("OpenWith after v11 seed failed: %v", err)
	}
	defer d.Close()

	ctx := context.Background()
	var version int
	if err := d.conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("user_version = %d (%v), want %d", version, err, schemaVersion)
	}

	sealedSv, err := d.ReadSessionVault(ctx, LocalSessionId)
	if err != nil {
		t.Fatalf("ReadSessionVault: %v", err)
	}
	sv, err := vault.OpenSessionVault(localKey, LocalSessionId, sealedSv)
	if err != nil {
		t.Fatalf("OpenSessionVault: %v", err)
	}
	if sv.DeviceId != "d178" || sv.Auth == nil || sv.Auth.Password != "keep-me" || sv.Auth.PasswordToken != "tok" {
		t.Fatalf("local session for upgraded supported d178 altered: %+v", sv)
	}

	byId := map[string]vault.DeviceEntry{}
	for _, dev := range sv.GuestDevices {
		byId[dev.Id] = dev
	}
	accounts, err := d.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range accounts {
		if len(row.Vault) == 0 {
			continue
		}
		av, err := vault.OpenAccountVault(localKey, row.Anch, row.Vault)
		if err != nil {
			t.Fatal(err)
		}
		for _, dev := range av.Devices {
			byId[dev.Id] = dev
		}
	}

	// Signed-in supported model with old OS upgraded to 26.5 and landed in account vault with state intact.
	d178 := byId["d178"]
	if d178.Record.Settings.Model != "Mac17,8" || d178.Record.Settings.OsVersion != "26.5" || string(d178.Record.Uuid[:]) != string(uuid178) || string(d178.Record.Idms) != "\x01\x02" || string(d178.Record.Amd) != "\x03\x04" {
		t.Fatalf("d178 not upgraded cleanly: %+v", d178)
	}
	// Unauthenticated trusted backup with supported model + old OS kept Apple state on 26.5 in GuestDevices.
	d1410 := byId["d1410"]
	if d1410.Record.Settings.Model != "Mac14,10" || d1410.Record.Settings.OsVersion != "26.5" || string(d1410.Record.Uuid[:]) != string(uuid1410) || string(d1410.Record.Idms) != "\x02\x03" || string(d1410.Record.Amd) != "\x0b\x0c" || d1410.Record.Storefront != "143469" {
		t.Fatalf("d1410 trusted backup not preserved cleanly: %+v", d1410)
	}
	// Unauthenticated supported model with old OS upgraded to 26.5 and cleared stale idms.
	d266 := byId["d266"]
	if d266.Record.Settings.Model != "Mac15,13" || d266.Record.Settings.OsVersion != "26.5" || string(d266.Record.Uuid[:]) != string(uuid266) || len(d266.Record.Idms) != 0 || d266.Record.IdmsGeneration != 0 {
		t.Fatalf("d266 not upgraded cleanly: %+v", d266)
	}
	// Excluded models replaced with fresh UUIDs and cleared Apple state.
	for _, tc := range []struct {
		id       string
		oldModel string
		oldUuid  []byte
	}{
		{"d18", "Mac18,1", uuid18},
		{"d177", "Mac17,7", uuid177},
		{"d157", "MacBookAir9,1", uuid157},
		{"dbad", "Mac99,1", uuidBad},
	} {
		dev, ok := byId[tc.id]
		if !ok {
			t.Fatalf("%s missing after v11->v13 migration", tc.id)
		}
		if dev.Record.Settings.Model == tc.oldModel || dev.Record.Settings.OsVersion != "26.5" || !applekit.ValidDeviceSettings(dev.Record.Settings) || string(dev.Record.Uuid[:]) == string(tc.oldUuid) || len(dev.Record.Idms) != 0 || len(dev.Record.Amd) != 0 || dev.Record.IdmsGeneration != 0 || dev.Record.Storefront != "" {
			t.Fatalf("%s not replaced cleanly: %+v", tc.id, dev)
		}
		if _, isGuest := func() (vault.DeviceEntry, bool) {
			for _, g := range sv.GuestDevices {
				if g.Id == tc.id {
					return g, true
				}
			}
			return vault.DeviceEntry{}, false
		}(); !isGuest {
			t.Fatalf("%s should live in GuestDevices after account_id reset", tc.id)
		}
	}
	// Supported d15 stayed untouched in its account vault.
	d15 := byId["d15"]
	if d15.Record.Settings.Model != "Mac15,13" || string(d15.Record.Uuid[:]) != string(uuid15) || string(d15.Record.Idms) != "\x07\x08" || string(d15.Record.Amd) != "\x09\x0a" {
		t.Fatalf("d15 altered: %+v", d15)
	}
}
