package integration_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/vault"
)

func packageDiskPath(t *testing.T, dir, id string) string {
	t.Helper()
	var blobSha256 string
	err := deviceDb(t, dir).QueryRow("SELECT blob_sha256 FROM packages WHERE id=?", id).Scan(&blobSha256)
	if err != nil {
		t.Fatal(err)
	}
	if blobSha256 != "" {
		return filepath.Join(dir, "packages", blobSha256+".ipa")
	}
	return filepath.Join(dir, "packages", id+".ipa")
}

func localSessionVault(t *testing.T, dir string) (vault.SessionVault, bool) {
	t.Helper()
	var sealed []byte
	err := deviceDb(t, dir).QueryRow("SELECT vault FROM sessions WHERE id='local'").Scan(&sealed)
	if err == sql.ErrNoRows || err == nil && len(sealed) == 0 {
		return vault.SessionVault{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	key, err := vault.LoadLocalKey(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(key)
	sv, err := vault.OpenSessionVault(key, "local", sealed)
	if err != nil {
		t.Fatal(err)
	}
	return sv, true
}

func localSecrets(t *testing.T, dir string) (result struct {
	Password      string
	PasswordToken string
	Cookies       []applekit.SessionCookie
}) {
	t.Helper()
	sv, ok := localSessionVault(t, dir)
	if !ok || sv.Auth == nil {
		return
	}
	defer sv.Clear()
	result.Password = sv.Auth.Password
	result.PasswordToken = sv.Auth.PasswordToken
	result.Cookies = sv.Auth.Cookies
	return
}
