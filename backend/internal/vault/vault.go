package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/wire"
)

const (
	maxVaultBytes     = 8_388_608
	innerKeyAadPrefix = "inner:"
	accountAadPrefix  = "account:"
	sessionAadPrefix  = "session:"
	localKeyFilename  = "local.key"
)

var ErrKey = errors.New("session key does not match")

// DeviceEntry is one virtual Apple device stored inside accountVault.Devices (public)
// or sessionVault.Devices (guest in public mode, unified device pool in local mode).
type DeviceEntry struct {
	Id        string
	Record    applekit.DeviceRecord
	UpdatedAt string
}

// Clone returns a deep copy of DeviceEntry's byte slices.
func (e DeviceEntry) Clone() DeviceEntry {
	e.Record.Idms = bytes.Clone(e.Record.Idms)
	e.Record.Amd = bytes.Clone(e.Record.Amd)
	return e
}

// AccountVault is the semi-private per-account blob encrypted under avInnerKey.
// In public mode Devices and DrmKeys hold the account's virtual devices and FairPlay DRM keyring;
// in local mode both pools live in SessionVault (Devices and DrmKeys) and AccountVault only tracks LastDeviceId.
type AccountVault struct {
	Devices      []DeviceEntry
	DrmKeys      []DrmKeyEntry
	LastDeviceId string
}

// Clear overwrites sensitive device provisioning and DRM key material inside AccountVault.
func (v *AccountVault) Clear() {
	if v == nil {
		return
	}
	for i := range v.Devices {
		clear(v.Devices[i].Record.Idms)
		clear(v.Devices[i].Record.Amd)
	}
	v.Devices = nil
	for i := range v.DrmKeys {
		v.DrmKeys[i].Clear()
	}
	v.DrmKeys = nil
	v.LastDeviceId = ""
}

// AuthState holds the active Apple session credentials and identity inside sessionVault.
type AuthState struct {
	Password      string
	PasswordToken string
	Cookies       []applekit.SessionCookie
	Parameters    applekit.SessionParameters
	Login         string
	Logins        []string
	Name          string
	Dsid          string
	Adsid         string
	HbToken       string
	AccountAnch   string
	AvInnerKey    []byte
	Ephemeral     bool
}

// Clear overwrites sensitive fields inside AuthState.
func (a *AuthState) Clear() {
	if a == nil {
		return
	}
	a.Password = ""
	a.PasswordToken = ""
	clear(a.Cookies)
	a.Cookies = nil
	a.Login = ""
	a.Logins = nil
	a.Name = ""
	a.Dsid = ""
	a.Adsid = ""
	a.HbToken = ""
	a.AccountAnch = ""
	clear(a.AvInnerKey)
	a.AvInnerKey = nil
}

// DrmKeyModel stores one FairPlay model key generation for an Apple account.
type DrmKeyModel struct {
	KeyId    uint32
	ModelKey [16]byte
}

// DrmKeyEntry stores one account's FairPlay DRM keyring entry inside AccountVault (public)
// or SessionVault (local unified pool, or legacy v1.3.1 public sessions until migrated on Acquire).
// An entry with len(Keys)==0 is an explicit deletion tombstone preventing auto-fetch.
type DrmKeyEntry struct {
	Dsid      uint64
	UserId    uint32
	Label     string
	Source    wire.DrmKeySource
	Keys      []DrmKeyModel
	UpdatedAt string
}

// Clone returns a deep copy of DrmKeyEntry's key slice.
func (e DrmKeyEntry) Clone() DrmKeyEntry {
	e.Keys = slices.Clone(e.Keys)
	return e
}

// Clear overwrites sensitive key material inside DrmKeyEntry.
func (e *DrmKeyEntry) Clear() {
	if e == nil {
		return
	}
	for i := range e.Keys {
		clear(e.Keys[i].ModelKey[:])
		e.Keys[i].KeyId = 0
	}
	e.Dsid = 0
	e.UserId = 0
	e.Label = ""
	e.Keys = nil
}

// KeyIds returns the sorted or stored FairPlay key generation IDs as int64 for wire responses.
func (e DrmKeyEntry) KeyIds() []int64 {
	out := make([]int64, len(e.Keys))
	for i, k := range e.Keys {
		out[i] = int64(k.KeyId)
	}
	return out
}

// SessionVault is the private per-browser blob encrypted under sessionKey (or local.key).
// In local mode Devices and DrmKeys serve as the persistent unified pools;
// in public mode Devices holds ephemeral pre-login devices cleared/merged on login,
// and DrmKeys is retained only to lazily migrate legacy v1.3.1 sessions on Acquire.
type SessionVault struct {
	DeviceId string
	Devices  []DeviceEntry
	Auth     *AuthState
	DrmKeys  []DrmKeyEntry
}

// ClearAuth wipes the active Apple session credentials and, in public mode,
// any legacy DrmKeys left in SessionVault so a dropped/expired session leaves no secret behind.
func (s *SessionVault) ClearAuth(public bool) {
	if s == nil {
		return
	}
	if s.Auth != nil {
		s.Auth.Clear()
		s.Auth = nil
	}
	if public {
		for i := range s.DrmKeys {
			s.DrmKeys[i].Clear()
		}
		s.DrmKeys = nil
	}
}

// Clear overwrites sensitive fields inside SessionVault.
func (s *SessionVault) Clear() {
	if s == nil {
		return
	}
	s.ClearAuth(true)
	for i := range s.Devices {
		clear(s.Devices[i].Record.Idms)
		clear(s.Devices[i].Record.Amd)
	}
	s.Devices = nil
	s.DeviceId = ""
}

// Cipher constructs an AES-256-GCM AEAD using random nonces.
func Cipher(key []byte) (cipher.AEAD, error) {
	if len(key) != KeySize {
		return nil, errors.New("invalid vault key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// RandomKey generates a fresh 32-byte symmetric key.
func RandomKey() ([]byte, error) {
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return key, nil
}

// SealInnerKey encrypts avInnerKey under avOuterKey, bound to accountAnch.
func SealInnerKey(avOuterKey []byte, accountAnch string, avInnerKey []byte) ([]byte, error) {
	if len(avInnerKey) != KeySize {
		return nil, errors.New("invalid inner key size")
	}
	box, err := Cipher(avOuterKey)
	if err != nil {
		return nil, err
	}
	aad := []byte(innerKeyAadPrefix + accountAnch)
	return box.Seal(nil, nil, avInnerKey, aad), nil
}

// OpenInnerKey decrypts avInnerKey from account_logins.sealed_av_inner_key.
func OpenInnerKey(avOuterKey []byte, accountAnch string, sealed []byte) ([]byte, error) {
	box, err := Cipher(avOuterKey)
	if err != nil {
		return nil, err
	}
	aad := []byte(innerKeyAadPrefix + accountAnch)
	raw, err := box.Open(nil, nil, sealed, aad)
	if err != nil {
		return nil, ErrKey
	}
	if len(raw) != KeySize {
		clear(raw)
		return nil, ErrKey
	}
	return raw, nil
}

func sealGob(key []byte, aad string, value any) ([]byte, error) {
	box, err := Cipher(key)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := gob.NewEncoder(&out).Encode(value); err != nil {
		return nil, err
	}
	raw := out.Bytes()
	defer clear(raw)
	if len(raw) > maxVaultBytes {
		return nil, errors.New("vault exceeds size limit")
	}
	return box.Seal(nil, nil, raw, []byte(aad)), nil
}

func openGobLimit(key []byte, aad string, sealed []byte, limit int, target any) error {
	box, err := Cipher(key)
	if err != nil {
		return err
	}
	raw, err := box.Open(nil, nil, sealed, []byte(aad))
	if err != nil {
		return ErrKey
	}
	defer clear(raw)
	if len(raw) > limit {
		return errors.New("stored vault exceeds size limit")
	}
	decoder := gob.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing vault data")
	}
	return nil
}

func openGob(key []byte, aad string, sealed []byte, target any) error {
	return openGobLimit(key, aad, sealed, maxVaultBytes, target)
}

// SealAccountVault encrypts an AccountVault under avInnerKey bound to accountAnch.
func SealAccountVault(avInnerKey []byte, accountAnch string, v AccountVault) ([]byte, error) {
	return sealGob(avInnerKey, accountAadPrefix+accountAnch, v)
}

// OpenAccountVault decrypts an AccountVault sealed for accountAnch.
func OpenAccountVault(avInnerKey []byte, accountAnch string, sealed []byte) (AccountVault, error) {
	var v AccountVault
	if err := openGob(avInnerKey, accountAadPrefix+accountAnch, sealed, &v); err != nil {
		return v, err
	}
	return v, nil
}

// SealSessionVault encrypts a SessionVault under sessionKey (or local.key) bound to sessionId.
func SealSessionVault(sessionKey []byte, sessionId string, v SessionVault) ([]byte, error) {
	return sealGob(sessionKey, sessionAadPrefix+sessionId, v)
}

// OpenSessionVault decrypts a SessionVault sealed for sessionId, accepting
// the legacy v1.3.1 GuestDevices field name for backward compatibility.
func OpenSessionVault(sessionKey []byte, sessionId string, sealed []byte) (SessionVault, error) {
	type sessionVaultWire struct {
		DeviceId     string
		Devices      []DeviceEntry
		GuestDevices []DeviceEntry
		Auth         *AuthState
		DrmKeys      []DrmKeyEntry
	}
	var w sessionVaultWire
	if err := openGob(sessionKey, sessionAadPrefix+sessionId, sealed, &w); err != nil {
		return SessionVault{}, err
	}
	v := SessionVault{
		DeviceId: w.DeviceId,
		Devices:  w.Devices,
		Auth:     w.Auth,
		DrmKeys:  w.DrmKeys,
	}
	if len(v.Devices) == 0 && len(w.GuestDevices) > 0 {
		v.Devices = w.GuestDevices
	} else {
		for i := range w.GuestDevices {
			clear(w.GuestDevices[i].Record.Idms)
			clear(w.GuestDevices[i].Record.Amd)
		}
	}
	return v, nil
}

// LoadLocalKey reads data/local.key or creates one atomically when not required.
func LoadLocalKey(dir string, required bool) ([]byte, error) {
	path := filepath.Join(dir, localKeyFilename)
	raw, err := os.ReadFile(path)
	if err == nil {
		if len(raw) != KeySize {
			clear(raw)
			return nil, errors.New("invalid local.key; saved secrets were not changed")
		}
		if err = os.Chmod(path, 0600); err != nil {
			clear(raw)
			return nil, err
		}
		return raw, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if required {
		return nil, errors.New("local.key is missing; saved secrets were not changed")
	}
	raw, err = RandomKey()
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		clear(raw)
		return nil, err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		clear(raw)
		return nil, fmt.Errorf("write local.key: %w", err)
	}
	return raw, nil
}
