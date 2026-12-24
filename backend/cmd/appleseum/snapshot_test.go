//go:build !windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"appleseum/backend/internal/app"
)

func TestSnapshotSourceValidation(t *testing.T) {
	root := t.TempDir()

	missing := filepath.Join(root, "does-not-exist")
	if _, err := prepareSnapshot(missing, false); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("missing source error = %v, want path %q", err, missing)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prepareSnapshot must not create missing source dir: %v", err)
	}

	notDir := filepath.Join(root, "file-not-dir")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareSnapshot(notDir, false); err == nil || !strings.Contains(err.Error(), notDir) {
		t.Fatalf("file source error = %v, want path %q", err, notDir)
	}

	notDataDir := filepath.Join(root, "not-data-dir")
	if err := os.MkdirAll(notDataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(notDataDir, "random.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareSnapshot(notDataDir, false); err == nil || !strings.Contains(err.Error(), "not an Appleseum data directory") {
		t.Fatalf("non-data source error = %v, want not an Appleseum data directory", err)
	}
	if _, err := os.Stat(filepath.Join(notDataDir, ".lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prepareSnapshot must not create .lock in non-data dir: %v", err)
	}

	lockedDir := filepath.Join(root, "locked")
	if err := os.MkdirAll(filepath.Join(lockedDir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	unlock, err := app.LockDataDir(lockedDir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unlock() })

	if _, err := prepareSnapshot(lockedDir, false); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("locked source error = %v, want already in use", err)
	}
}

func TestSnapshotLayoutAndMutualExclusion(t *testing.T) {
	sourceDir := t.TempDir()
	externalPackages := t.TempDir()
	mustWrite := func(base, rel, content string) string {
		t.Helper()
		path := filepath.Join(base, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	shaIpa := strings.Repeat("a", 64) + ".ipa"
	uuidIpa := "00000000-0000-4000-8000-000000000001.ipa"
	iconName := strings.Repeat("b", 64) + ".png"
	storeIcon := "0123456789abcdef.png"

	mustWrite(sourceDir, "metadata.db", "main-db")
	mustWrite(sourceDir, "metadata.db-wal", "main-wal")
	mustWrite(sourceDir, "metadata.db-shm", "main-shm")
	mustWrite(sourceDir, "local.key", "secret-key")
	mustWrite(sourceDir, "local-server.log", "old-log")
	mustWrite(sourceDir, "debug.log.1", "old-rotated-log")
	mustWrite(sourceDir, "logs/debug.log", "nested-log")
	mustWrite(sourceDir, ".hidden-file", "hidden")
	mustWrite(sourceDir, "extra/state.bin", "extra-bytes")
	// Mount packages via a directory symlink to verify traversal follows directory symlinks.
	mustWrite(externalPackages, shaIpa, "sha-ipa-bytes")
	mustWrite(externalPackages, uuidIpa, "uuid-ipa-bytes")
	mustWrite(externalPackages, "temp.partial", "partial")
	mustWrite(externalPackages, "temp.tmp", "tmp")
	mustWrite(externalPackages, "old.ipa.delete", "deleted")
	mustWrite(externalPackages, ".import-1.tmp", "importing")
	if err := os.Symlink(externalPackages, filepath.Join(sourceDir, "packages")); err != nil {
		t.Fatal(err)
	}
	mustWrite(sourceDir, "icons/"+iconName, "icon-bytes")
	mustWrite(sourceDir, "icons/.icon-tmp", "icon-tmp")
	mustWrite(sourceDir, "stores/repo/index.v2.yaml", "index-yaml")
	mustWrite(sourceDir, "stores/repo/meta.json", "{}")
	mustWrite(sourceDir, "stores/repo/icons/"+storeIcon, "store-icon-bytes")
	mustWrite(sourceDir, "stores/repo/icons/.icon-tmp", "hidden-store-icon")
	mustWrite(sourceDir, "store-admin/repo/store.db", "admin-db")
	mustWrite(sourceDir, "store-admin/repo/store.db-wal", "admin-wal")
	mustWrite(sourceDir, "store-admin/repo/store.db-shm", "admin-shm")
	mustWrite(sourceDir, "store-admin/repo/ipa/"+shaIpa, "admin-ipa-bytes")
	mustWrite(sourceDir, "store-admin/repo/ipa/wip.tmp", "admin-tmp")
	mustWrite(sourceDir, "store-admin/repo/icons/"+storeIcon, "admin-icon-bytes")
	mustWrite(sourceDir, "store-admin/.uploads/pending.ipa", "pending")

	snap, err := prepareSnapshot(sourceDir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()

	// Source lock must be held for the lifetime of the snapshot.
	if _, err := prepareSnapshot(sourceDir, false); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("second prepareSnapshot error = %v, want already in use", err)
	}
	if unlock, err := app.LockDataDir(sourceDir, false); err == nil {
		_ = unlock()
		t.Fatal("expected source .lock to be held")
	}

	assertCopied := func(rel, want string) {
		t.Helper()
		dst := filepath.Join(snap.tempDir, rel)
		info, err := os.Lstat(dst)
		if err != nil {
			t.Fatalf("expected copied file %s: %v", rel, err)
		}
		if !info.Mode().IsRegular() {
			t.Fatalf("expected %s to be a regular file, got mode %v", rel, info.Mode())
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected %s perm 0600, got %o", rel, perm)
		}
		got, err := os.ReadFile(dst)
		if err != nil || string(got) != want {
			t.Fatalf("copied %s = %q, %v (want %q)", rel, string(got), err, want)
		}
	}
	assertSymlink := func(rel string) {
		t.Helper()
		dst := filepath.Join(snap.tempDir, rel)
		info, err := os.Lstat(dst)
		if err != nil {
			t.Fatalf("expected symlink %s: %v", rel, err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected %s to be a symlink, got mode %v", rel, info.Mode())
		}
		target, err := os.Readlink(dst)
		if err != nil {
			t.Fatalf("readlink %s: %v", rel, err)
		}
		want := filepath.Join(sourceDir, rel)
		if target != want {
			t.Fatalf("symlink %s target = %q, want %q", rel, target, want)
		}
	}
	assertAbsent := func(rel string) {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(snap.tempDir, rel)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to be absent in snapshot, err=%v", rel, err)
		}
	}

	assertCopied("metadata.db", "main-db")
	assertCopied("metadata.db-wal", "main-wal")
	assertCopied("local.key", "secret-key")
	assertCopied("extra/state.bin", "extra-bytes")
	assertCopied("stores/repo/index.v2.yaml", "index-yaml")
	assertCopied("stores/repo/meta.json", "{}")
	assertCopied("store-admin/repo/store.db", "admin-db")
	assertCopied("store-admin/repo/store.db-wal", "admin-wal")

	assertSymlink("packages/" + shaIpa)
	assertSymlink("packages/" + uuidIpa)
	assertSymlink("icons/" + iconName)
	assertSymlink("stores/repo/icons/" + storeIcon)
	assertSymlink("store-admin/repo/ipa/" + shaIpa)
	assertSymlink("store-admin/repo/icons/" + storeIcon)

	for _, absent := range []string{
		".lock",
		"metadata.db-shm",
		"local-server.log",
		"debug.log.1",
		"logs",
		".hidden-file",
		"packages/temp.partial",
		"packages/temp.tmp",
		"packages/old.ipa.delete",
		"packages/.import-1.tmp",
		"icons/.icon-tmp",
		"stores/repo/icons/.icon-tmp",
		"store-admin/repo/store.db-shm",
		"store-admin/repo/ipa/wip.tmp",
		"store-admin/.uploads",
	} {
		assertAbsent(absent)
	}

	tempDir := snap.tempDir
	if err := snap.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tempDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected snapshot dir %q to be removed after Close, err=%v", tempDir, err)
	}
	unlock, err := app.LockDataDir(sourceDir, false)
	if err != nil {
		t.Fatalf("expected source .lock to be released after Close: %v", err)
	}
	_ = unlock()
}

func TestSnapshotAppIsolation(t *testing.T) {
	sourceDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sourceDir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	seed, err := app.New(app.Config{DataDir: sourceDir, Admin: true, UpdateDisabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	ipaSha := strings.Repeat("c", 64)
	ipaName := ipaSha + ".ipa"
	pkgId := "00000000-0000-4000-8000-000000000002"
	ipaContent := []byte("synthetic ipa fixture")
	ipaPath := filepath.Join(sourceDir, "packages", ipaName)
	if err := os.WriteFile(ipaPath, ipaContent, 0o600); err != nil {
		t.Fatal(err)
	}
	// Seed a referenced package row so we can test deleting a symlinked package via HTTP API.
	seedConn, err := sql.Open("sqlite", filepath.Join(sourceDir, "metadata.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seedConn.Exec("INSERT INTO accounts(anch,vault) VALUES('fixture',X'')"); err != nil {
		_ = seedConn.Close()
		t.Fatal(err)
	}
	if _, err := seedConn.Exec(
		"INSERT INTO packages(id,account_anch,app_id,name,created_at,bundle,version,display_version,minimum_os,blob_sha256,size) VALUES(?,'fixture',1,'Fixture','2026-12-21','test.fixture','1','1.0','15.0',?,?)",
		pkgId, ipaSha, len(ipaContent),
	); err != nil {
		_ = seedConn.Close()
		t.Fatal(err)
	}
	if err := seedConn.Close(); err != nil {
		t.Fatal(err)
	}
	origDb, err := os.ReadFile(filepath.Join(sourceDir, "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}

	snap, err := prepareSnapshot(sourceDir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	svc, err := app.New(app.Config{DataDir: snap.tempDir, Admin: true, UpdateDisabled: true})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	stateRec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(stateRec, httptest.NewRequest(http.MethodGet, "http://localhost/api/state", nil))
	if stateRec.Code != http.StatusOK {
		t.Fatalf("GET /api/state = %d: %s", stateRec.Code, stateRec.Body.String())
	}
	var state struct {
		Csrf string
	}
	if err := json.Unmarshal(stateRec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "http://localhost/api/preferences", strings.NewReader(`{"language":"ru","theme":"dark"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", state.Csrf)
	prefRec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(prefRec, req)
	if prefRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/preferences = %d: %s", prefRec.Code, prefRec.Body.String())
	}
	delReq := httptest.NewRequest(http.MethodPost, "http://localhost/api/library/delete", strings.NewReader(`{"ids":["`+pkgId+`"]}`))
	delReq.Header.Set("Content-Type", "application/json")
	delReq.Header.Set("X-CSRF-Token", state.Csrf)
	delRec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("POST /api/library/delete = %d: %s", delRec.Code, delRec.Body.String())
	}
	if _, err := os.Lstat(filepath.Join(snap.tempDir, "packages", ipaName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected deleted symlink to be removed in snapshot, err=%v", err)
	}

	tempDir := snap.tempDir
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := snap.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tempDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot dir still exists after Close: %v", err)
	}
	afterDb, err := os.ReadFile(filepath.Join(sourceDir, "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(origDb, afterDb) {
		t.Fatal("source metadata.db changed after snapshot run")
	}
	afterIpa, err := os.ReadFile(ipaPath)
	if err != nil || !bytes.Equal(ipaContent, afterIpa) {
		t.Fatalf("source ipa changed or removed: err=%v", err)
	}
}

func snapshotChildCmd(t *testing.T, ctx context.Context, args ...string) *exec.Cmd {
	t.Helper()
	encoded, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	cmdArgs := []string{os.Args[0], "-test.run=^TestSnapshotLifecycleChild$"}
	if emulator := os.Getenv("APPLESEUM_TEST_EXEC"); emulator != "" {
		cmdArgs = append([]string{emulator}, cmdArgs...)
	}
	cmd := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
	cmd.Env = append(os.Environ(),
		"APPLESEUM_SNAPSHOT_TEST=1",
		"APPLESEUM_SNAPSHOT_ARGS="+string(encoded),
	)
	return cmd
}

func TestSnapshotLifecycleChild(t *testing.T) {
	if os.Getenv("APPLESEUM_SNAPSHOT_TEST") == "" {
		return
	}
	var args []string
	if raw := os.Getenv("APPLESEUM_SNAPSHOT_ARGS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &args); err != nil {
			t.Fatal(err)
		}
	}
	os.Args = append([]string{"appleseum"}, args...)
	main()
	os.Exit(0)
}

func TestSnapshotLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	sourceDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sourceDir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	seed, err := app.New(app.Config{DataDir: sourceDir, UpdateDisabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	ipaPath := filepath.Join(sourceDir, "packages", strings.Repeat("d", 64)+".ipa")
	origIpa := []byte("lifecycle ipa")
	if err := os.WriteFile(ipaPath, origIpa, 0o600); err != nil {
		t.Fatal(err)
	}
	origDb, err := os.ReadFile(filepath.Join(sourceDir, "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}

	cmd := snapshotChildCmd(t, ctx,
		"--snapshot",
		"--data", sourceDir,
		"--debug=raw",
		"--http", "127.0.0.1:0",
		"--https", "127.0.0.1:0",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	t.Cleanup(func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})

	lines := make(chan string, 32)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()

	var snapDir string
	sawSource := false
	for snapDir == "" || !sawSource {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("child exited early (snapDir=%q sawSource=%t); stderr=%s", snapDir, sawSource, stderr.String())
			}
			if rest, ok := strings.CutPrefix(line, "Data directory: "); ok && snapDir == "" {
				snapDir = strings.TrimSpace(rest)
			}
			if strings.HasPrefix(line, "Snapshot of: "+sourceDir) {
				sawSource = true
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for startup lines (snapDir=%q sawSource=%t); stderr=%s", snapDir, sawSource, stderr.String())
		}
	}
	if snapDir == sourceDir {
		t.Fatalf("snapshot Data directory equals sourceDir %q", sourceDir)
	}
	if _, err := os.Stat(filepath.Join(snapDir, "logs", "debug.log")); err != nil {
		t.Fatalf("expected raw debug log in snapshot dir: %v", err)
	}

	secondCmd := snapshotChildCmd(t, ctx,
		"--snapshot",
		"--data", sourceDir,
		"--http", "127.0.0.1:0",
		"--https", "127.0.0.1:0",
	)
	secondOut, secondErr := secondCmd.CombinedOutput()
	if secondErr == nil || !strings.Contains(string(secondOut), "already in use") {
		t.Fatalf("expected second --snapshot to fail with already in use; err=%v out=%s", secondErr, secondOut)
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	waited = true
	if err != nil {
		t.Fatalf("snapshot process exited with error: %v; stderr=%s", err, stderr.String())
	}

	if _, err := os.Stat(snapDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected snapshot dir %q to be deleted on exit, err=%v", snapDir, err)
	}
	if _, err := os.Stat(filepath.Join(sourceDir, "logs")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no logs dir created in source, err=%v", err)
	}
	afterDb, err := os.ReadFile(filepath.Join(sourceDir, "metadata.db"))
	if err != nil || !bytes.Equal(origDb, afterDb) {
		t.Fatalf("source metadata.db changed: err=%v", err)
	}
	afterIpa, err := os.ReadFile(ipaPath)
	if err != nil || !bytes.Equal(origIpa, afterIpa) {
		t.Fatalf("source ipa changed: err=%v", err)
	}
}
