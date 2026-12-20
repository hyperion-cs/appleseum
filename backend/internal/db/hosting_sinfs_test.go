package db

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"appleseum/backend/internal/paging"
	"appleseum/backend/internal/wire"
	"github.com/hyperion-cs/appleseum/applekit/ipa"
)

func TestCollapsedMigrationUpgradesExistingLibrary(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db")+connectionPragmas)
	if err != nil {
		t.Fatal(err)
	}
	first, err := migrations.ReadFile("migrations/001.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(string(first)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("INSERT INTO accounts(id,name) VALUES('existing','Saved account')"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		var version int
		var name string
		if err := s.conn.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion {
			t.Fatal("schema version", version, err)
		}
		if err := s.conn.QueryRow("SELECT name FROM accounts WHERE id='existing'").Scan(&name); err != nil || name != "Saved account" {
			t.Fatal("existing account was lost", name, err)
		}
		for _, table := range []string{"drm_keys", "hosting_package_sinfs", "app_platforms"} {
			var found int
			if err := s.conn.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&found); err != nil || found != 1 {
				t.Fatalf("missing table %s after migration: %d %v", table, found, err)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHostingPackageSinfsPersistAndCascadeOnStop(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.conn.Exec("INSERT INTO sessions(id,scope,csrf) VALUES('local','local','fixture')"); err != nil {
		t.Fatal(err)
	}
	pkgId := NewId()
	partial := filepath.Join(s.Directory(), "packages", pkgId+".partial")
	if err := s.BeginImport(ctx, Import{Id: pkgId, SessionId: "local", Name: "Example", AppId: -1}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partial, []byte("ipa"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishDownload(ctx, Scope{}, pkgId, partial, ipa.Metadata{Bundle: "com.example.app", Version: "1"}, 3, "", "", "", false); err != nil {
		t.Fatal(err)
	}

	sinfPath := "Payload/Example.app/SC_Info/Example.sinf"
	sinfBlob := bytes.Repeat([]byte{0x42}, 128)
	hostingId := NewId()
	if _, err := s.CreateHosting(ctx, Scope{}, NewHosting{
		Id:        hostingId,
		SessionId: "local",
		Owner:     "local",
		Packages:  []string{pkgId},
		Limit:     8,
		Sinfs:     map[string]map[string][]byte{pkgId: {sinfPath: sinfBlob}},
	}); err != nil {
		t.Fatal(err)
	}

	got, err := s.HostingPackageSinfs(ctx, hostingId, pkgId)
	if err != nil || !bytes.Equal(got[sinfPath], sinfBlob) {
		t.Fatalf("HostingPackageSinfs = (%v, %v)", got, err)
	}

	if stopped, err := s.StopHostings(ctx, Scope{Owner: "local"}, wire.Selection{Ids: []string{hostingId}}); err != nil || !slices.Equal(stopped, []string{hostingId}) {
		t.Fatalf("StopHostings = (%v, %v)", stopped, err)
	}
	got, err = s.HostingPackageSinfs(ctx, hostingId, pkgId)
	if err != nil || len(got) != 0 {
		t.Fatalf("stopped hosting left SINFs behind: %v %v", got, err)
	}
}

func TestMigrationV5ToV6RenamesShareSchemaToHosting(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	rawDb, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db")+connectionPragmas)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"migrations/001.sql", "migrations/002.sql", "migrations/003.sql", "migrations/004.sql", "migrations/005.sql"} {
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
	pkgId := NewId()
	shareId := NewId()
	sinfPath := "Payload/Demo.app/SC_Info/Demo.sinf"
	sinfBlob := bytes.Repeat([]byte{0x11}, 64)
	if _, err := rawDb.Exec(`
		INSERT INTO accounts(id) VALUES('owner');
		INSERT INTO sessions(id,scope,csrf) VALUES('s1','local','csrf');
		INSERT INTO table_preferences(session_id,resource,sort,direction,delisted,mine,revision) VALUES('s1','shares','name','asc',0,0,3);
	`); err != nil {
		rawDb.Close()
		t.Fatal(err)
	}
	if _, err := rawDb.Exec(`INSERT INTO packages(id,account_id,app_id,name,created_at,bundle,version,display_version,size,blob_sha256) VALUES(?,'owner',1,'Demo App','2026-12-13T10:00:00Z','com.example.demo','1','1.0',3,'')`, pkgId); err != nil {
		rawDb.Close()
		t.Fatal(err)
	}
	if _, err := rawDb.Exec(`INSERT INTO shares(id,created_at,creator_session_id,owner_id,owner_name,target_dsid,target_account) VALUES(?,'2026-12-13T10:01:00Z','s1','owner','Alice','123','alice@example.test')`, shareId); err != nil {
		rawDb.Close()
		t.Fatal(err)
	}
	if _, err := rawDb.Exec(`INSERT INTO share_packages(share_id,package_id) VALUES(?,?)`, shareId, pkgId); err != nil {
		rawDb.Close()
		t.Fatal(err)
	}
	if _, err := rawDb.Exec(`INSERT INTO share_package_sinfs(share_id,package_id,sinf_path,sinf) VALUES(?,?,?,?)`, shareId, pkgId, sinfPath, sinfBlob); err != nil {
		rawDb.Close()
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "packages", pkgId+".ipa"), []byte("ipa"), 0o600); err != nil {
		rawDb.Close()
		t.Fatal(err)
	}
	rawDb.Close()

	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var version int
	if err := s.conn.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("user_version = %d, want %d (%v)", version, schemaVersion, err)
	}
	ctx := context.Background()
	item, err := s.Hosting(ctx, Scope{}, shareId)
	if err != nil || item.Id != shareId || item.Owner != "Alice" || item.TargetAccount != "alice@example.test" || item.Name != "Demo App" {
		t.Fatalf("migrated Hosting = %+v, err=%v", item, err)
	}
	page, err := s.Hostings(ctx, Scope{}, Query{Sort: "createdAt", Search: "alice", Page: paging.Page{Limit: 10}})
	if err != nil || page.Total != 1 || page.Items[0].Id != shareId {
		t.Fatalf("migrated Hostings search = %+v, err=%v", page, err)
	}
	gotSinfs, err := s.HostingPackageSinfs(ctx, shareId, pkgId)
	if err != nil || !bytes.Equal(gotSinfs[sinfPath], sinfBlob) {
		t.Fatalf("migrated HostingPackageSinfs = %+v, err=%v", gotSinfs, err)
	}
	tables, err := s.Tables(ctx, "s1")
	if err != nil || tables.Hosting.Value.Sort != "name" || tables.Hosting.Value.Direction != wire.Ascending || tables.Hosting.Revision != 3 {
		t.Fatalf("migrated table_preferences = %+v, err=%v", tables.Hosting, err)
	}
	for _, oldName := range []string{"shares", "share_packages", "share_package_sinfs", "share_list"} {
		var found int
		if err := s.conn.QueryRow("SELECT count(*) FROM sqlite_master WHERE name=?", oldName).Scan(&found); err != nil || found != 0 {
			t.Fatalf("old sqlite object %s still present: %d (%v)", oldName, found, err)
		}
	}
	if !item.AutoStop {
		t.Fatalf("expected migrated hosting auto_stop=true, got %+v", item)
	}
}

func TestHostingAutoStopReuseReplaceAndExpire(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.conn.Exec("INSERT INTO sessions(id,scope,csrf) VALUES('s1','local','csrf')"); err != nil {
		t.Fatal(err)
	}
	pkg1 := NewId()
	pkg2 := NewId()
	for i, pkgId := range []string{pkg1, pkg2} {
		partial := filepath.Join(s.Directory(), "packages", pkgId+".partial")
		if err := s.BeginImport(ctx, Import{Id: pkgId, SessionId: "s1", Name: "App", AppId: -int64(i + 1)}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(partial, []byte("ipa"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.PublishDownload(ctx, Scope{}, pkgId, partial, ipa.Metadata{Bundle: "com.example.app" + string(rune('1'+i)), Version: "1"}, 3, "", "", "", false); err != nil {
			t.Fatal(err)
		}
	}

	h1 := NewId()
	gotId, err := s.CreateHosting(ctx, Scope{Owner: "account:1", Public: true}, NewHosting{
		Id: h1, SessionId: "s1", Owner: "account:1", TargetDsid: "111", AutoStop: true, Packages: []string{pkg1}, Limit: 1,
	})
	if err != nil || gotId != h1 {
		t.Fatalf("CreateHosting = (%q, %v)", gotId, err)
	}
	// Duplicate reuses existing hosting id.
	dupId, err := s.CreateHosting(ctx, Scope{Owner: "account:1", Public: true}, NewHosting{
		Id: NewId(), SessionId: "s1", Owner: "account:1", TargetDsid: "111", AutoStop: true, Packages: []string{pkg1}, Limit: 1,
	})
	if err != nil || dupId != h1 {
		t.Fatalf("duplicate CreateHosting = (%q, %v), want (%q, nil)", dupId, err, h1)
	}
	// CreateHosting with ReplaceId works even when owner is at hosting limit (Limit: 1).
	h2 := NewId()
	replacedId, err := s.CreateHosting(ctx, Scope{Owner: "account:1", Public: true}, NewHosting{
		Id: h2, ReplaceId: h1, SessionId: "s1", Owner: "account:1", TargetDsid: "222", AutoStop: false, Packages: []string{pkg1}, Limit: 1,
	})
	if err != nil || replacedId != h2 {
		t.Fatalf("CreateHosting(ReplaceId) = (%q, %v)", replacedId, err)
	}
	if _, err := s.Hosting(ctx, Scope{}, h1); err == nil {
		t.Fatal("old hosting survived ReplaceId")
	}
	// AutoStop=false is not removed by ExpireAutoStopHosting or autoStopOnly ExpireHostings.
	removed, err := s.ExpireAutoStopHosting(ctx, h2)
	if err != nil || removed {
		t.Fatalf("ExpireAutoStopHosting(auto_stop=0) = (%t, %v)", removed, err)
	}
	expiredIds, err := s.ExpireHostings(ctx, []string{h2}, true)
	if err != nil || len(expiredIds) != 0 {
		t.Fatalf("ExpireHostings(autoStopOnly=true) = (%v, %v)", expiredIds, err)
	}
	// Foreign owner cannot toggle autoStop.
	if err := s.UpdateHostingAutoStop(ctx, Scope{Owner: "account:2", Public: true}, h2, true); err == nil {
		t.Fatal("foreign owner updated auto_stop")
	}
	if err := s.UpdateHostingAutoStop(ctx, Scope{Owner: "account:1", Public: true}, h2, true); err != nil {
		t.Fatal(err)
	}
	removed, err = s.ExpireAutoStopHosting(ctx, h2)
	if err != nil || !removed {
		t.Fatalf("ExpireAutoStopHosting(auto_stop=1) = (%t, %v)", removed, err)
	}

	// ExpireHostings respects autoStopOnly when false vs true.
	h3 := NewId()
	if _, err := s.CreateHosting(ctx, Scope{Owner: "account:1", Public: true}, NewHosting{
		Id: h3, SessionId: "s1", Owner: "account:1", TargetDsid: "111", AutoStop: false, Packages: []string{pkg2}, Limit: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if expiredIds, err := s.ExpireHostings(ctx, []string{h3}, false); err != nil || !slices.Equal(expiredIds, []string{h3}) {
		t.Fatalf("ExpireHostings(autoStopOnly=false) = (%v, %v)", expiredIds, err)
	}
}
