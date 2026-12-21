package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"appleseum/backend/internal/app"
)

type dataSnapshot struct {
	sourceDir string
	tempDir   string
	unlock    func() error
}

func isAppleseumDataDir(dir string) bool {
	if info, err := os.Stat(filepath.Join(dir, "metadata.db")); err == nil && info.Mode().IsRegular() {
		return true
	}
	if info, err := os.Stat(filepath.Join(dir, "packages")); err == nil && info.IsDir() {
		return true
	}
	return false
}

func prepareSnapshot(data string, ish bool) (*dataSnapshot, error) {
	sourceDir, err := resolveDataDirectory(data)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(sourceDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("snapshot source data directory does not exist: %s", sourceDir)
		}
		return nil, fmt.Errorf("stat snapshot source data directory %q: %w", sourceDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("snapshot source data directory is not a directory: %s", sourceDir)
	}
	if !isAppleseumDataDir(sourceDir) {
		return nil, fmt.Errorf("not an Appleseum data directory (missing metadata.db and packages/): %s", sourceDir)
	}
	unlock, err := app.LockDataDir(sourceDir, ish)
	if err != nil {
		return nil, err
	}
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			_ = unlock()
		}
	}()
	tempDir, err := os.MkdirTemp("", "appleseum-snapshot-*")
	if err != nil {
		return nil, fmt.Errorf("create snapshot directory: %w", err)
	}
	defer func() {
		if cleanupOnErr {
			_ = os.RemoveAll(tempDir)
		}
	}()
	if err := copySnapshotTree(sourceDir, tempDir, ""); err != nil {
		return nil, fmt.Errorf("prepare snapshot from %q: %w", sourceDir, err)
	}
	if err := os.MkdirAll(filepath.Join(tempDir, "packages"), 0o700); err != nil {
		return nil, fmt.Errorf("create snapshot packages directory: %w", err)
	}
	cleanupOnErr = false
	return &dataSnapshot{sourceDir: sourceDir, tempDir: tempDir, unlock: unlock}, nil
}

func (s *dataSnapshot) Close() error {
	var removeErr, unlockErr error
	if s.tempDir != "" {
		removeErr = os.RemoveAll(s.tempDir)
		s.tempDir = ""
	}
	if s.unlock != nil {
		unlockErr = s.unlock()
		s.unlock = nil
	}
	return errors.Join(removeErr, unlockErr)
}

func snapshotSymlinkMode(relDir string) string {
	switch {
	case relDir == "packages":
		return "ipa"
	case relDir == "icons":
		return "all"
	case strings.Count(relDir, "/") == 2 && strings.HasPrefix(relDir, "store-admin/") && strings.HasSuffix(relDir, "/ipa"):
		return "ipa"
	case strings.Count(relDir, "/") == 2 && (strings.HasPrefix(relDir, "stores/") || strings.HasPrefix(relDir, "store-admin/")) && strings.HasSuffix(relDir, "/icons"):
		return "all"
	default:
		return ""
	}
}

func copySnapshotTree(srcDir, dstDir, relDir string) error {
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	mode := snapshotSymlinkMode(relDir)
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || (relDir == "" && name == "logs") || strings.HasSuffix(name, "-shm") {
			continue
		}
		srcPath := filepath.Join(srcDir, name)
		dstPath := filepath.Join(dstDir, name)
		info, err := os.Stat(srcPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		if mode != "" {
			if info.IsDir() || (mode == "ipa" && !strings.HasSuffix(name, ".ipa")) {
				continue
			}
			if err := os.Symlink(srcPath, dstPath); err != nil {
				return err
			}
			continue
		}
		if info.IsDir() {
			if err := copySnapshotTree(srcPath, dstPath, path.Join(relDir, name)); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() || (relDir == "" && isLogFile(name)) {
			continue
		}
		if err := copySnapshotFile(srcPath, dstPath); err != nil {
			return err
		}
	}
	return nil
}

func isLogFile(name string) bool {
	return strings.HasSuffix(name, ".log") || strings.Contains(name, ".log.")
}

func copySnapshotFile(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, in.Close())
	}()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
