package db

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestStoreAdminDbIsolationAndPersistence(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	if _, err := OpenStoreAdminDb(dir, "../bad", "repo"); err == nil {
		t.Fatal("expected invalid owner to fail")
	}

	first, err := OpenStoreAdminDb(dir, "hyperion-cs", "appleseum-store")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()

	if _, err := os.Stat(filepath.Join(dir, "metadata.db")); !os.IsNotExist(err) {
		t.Fatal("main metadata.db must not be created by OpenStoreAdminDb")
	}
	info, err := os.Stat(filepath.Join(first.Dir(), storeAdminDbFilename))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("unexpected store.db mode: err=%v mode=%v", err, info.Mode().Perm())
	}

	if err := first.SaveToken(ctx, []byte("sealed-bytes")); err != nil {
		t.Fatal(err)
	}
	if err := first.SaveSyncState(ctx, 42, "2026-12-04-001", "https://github.com/hyperion-cs/appleseum-store/releases/tag/untagged-42", "2026-12-03-001", "https://github.com/hyperion-cs/appleseum-store/releases/tag/2026-12-03-001", []byte("version: 1\n"), []byte(`{}`), "2026-12-04T12:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := first.UpsertVersionMeta(ctx, StoreVersionMeta{
		BundleId:   "com.example.alpha",
		CdHash:     "0123456789012345678901234567890123456789",
		AppId:      123_456,
		Name:       "Alpha",
		ArtistName: "Example",
		Icon:       "0123456789abcdef.png",
	}); err != nil {
		t.Fatal(err)
	}

	st, err := first.LoadState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Owner != "hyperion-cs" || st.Repo != "appleseum-store" || !bytes.Equal(st.SealedToken, []byte("sealed-bytes")) ||
		st.DraftReleaseId != 42 || st.DraftTag != "2026-12-04-001" ||
		st.DraftUrl != "https://github.com/hyperion-cs/appleseum-store/releases/tag/untagged-42" ||
		st.LatestTag != "2026-12-03-001" ||
		st.LatestUrl != "https://github.com/hyperion-cs/appleseum-store/releases/tag/2026-12-03-001" ||
		st.LocalDirty {
		t.Fatalf("unexpected store state: %+v", st)
	}

	if err := first.SaveLocalState(ctx, []byte("version: 1\nreleaseId: \"2026-12-04-001\"\n"), []byte(`{"added":[]}`), []byte(`{"uploadAssets":["a.ipa"]}`), true); err != nil {
		t.Fatal(err)
	}
	st, err = first.LoadState(ctx)
	if err != nil || !st.LocalDirty || !bytes.Contains(st.PendingJson, []byte("a.ipa")) || st.DraftReleaseId != 42 {
		t.Fatalf("expected SaveLocalState to keep remote pointers and set localDirty, got %+v err=%v", st, err)
	}
	if err := first.SaveSyncState(ctx, 43, "2026-12-04-002", "https://github.com/hyperion-cs/appleseum-store/releases/tag/untagged-43", "2026-12-04-001", "https://github.com/hyperion-cs/appleseum-store/releases/tag/2026-12-04-001", []byte("version: 1\n"), []byte(`{}`), "2026-12-04T13:00:00Z"); err != nil {
		t.Fatal(err)
	}
	st, err = first.LoadState(ctx)
	if err != nil || st.LocalDirty || len(st.PendingJson) != 0 {
		t.Fatalf("expected SaveSyncState to clear localDirty and pendingJson, got %+v err=%v", st, err)
	}

	vm, ok, err := first.LookupVersionMeta(ctx, "com.example.alpha", "0123456789012345678901234567890123456789")
	if err != nil || !ok || vm.AppId != 123_456 || vm.Name != "Alpha" || vm.ArtistName != "Example" {
		t.Fatalf("LookupVersionMeta failed: ok=%v err=%v vm=%+v", ok, err, vm)
	}

	if err := first.DeleteToken(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = first.LoadState(ctx)
	if err != nil || len(st.SealedToken) != 0 {
		t.Fatalf("expected cleared token, got len=%d err=%v", len(st.SealedToken), err)
	}

	second, err := OpenStoreAdminDb(dir, "other", "my__store")
	if err != nil {
		t.Fatal(err)
	}
	second.Close()

	repos, err := ListStoreAdminRepos(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 2 || repos[0].Owner != "hyperion-cs" || repos[1].Repo != "my__store" {
		t.Fatalf("unexpected listed repos: %+v", repos)
	}

	if err := DeleteStoreAdminDir(dir, "other", "my__store"); err != nil {
		t.Fatal(err)
	}
	repos, err = ListStoreAdminRepos(dir)
	if err != nil || len(repos) != 1 {
		t.Fatalf("expected 1 repo after delete, got %+v err=%v", repos, err)
	}
}
