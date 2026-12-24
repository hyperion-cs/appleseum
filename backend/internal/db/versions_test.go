package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/paging"
)

func TestMigration009To010AddsVersionPlatformsBitmask(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	rawDb, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db")+connectionPragmas)
	if err != nil {
		t.Fatal(err)
	}
	for v := 1; v <= 9; v++ {
		script, err := migrations.ReadFile("migrations/00" + string(rune('0'+v)) + ".sql")
		if err != nil {
			rawDb.Close()
			t.Fatal(err)
		}
		if _, err := rawDb.Exec(string(script)); err != nil {
			rawDb.Close()
			t.Fatalf("migration %d: %v", v, err)
		}
	}
	if _, err := rawDb.Exec(`INSERT INTO accounts(id) VALUES('owner');
 INSERT INTO app_version_lists(account_id,app_id,revision,fetched_at,latest) VALUES('owner',100,'rev1','2026-12-01T00:00:00Z','1');
 INSERT INTO app_versions(account_id,app_id,version_id,position,version,minimum_os) VALUES('owner',100,'1',0,'1.0','15.0')`); err != nil {
		rawDb.Close()
		t.Fatal(err)
	}
	if err := rawDb.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	var version int
	if err := s.conn.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("user_version = %d (%v), want %d", version, err, schemaVersion)
	}

	ctx := context.Background()
	var anch string
	if err := s.conn.QueryRow("SELECT account_anch FROM app_version_lists WHERE app_id=100").Scan(&anch); err != nil {
		t.Fatal(err)
	}
	scope := Scope{Owner: anch}
	list, err := s.VersionList(ctx, anch, 100)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.Versions(ctx, scope, 100, list, paging.Page{Limit: 10})
	if err != nil || len(page.Items) != 1 || len(page.Items[0].Platforms) != 0 || page.Items[0].Platforms == nil {
		t.Fatalf("legacy row platforms = %#v (err=%v), want empty non-nil slice", page.Items, err)
	}

	list, err = s.SaveVersionList(ctx, anch, 100, "2", []string{"1", "2"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveVersionMetadata(ctx, anch, 100, "1", applekit.VersionMetadata{
		Version:   "1.0",
		Build:     "10",
		MinimumOs: "15.6",
		Platforms: []string{"tvOS"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveVersionMetadata(ctx, anch, 100, "2", applekit.VersionMetadata{
		Version:   "2.0",
		Build:     "20",
		MinimumOs: "17.0",
		Platforms: []string{"watchOS", "iOS", "iPadOS", "iOS"},
	}); err != nil {
		t.Fatal(err)
	}

	page, err = s.Versions(ctx, scope, 100, list, paging.Page{Limit: 10})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("Versions = %+v (err=%v)", page.Items, err)
	}
	if !slices.Equal(page.Items[0].Platforms, []string{"iOS", "iPadOS", "watchOS"}) {
		t.Fatalf("version 2 platforms = %v, want [iOS iPadOS watchOS]", page.Items[0].Platforms)
	}
	if !slices.Equal(page.Items[1].Platforms, []string{"tvOS"}) {
		t.Fatalf("version 1 platforms = %v, want [tvOS]", page.Items[1].Platforms)
	}
}

func TestVersionPlatformBitsArePinned(t *testing.T) {
	cases := []struct {
		names []string
		mask  int
	}{
		{[]string{applekit.PlatformIos}, 1},
		{[]string{applekit.PlatformIpados}, 2},
		{[]string{applekit.PlatformTvos}, 4},
		{[]string{applekit.PlatformWatchos}, 8},
		{[]string{applekit.PlatformVisionos}, 16},
		{[]string{applekit.PlatformWatchos, applekit.PlatformIos, applekit.PlatformIpados, "unknown"}, 11},
		{nil, 0},
	}
	for _, tc := range cases {
		if got := encodePlatforms(tc.names); got != tc.mask {
			t.Fatalf("encodePlatforms(%v) = %d, want %d", tc.names, got, tc.mask)
		}
	}
	if got := decodePlatforms(0); got == nil || len(got) != 0 {
		t.Fatalf("decodePlatforms(0) = %#v, want empty non-nil slice", got)
	}
	if got := decodePlatforms(11); !slices.Equal(got, []string{applekit.PlatformIos, applekit.PlatformIpados, applekit.PlatformWatchos}) {
		t.Fatalf("decodePlatforms(11) = %v", got)
	}
}
