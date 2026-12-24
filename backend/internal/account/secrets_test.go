package account

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"appleseum/backend/internal/vault"
)

func TestLocalKeyIsStableAndNeverReplacesMissingOrDamagedState(t *testing.T) {
	dir := t.TempDir()
	if _, err := vault.LoadLocalKey(dir, true); err == nil {
		t.Fatal("replaced a missing key required by encrypted records")
	}
	key, err := vault.LoadLocalKey(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	again, err := vault.LoadLocalKey(dir, true)
	if err != nil || !bytes.Equal(key, again) {
		t.Fatal("key changed after restart", err)
	}
	path := filepath.Join(dir, "local.key")
	if err = os.WriteFile(path, []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = vault.LoadLocalKey(dir, false); err == nil {
		t.Fatal("replaced a damaged key")
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != "damaged" {
		t.Fatal("failed validation overwrote the existing key")
	}
}

func TestSealAndOpenStoreToken(t *testing.T) {
	key := bytes.Repeat([]byte{9}, 32)
	token := "github_pat_synthetic_12345"
	sealed, err := SealStoreToken(key, "hyperion-cs/appleseum-store", token)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte(token)) {
		t.Fatal("plaintext token leaked in sealed payload")
	}
	got, err := OpenStoreToken(key, "hyperion-cs/appleseum-store", sealed)
	if err != nil || got != token {
		t.Fatalf("OpenStoreToken got %q err=%v", got, err)
	}
	if _, err := OpenStoreToken(bytes.Repeat([]byte{8}, 32), "hyperion-cs/appleseum-store", sealed); err == nil {
		t.Fatal("expected error with wrong key")
	}
	if _, err := OpenStoreToken(key, "other/repo", sealed); err == nil {
		t.Fatal("expected error with swapped repo AAD")
	}
}
