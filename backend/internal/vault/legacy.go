package vault

import "github.com/hyperion-cs/appleseum/applekit"

const (
	maxLegacyDrmBytes = 65_536
)

// LegacySecrets matches the schema v12 sessions.secrets gob payload for migration.
type LegacySecrets struct {
	Password      string
	PasswordToken string
	Cookies       []applekit.SessionCookie
}

// Clear wipes sensitive fields in LegacySecrets.
func (s *LegacySecrets) Clear() {
	if s == nil {
		return
	}
	s.Password = ""
	s.PasswordToken = ""
	clear(s.Cookies)
	s.Cookies = nil
}

// LegacyDrmKeySecret matches the schema v12 drm_keys.secrets gob payload for migration.
type LegacyDrmKeySecret struct {
	Dsid uint64
	User uint32
	Keys []DrmKeyModel
}

// Clear overwrites sensitive key material inside LegacyDrmKeySecret.
func (s *LegacyDrmKeySecret) Clear() {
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

// OpenLegacySecrets decrypts a schema v12 sessions.secrets blob.
func OpenLegacySecrets(key []byte, sessionId string, sealed []byte) (LegacySecrets, error) {
	var secrets LegacySecrets
	if err := openGobLimit(key, sessionId, sealed, maxVaultBytes, &secrets); err != nil {
		return secrets, err
	}
	return secrets, nil
}

// OpenLegacyDrmKey decrypts a schema v12 drm_keys.secrets blob.
func OpenLegacyDrmKey(key []byte, sessionId, dsid string, sealed []byte) (LegacyDrmKeySecret, error) {
	var secret LegacyDrmKeySecret
	if err := openGobLimit(key, "drm_key:"+sessionId+":"+dsid, sealed, maxLegacyDrmBytes, &secret); err != nil {
		return secret, err
	}
	return secret, nil
}
