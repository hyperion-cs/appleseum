package applekit

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

type staticDeviceStore struct {
	rec DeviceRecord
	err error
}

func (s staticDeviceStore) Load() (DeviceRecord, error) {
	if s.err != nil {
		return DeviceRecord{}, s.err
	}
	return s.rec, nil
}

func (s staticDeviceStore) Save(DeviceRecord) error { return nil }

func TestOpenSessionDiagnosticsOmitSecrets(t *testing.T) {
	rec, err := NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	secretToken := "secret-password-token-value"
	secretDsid := "987654321"
	secretEmail := "user@example.test"
	badStorefront := "not-a-storefront"
	badUrl := "https://evil.example.test/download"
	validBag := ServiceBag{DownloadURL: "https://downloaddispatch.itunes.apple.com/WebObjects/DownloadDispatch.woa/wa/ent/download"}

	cases := []struct {
		name       string
		rec        DeviceRecord
		owner      string
		params     SessionParameters
		secrets    SessionSecrets
		wantSubstr []string
		wantAbsent []string
	}{
		{
			name:    "missing_download_url",
			rec:     rec,
			owner:   secretDsid,
			params:  SessionParameters{Storefront: DefStorefront},
			secrets: SessionSecrets{PasswordToken: secretToken},
			wantSubstr: []string{
				"open_session stage=storekit reason=invalid_params",
				"has_dsid=true",
				"has_token=true",
				"has_download_url=false",
				"download_url_valid=false",
			},
			wantAbsent: []string{secretToken, secretDsid, secretEmail},
		},
		{
			name:    "invalid_download_url_and_missing_token",
			rec:     rec,
			owner:   secretDsid,
			params:  SessionParameters{Storefront: DefStorefront, Bag: ServiceBag{DownloadURL: badUrl}},
			secrets: SessionSecrets{},
			wantSubstr: []string{
				"open_session stage=storekit reason=invalid_params",
				"has_dsid=true",
				"has_token=false",
				"has_download_url=true",
				"download_url_valid=false",
			},
			wantAbsent: []string{badUrl, secretDsid, secretEmail},
		},
		{
			name:   "invalid_cookie_url",
			rec:    rec,
			owner:  secretDsid,
			params: SessionParameters{Storefront: DefStorefront, Bag: validBag},
			secrets: SessionSecrets{
				PasswordToken: secretToken,
				Cookies:       []SessionCookie{{URL: "not-a-url", Cookie: http.Cookie{Name: "myCookie", Value: "cookie-secret"}}},
			},
			wantSubstr: []string{"open_session stage=storekit reason=invalid_cookies count=1"},
			wantAbsent: []string{"myCookie", "cookie-secret", secretToken, secretDsid},
		},
		{
			name:    "invalid_storefront",
			rec:     rec,
			owner:   secretDsid,
			params:  SessionParameters{Storefront: badStorefront, Bag: validBag},
			secrets: SessionSecrets{PasswordToken: secretToken},
			wantSubstr: []string{
				"open_session stage=configure_amd",
			},
			wantAbsent: []string{badStorefront, secretToken, secretDsid, secretEmail},
		},
		{
			name: "unsupported_device_os",
			rec: func() DeviceRecord {
				r := rec
				r.Settings.OsVersion = "14.0"
				return r
			}(),
			owner:   secretDsid,
			params:  SessionParameters{Storefront: DefStorefront, Bag: validBag},
			secrets: SessionSecrets{PasswordToken: secretToken},
			wantSubstr: []string{
				"open_session stage=load_state",
			},
			wantAbsent: []string{"14.0", secretToken, secretDsid, secretEmail},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			auth, err := NewAuthenticator(AuthenticatorOptions{Store: staticDeviceStore{rec: tc.rec}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = auth.OpenSession(Account{Email: secretEmail}, tc.owner, tc.params, tc.secrets, nil)
			if err == nil {
				t.Fatal("expected OpenSession error")
			}
			var diag interface{ Diagnostic() string }
			if !errors.As(err, &diag) {
				t.Fatalf("error %T does not implement Diagnostic()", err)
			}
			detail := diag.Diagnostic()
			if len(detail) == 0 || len(detail) > 512 {
				t.Fatalf("unexpected diagnostic length %d: %q", len(detail), detail)
			}
			for _, sub := range tc.wantSubstr {
				if !strings.Contains(detail, sub) {
					t.Errorf("diagnostic %q missing %q", detail, sub)
				}
			}
			for _, bad := range tc.wantAbsent {
				if strings.Contains(detail, bad) {
					t.Errorf("diagnostic %q leaked %q", detail, bad)
				}
			}
		})
	}
}
