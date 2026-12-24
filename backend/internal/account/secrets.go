package account

import (
	"errors"

	"appleseum/backend/internal/vault"
)

const (
	maxStoreTokenBytes  = 4_096
	storeTokenAadPrefix = "store_token:"
)

// DrmKeyModel is an alias for vault.DrmKeyModel (one FairPlay model key generation).
type DrmKeyModel = vault.DrmKeyModel

// DrmKeySecret holds all sensitive FairPlay model keys for one Apple account in memory.
type DrmKeySecret struct {
	Dsid uint64
	User uint32
	Keys []DrmKeyModel
}

// Clear overwrites sensitive key material inside DrmKeySecret.
func (s *DrmKeySecret) Clear() {
	if s == nil {
		return
	}
	for i := range s.Keys {
		clear(s.Keys[i].ModelKey[:])
		s.Keys[i].KeyId = 0
	}
	s.Dsid = 0
	s.User = 0
	s.Keys = nil
}

// SealStoreToken encrypts a GitHub PAT under key, authenticated with the target repository slug.
func SealStoreToken(key []byte, repo, token string) ([]byte, error) {
	if len(token) == 0 || len(token) > maxStoreTokenBytes {
		return nil, errors.New("invalid store token length")
	}
	box, err := vault.Cipher(key)
	if err != nil {
		return nil, err
	}
	raw := []byte(token)
	defer clear(raw)
	aad := []byte(storeTokenAadPrefix + repo)
	return box.Seal(nil, nil, raw, aad), nil
}

// OpenStoreToken decrypts a sealed GitHub PAT for the target repository.
func OpenStoreToken(key []byte, repo string, sealed []byte) (string, error) {
	box, err := vault.Cipher(key)
	if err != nil {
		return "", err
	}
	aad := []byte(storeTokenAadPrefix + repo)
	raw, err := box.Open(nil, nil, sealed, aad)
	if err != nil {
		return "", vault.ErrKey
	}
	defer clear(raw)
	if len(raw) == 0 || len(raw) > maxStoreTokenBytes {
		return "", errors.New("stored token exceeds size limit")
	}
	return string(raw), nil
}
