// Package vault implements the unified cryptographic layer for accountVault
// and sessionVault: Argon2id login/DSID derivation and AES-256-GCM sealing.
package vault

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"golang.org/x/crypto/argon2"
)

const (
	KeySize                 = 32
	SaltSize                = 32
	PublicKdfMode           = "public"
	LocalKdfMode            = "local"
	PublicKdfMemory         = 32_768
	PublicKdfTime           = 2
	PublicKdfThreads        = 1
	PublicKdfMaxConcurrency = 2
	LocalKdfMemory          = 64
	LocalKdfTime            = 1
	LocalKdfThreads         = 1
	DomainLogin LoginDomain = "login"
	DomainDsid  LoginDomain = "dsid"
)

const (
	derivedHalfSize = 32
	derivedFullSize = 64
)

// LoginDomain separates Argon2id derivations by identifier kind.
type LoginDomain string

var publicKdfSem = make(chan struct{}, PublicKdfMaxConcurrency)

// KdfParams stores the fixed Argon2id parameters persisted in meta.
type KdfParams struct {
	Mode    string `json:"mode"`
	Time    uint32 `json:"time"`
	Memory  uint32 `json:"memory"`
	Threads uint8  `json:"threads"`
}

// DefKdfParams returns the Argon2id parameters for the given runtime mode.
func DefKdfParams(public bool) KdfParams {
	if public {
		return KdfParams{
			Mode:    PublicKdfMode,
			Time:    PublicKdfTime,
			Memory:  PublicKdfMemory,
			Threads: PublicKdfThreads,
		}
	}
	return KdfParams{
		Mode:    LocalKdfMode,
		Time:    LocalKdfTime,
		Memory:  LocalKdfMemory,
		Threads: LocalKdfThreads,
	}
}

func (p KdfParams) Validate() error {
	switch p.Mode {
	case PublicKdfMode, LocalKdfMode:
	default:
		return fmt.Errorf("invalid kdf mode: %q", p.Mode)
	}
	if p.Time == 0 || p.Memory == 0 || p.Threads == 0 {
		return errors.New("invalid kdf parameters")
	}
	return nil
}

func (p KdfParams) Marshal() ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(p)
}

func ParseKdfParams(raw []byte) (KdfParams, error) {
	var p KdfParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, err
	}
	if err := p.Validate(); err != nil {
		return p, err
	}
	return p, nil
}

// RandomSalt generates a fresh 32-byte salt for Argon2id.
func RandomSalt() ([]byte, error) {
	salt := make([]byte, SaltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return salt, nil
}

// DeriveLogin computes a 64-byte Argon2id output for domain:value and splits it
// into loginHash (stored in account_logins.hash) and avOuterKey (RAM only).
func DeriveLogin(ctx context.Context, domain LoginDomain, value string, salt []byte, params KdfParams) (loginHash, avOuterKey []byte, err error) {
	if domain != DomainLogin && domain != DomainDsid {
		return nil, nil, fmt.Errorf("invalid kdf domain: %q", domain)
	}
	if len(salt) != SaltSize {
		return nil, nil, errors.New("invalid kdf salt size")
	}
	if err := params.Validate(); err != nil {
		return nil, nil, err
	}
	if params.Mode == PublicKdfMode {
		select {
		case publicKdfSem <- struct{}{}:
			defer func() { <-publicKdfSem }()
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	input := []byte(string(domain) + ":" + value)
	defer clear(input)
	out := argon2.IDKey(input, salt, params.Time, params.Memory, params.Threads, derivedFullSize)
	defer clear(out)
	loginHash = make([]byte, derivedHalfSize)
	avOuterKey = make([]byte, derivedHalfSize)
	copy(loginHash, out[:derivedHalfSize])
	copy(avOuterKey, out[derivedHalfSize:derivedFullSize])
	return loginHash, avOuterKey, nil
}

// NormalizeLogin folds an email to lower case and a phone number to its digits,
// so every spelling of one login produces the same loginHash.
func NormalizeLogin(login string) string {
	login = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, login)
	login = strings.TrimSpace(login)
	if strings.Contains(login, "@") {
		return strings.ToLower(login)
	}
	phone := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || strings.ContainsRune("().-−", r) || r >= '‐' && r <= '―' {
			return -1
		}
		return r
	}, login)
	digits := strings.TrimPrefix(phone, "+")
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return login
	}
	// A Russian number dialed with the trunk prefix 8 is the same as +7.
	if !strings.HasPrefix(phone, "+") && len(digits) == 11 && digits[0] == '8' {
		digits = "7" + digits[1:]
	}
	return digits
}
