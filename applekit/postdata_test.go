package applekit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"howett.net/plist"

	"github.com/hyperion-cs/appleseum/applekit/internal/testfixture"
)

type postDataRoundTripFunc func(*http.Request) (*http.Response, error)

func (f postDataRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type testPostDataStore struct{ record DeviceRecord }

func (s *testPostDataStore) Load() (DeviceRecord, error) { return s.record, nil }
func (s *testPostDataStore) Save(rec DeviceRecord) error { s.record = rec; return nil }

func TestPushTokenFormulaAndValidDeviceName(t *testing.T) {
	rec, err := NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(append([]byte("ptkn:"), rec.Uuid[:]...))
	want := strings.ToUpper(hex.EncodeToString(sum[:]))
	if got := (&installation{Uuid: rec.Uuid}).pushToken(); got != want || len(got) != 64 {
		t.Fatalf("pushToken() = %q, want %q", got, want)
	}

	if !ValidDeviceName("") || !ValidDeviceName("Мой рабочий Mac") || !ValidDeviceName(strings.Repeat("a", MaxDeviceNameRunes)) {
		t.Fatal("expected valid device names to pass")
	}
	for _, invalid := range []string{" padded", "padded ", "bad\nname", strings.Repeat("a", MaxDeviceNameRunes+1)} {
		if ValidDeviceName(invalid) {
			t.Fatalf("expected ValidDeviceName(%q) = false", invalid)
		}
	}

	profDefault := DeviceProfileOf(rec)
	if profDefault.MachineName != profDefault.DefMachineName {
		t.Fatalf("unexpected default profile: %+v", profDefault)
	}
	rec.SyncedName = "Studio Mac"
	profSynced := DeviceProfileOf(rec)
	if profSynced.MachineName != "Studio Mac" || profSynced.DefMachineName == "Studio Mac" {
		t.Fatalf("unexpected synced profile: %+v", profSynced)
	}
}

func TestReportDeviceName(t *testing.T) {
	rec, err := NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	rec.IdmsGeneration = idmsProvisioningGeneration
	rec.Idms = append([]byte("IDM1"), testfixture.Load(t).Idms.Record...)
	rec.Routing = 84_215_040
	store := &testPostDataStore{record: rec}

	t.Run("success sends deterministic push token", func(t *testing.T) {
		var body []byte
		rt := postDataRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			body, _ = io.ReadAll(r.Body)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`<plist version="1.0"><dict><key>interval</key><dict><key>liveness</key><integer>86400000</integer></dict></dict></plist>`)),
			}, nil
		})
		auth, err := NewAuthenticator(AuthenticatorOptions{Store: store, Transport: rt})
		if err != nil {
			t.Fatal(err)
		}
		name, interval, err := auth.ReportDeviceName(context.Background(), HeartbeatCredentials{Adsid: "adsid", HbToken: "hb"}, "Custom Mac")
		if err != nil || name != "Custom Mac" || interval != 86_400_000 {
			t.Fatalf("ReportDeviceName = (%q, %d, %v), want (Custom Mac, 86400000, nil)", name, interval, err)
		}
		var doc struct {
			Request map[string]any `plist:"Request"`
		}
		if _, err := plist.Unmarshal(body, &doc); err != nil {
			t.Fatal(err)
		}
		if wantPtkn := (&installation{Uuid: rec.Uuid}).pushToken(); doc.Request["ptkn"] != wantPtkn || doc.Request["dn"] != "Custom Mac" {
			t.Fatalf("unexpected request payload: %+v", doc.Request)
		}
	})

	errCases := []struct {
		name        string
		creds       HeartbeatCredentials
		body        string
		wantExpired bool
	}{
		{name: "missing creds returns ErrSessionExpired", wantExpired: true},
		{name: "401 auth failure wraps ErrSessionExpired", creds: HeartbeatCredentials{Adsid: "adsid", HbToken: "expired"}, body: "unauthorized", wantExpired: true},
		{name: "401 ec -800012 does not wrap ErrSessionExpired", creds: HeartbeatCredentials{Adsid: "adsid", HbToken: "hb"}, body: `<plist version="1.0"><dict><key>ec</key><integer>-800012</integer><key>em</key><string>Push token is invalid.</string></dict></plist>`},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			rt := postDataRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			auth, err := NewAuthenticator(AuthenticatorOptions{Store: store, Transport: rt})
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = auth.ReportDeviceName(context.Background(), tc.creds, "")
			if err == nil || errors.Is(err, ErrSessionExpired) != tc.wantExpired {
				t.Fatalf("err = %v, wantExpired=%t", err, tc.wantExpired)
			}
		})
	}
}
