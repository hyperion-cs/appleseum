package applekit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit/internal/adi"
	"github.com/hyperion-cs/appleseum/applekit/internal/ams"
	"github.com/hyperion-cs/appleseum/applekit/internal/applebackemu"
	"github.com/hyperion-cs/appleseum/applekit/internal/configurator"
	"github.com/hyperion-cs/appleseum/applekit/internal/grandslam"
	"github.com/hyperion-cs/appleseum/applekit/internal/httpx"
	"github.com/hyperion-cs/appleseum/applekit/internal/storekit"
	"github.com/hyperion-cs/appleseum/applekit/internal/testfixture"
)

type fakeLoginFlow struct {
	uuid       [16]byte
	amd        *adi.Amd
	http       *http.Client
	t          *testing.T
	calls      []string
	password   string
	requestErr error
	needsCode  bool
	authErr    error
	verifyErr  error
}

func (f *fakeLoginFlow) AuthenticatePassword(_ context.Context, email, password string) (configurator.Authentication, error) {
	f.calls = append(f.calls, "password")
	if email != "person@example.invalid" || password != f.password {
		f.t.Fatal("password stage changed credentials")
	}
	if f.authErr != nil {
		return configurator.Authentication{}, f.authErr
	}
	if f.needsCode {
		return configurator.Authentication{Verification: &configurator.Verification{}}, nil
	}
	return configurator.Authentication{Identity: &configurator.Identity{}}, nil
}

func (f *fakeLoginFlow) RequestVerificationCode(context.Context, *configurator.Verification) error {
	f.calls = append(f.calls, "request-code")
	return f.requestErr
}

func (f *fakeLoginFlow) CompleteVerification(_ context.Context, _ *configurator.Verification, code, email, password string) (*configurator.Identity, error) {
	f.calls = append(f.calls, "verify-code")
	if code != "123456" || email != "person@example.invalid" || password != "second-password" {
		f.t.Fatal("code continuation lost credentials or concatenated password and code")
	}
	if f.verifyErr != nil {
		return nil, f.verifyErr
	}
	return &configurator.Identity{}, nil
}

func (f *fakeLoginFlow) OpenStore(context.Context, *configurator.Identity) (*storekit.Session, error) {
	f.calls = append(f.calls, "native")
	jar := f.http
	if jar == nil {
		jar = storekit.NewSessionHttpClient()
	}
	credentials := ams.NativeCredentials{AppleId: "person@example.invalid", Guid: strings.ToUpper(hex.EncodeToString(f.uuid[:6])), DirectoryServicesId: "123"}
	bag := &ams.Bag{DownloadURL: "https://downloaddispatch.itunes.apple.com/WebObjects/DownloadDispatch.woa/wa/ent/download"}
	session, err := storekit.SessionFromNative(jar, credentials, ams.NativeSession{PasswordToken: "synthetic-token", DirectoryServicesId: "123", Storefront: "143517-2,34"}, bag)
	if err != nil {
		return nil, err
	}
	return session, session.ConfigureAmd(&ams.AmdController{Provider: f.amd, Bag: *bag}, ams.RequestContext{Actor: ams.Configurator, Storefront: "143517", Language: "en-us"})
}

func testAuthenticator(t *testing.T, flow *fakeLoginFlow) *Authenticator {
	t.Helper()
	a, err := NewAuthenticator(AuthenticatorOptions{StatePath: filepath.Join(t.TempDir(), "apple-device.json")})
	if err != nil {
		t.Fatal(err)
	}

	a.newFlow = func(_ context.Context, client *http.Client) (loginFlow, error) {
		flow.uuid = a.state.Uuid
		flow.http = client
		var err error
		flow.amd, err = adi.NewAmd(flow.uuid)
		a.amd = flow.amd
		return flow, err
	}

	return a
}

func TestAuthenticatorResumesSameFlowAndPersistsModernSession(t *testing.T) {
	flow := &fakeLoginFlow{t: t, password: "first-password", needsCode: true}
	a := testAuthenticator(t, flow)
	if _, err := a.SignIn(context.Background(), "person@example.invalid", "first-password", ""); !errors.Is(err, ErrTwoFactorRequired) {
		t.Fatal(err)
	}
	if a.pending == nil || !a.VerificationPending() {
		t.Fatal("verified 2FA continuation not retained")
	}
	client, err := a.SignIn(context.Background(), "person@example.invalid", "second-password", "123456")
	if err != nil {
		t.Fatal(err)
	}
	if a.VerificationPending() || a.pending != nil || !reflect.DeepEqual(flow.calls, []string{"password", "request-code", "verify-code", "native"}) {
		t.Fatal(flow.calls)
	}
	secrets, err := client.SessionSecrets()
	if err != nil {
		t.Fatal(err)
	}
	if len(a.state.Amd) == 0 {
		t.Fatal("modern AMD context lost")
	}
	restored, err := a.OpenSession(client.Account(), client.OwnerId(), client.SessionParameters(), secrets, client.HttpClient())
	if err != nil || restored.OwnerId() != "123" {
		t.Fatal(err)
	}
	state, err := os.ReadFile(a.options.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"first-password", "second-password", "123456", "synthetic-token"} {
		if strings.Contains(string(state), secret) {
			t.Fatal("login secret persisted in device state")
		}
	}
}

func TestAuthenticatorRejectsUnboundExpiredAndReplayedCode(t *testing.T) {
	for _, mode := range []string{"missing", "wrong-account", "expired", "replayed"} {
		t.Run(mode, func(t *testing.T) {
			flow := &fakeLoginFlow{t: t, password: "first-password", needsCode: true}
			a := testAuthenticator(t, flow)
			at := time.Date(2_026, 11, 2, 15, 0, 0, 0, time.UTC)

			a.now = func() time.Time { return at }

			if mode != "missing" {
				if _, err := a.SignIn(context.Background(), "person@example.invalid", "first-password", ""); !errors.Is(err, ErrTwoFactorRequired) {
					t.Fatal(err)
				}
			}
			email := "person@example.invalid"
			if mode == "wrong-account" {
				email = "other@example.invalid"
			}
			if mode == "expired" {
				at = at.Add(11 * time.Minute)
			}
			if mode == "replayed" {
				if _, err := a.SignIn(context.Background(), email, "second-password", "123456"); err != nil {
					t.Fatal(err)
				}
			}
			before := len(flow.calls)
			if _, err := a.SignIn(context.Background(), email, "second-password", "123456"); !errors.Is(err, ErrVerificationExpired) {
				t.Fatal(err)
			}
			if len(flow.calls) != before || a.pending != nil {
				t.Fatal("unbound code sent to Apple")
			}
		})
	}
}

func TestAuthenticatorReturns2FaOnlyAfterSuccessfulRequest(t *testing.T) {
	cause := errors.New("synthetic code delivery rejection")
	flow := &fakeLoginFlow{t: t, password: "password", needsCode: true, requestErr: cause}
	a := testAuthenticator(t, flow)
	_, err := a.SignIn(context.Background(), "person@example.invalid", "password", "")
	if !errors.Is(err, cause) || errors.Is(err, ErrTwoFactorRequired) || a.pending != nil {
		t.Fatal(err)
	}
	var diagnostic *LoginError
	if !errors.As(err, &diagnostic) || diagnostic.Stage != "verification_request" {
		t.Fatal(err)
	}
}

func TestAuthenticatorRetainsPending2FaWhenCodeDeliveryUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name         string
		code         int64
		serverStatus int64
		wantErr      error
		forbidErr    error
		wantClass    LoginFailure
		wantReason   string
	}{
		{"unavailable-28248", -28_248, 500, ErrVerificationCodeUnavailable, ErrVerificationCodeLimit, LoginVerificationCodeUnavailable, "verification_code_unavailable"},
		{"too-many-codes-21666001", -21_666_001, 423, ErrVerificationCodeLimit, ErrVerificationCodeUnavailable, LoginVerificationCodeLimit, "verification_code_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause := &configurator.StageError{
				Stage: "verification_request",
				Cause: &grandslam.StatusError{HttpStatus: 200, Status: grandslam.Status{Code: tc.code, ServerStatus: tc.serverStatus}},
			}
			flow := &fakeLoginFlow{t: t, password: "first-password", needsCode: true, requestErr: cause}
			a := testAuthenticator(t, flow)
			_, err := a.SignIn(context.Background(), "person@example.invalid", "first-password", "")
			if !errors.Is(err, tc.wantErr) || errors.Is(err, tc.forbidErr) || errors.Is(err, ErrTwoFactorRequired) {
				t.Fatalf("unexpected error: %v", err)
			}
			if ClassifyLoginError(err) != tc.wantClass || !a.VerificationPending() {
				t.Fatalf("expected %v and pending verification; got class=%v pending=%v", tc.wantClass, ClassifyLoginError(err), a.VerificationPending())
			}
			var diagnostic *LoginError
			if !errors.As(err, &diagnostic) || diagnostic.Stage != "verification_request" || diagnostic.Reason != tc.wantReason {
				t.Fatalf("unexpected diagnostic: %v", diagnostic)
			}
			if _, err := a.SignIn(context.Background(), "person@example.invalid", "second-password", "123456"); err != nil {
				t.Fatalf("offline code completion failed: %v", err)
			}
			if a.VerificationPending() || !reflect.DeepEqual(flow.calls, []string{"password", "request-code", "verify-code", "native"}) {
				t.Fatalf("unexpected state/calls: pending=%v calls=%v", a.VerificationPending(), flow.calls)
			}
		})
	}
}

func TestAuthenticatorDropsPending2FaOnOtherDeliveryStatusError(t *testing.T) {
	cause := &configurator.StageError{
		Stage: "verification_request",
		Cause: &grandslam.StatusError{HttpStatus: 200, Status: grandslam.Status{Code: -99_999, ServerStatus: 500}},
	}
	flow := &fakeLoginFlow{t: t, password: "first-password", needsCode: true, requestErr: cause}
	a := testAuthenticator(t, flow)
	_, err := a.SignIn(context.Background(), "person@example.invalid", "first-password", "")
	if errors.Is(err, ErrTwoFactorRequired) || errors.Is(err, ErrVerificationCodeUnavailable) {
		t.Fatalf("unexpected error: %v", err)
	}
	if ClassifyLoginError(err) != LoginResponseUnexpected || a.VerificationPending() {
		t.Fatalf("expected LoginResponseUnexpected and no pending verification; got class=%v pending=%v", ClassifyLoginError(err), a.VerificationPending())
	}
}

func TestAuthenticatorCancellationDoesNotCreateDevice(t *testing.T) {
	flow := &fakeLoginFlow{t: t}
	a := testAuthenticator(t, flow)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.SignIn(ctx, "person@example.invalid", "password", ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(flow.calls) != 0 {
		t.Fatal("canceled login reached flow")
	}
	if _, err := os.Stat(a.options.StatePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("canceled login created state")
	}
}

func TestInstallationIdentitySurvivesRestartAndRejectsCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "device.json")
	first, err := loadInstallation(fileDeviceStore(path), DefDeviceSettings())
	if err != nil {
		t.Fatal(err)
	}
	second, err := loadInstallation(fileDeviceStore(path), DefDeviceSettings())
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatal("installation changed on restart", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal("device state is not private", err)
	}
	if err = os.WriteFile(path, []byte(`{"Version":99}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = loadInstallation(fileDeviceStore(path), DefDeviceSettings()); err == nil {
		t.Fatal("corrupt state silently replaced")
	}
}

func TestDeviceChangesDiscardVerificationOnlyAfterSaving(t *testing.T) {
	for _, reset := range []bool{false, true} {
		flow := &fakeLoginFlow{t: t, password: "first-password", needsCode: true}
		a := testAuthenticator(t, flow)
		if _, err := a.SignIn(context.Background(), "person@example.invalid", "first-password", ""); !errors.Is(err, ErrTwoFactorRequired) {
			t.Fatal(err)
		}
		flow.verifyErr = &configurator.StageError{Stage: "verification", Cause: &grandslam.StatusError{Status: grandslam.Status{Code: -21_669}}}
		if _, err := a.SignIn(context.Background(), "person@example.invalid", "second-password", "123456"); !errors.Is(err, ErrVerificationCodeRejected) || !a.VerificationPending() {
			t.Fatal("rejected code did not preserve the pending flow", err)
		}
		settings := DefDeviceSettings()
		invalid := settings
		invalid.TimeZone = "Invalid/Zone"
		if _, err := a.SetDeviceSettings(invalid); err == nil || !a.VerificationPending() {
			t.Fatal("invalid settings discarded verification")
		}
		store := a.options.Store
		a.options.Store = fileDeviceStore(t.TempDir())
		if _, err := a.SetDeviceSettings(settings); err == nil || !a.VerificationPending() {
			t.Fatal("failed save discarded verification")
		}
		a.options.Store = store
		var err error
		if reset {
			_, err = a.ResetDevice()
		} else {
			settings.TimeZone = "Etc/GMT+1"
			_, err = a.SetDeviceSettings(settings)
		}
		if err != nil || a.VerificationPending() {
			t.Fatal("device update retained verification", err)
		}
		if _, err := a.SignIn(context.Background(), "person@example.invalid", "second-password", "123456"); !errors.Is(err, ErrVerificationExpired) {
			t.Fatal("old code continued after changing device settings", err)
		}
		if !reflect.DeepEqual(flow.calls, []string{"password", "request-code", "verify-code"}) {
			t.Fatal("changing device settings sent an authentication request", flow.calls)
		}
	}
}

func TestAuthenticatorRejectsPasswordWithoutRequesting2Fa(t *testing.T) {
	cause := &grandslam.StatusError{HttpStatus: 200, Status: grandslam.Status{Code: -22_406}}
	flow := &fakeLoginFlow{t: t, password: "wrong-password", authErr: &configurator.StageError{Stage: "grandslam", Cause: cause}}
	a := testAuthenticator(t, flow)
	_, err := a.SignIn(context.Background(), "person@example.invalid", "wrong-password", "")
	if !errors.Is(err, ErrPasswordRejected) || !errors.Is(err, ErrCredentialsRejected) || errors.Is(err, ErrTwoFactorRequired) || a.pending != nil || !reflect.DeepEqual(flow.calls, []string{"password"}) {
		t.Fatal("bad credentials prompted for 2FA", err, flow.calls)
	}
	var diagnostic *LoginError
	if !errors.As(err, &diagnostic) || diagnostic.Reason != "password_rejected" {
		t.Fatal(err)
	}
}

func TestAuthenticatorRejectedCodeRetriesWithoutNewPasswordExchange(t *testing.T) {
	cause := &grandslam.StatusError{HttpStatus: 200, Status: grandslam.Status{Code: -21_669}}
	flow := &fakeLoginFlow{t: t, password: "first-password", needsCode: true, verifyErr: &configurator.StageError{Stage: "verification", Cause: cause}}
	a := testAuthenticator(t, flow)
	if _, err := a.SignIn(context.Background(), "person@example.invalid", "first-password", ""); !errors.Is(err, ErrTwoFactorRequired) {
		t.Fatal(err)
	}
	if _, err := a.SignIn(context.Background(), "person@example.invalid", "second-password", "123456"); !errors.Is(err, ErrVerificationCodeRejected) {
		t.Fatal(err)
	}
	if a.pending == nil {
		t.Fatal("rejected code discarded verified password stage")
	}
	flow.verifyErr = nil
	if _, err := a.SignIn(context.Background(), "person@example.invalid", "second-password", "123456"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(flow.calls, []string{"password", "request-code", "verify-code", "verify-code", "native"}) {
		t.Fatal("code retry resent password or requested another code", flow.calls)
	}
}

func TestDefaultStatePathPreservesLegacyIdentity(t *testing.T) {
	for _, scenario := range []string{"fresh", "legacy", "existing", "invalid", "blocked"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "applekit", "apple-device.json")
			legacy := filepath.Join(dir, "ipa_offline", "apple-device.json")
			state, err := newInstallation()
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if scenario != "fresh" {
				if err := fileDeviceStore(legacy).saveRaw(raw); err != nil {
					t.Fatal(err)
				}
			}
			switch scenario {
			case "existing":
				state.Uuid[0] ^= 1
				other, _ := json.Marshal(state)
				if err := fileDeviceStore(path).saveRaw(other); err != nil {
					t.Fatal(err)
				}
				raw = other
			case "invalid":
				if err := os.WriteFile(legacy, []byte("invalid"), 0600); err != nil {
					t.Fatal(err)
				}
			case "blocked":
				if err := os.WriteFile(filepath.Dir(path), []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := defStatePath(dir)
			if scenario == "invalid" || scenario == "blocked" {
				if err == nil {
					t.Fatal("invalid or unwritable state was accepted")
				}
				if _, err := os.Stat(legacy); err != nil {
					t.Fatal("original identity was removed on failure", err)
				}
				return
			}
			if err != nil || got != path {
				t.Fatal(got, err)
			}
			if scenario == "fresh" {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("path lookup created an identity", err)
				}
				return
			}
			saved, err := os.ReadFile(path)
			if err != nil || string(saved) != string(raw) {
				t.Fatal("stored identity changed during migration", err)
			}
			if scenario == "legacy" {
				if _, err := os.Stat(legacy); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("legacy record remains after successful migration", err)
				}
			}
		})
	}
}

type recordingDeviceStore struct {
	has    bool
	record DeviceRecord
	saves  []DeviceRecord
}

func (s *recordingDeviceStore) Load() (DeviceRecord, error) {
	if !s.has {
		return DeviceRecord{}, os.ErrNotExist
	}
	rec := s.record
	rec.Idms = bytes.Clone(rec.Idms)
	rec.Amd = bytes.Clone(rec.Amd)
	return rec, nil
}

func (s *recordingDeviceStore) Save(rec DeviceRecord) error {
	cp := rec
	cp.Idms = bytes.Clone(cp.Idms)
	cp.Amd = bytes.Clone(cp.Amd)
	s.record = cp
	s.has = true
	s.saves = append(s.saves, cp)
	return nil
}

func syntheticProvisionedIdms(t *testing.T, fixture testfixture.Device, tag byte) []byte {
	t.Helper()
	out := make([]byte, 0, 4+len(fixture.Idms.Record))
	out = append(out, "IDM1"...)
	out = append(out, fixture.Idms.Record...)
	out[len(out)-1] ^= tag
	return out
}

func newInitialProvisioningTestAuth(t *testing.T, store *recordingDeviceStore, fixture testfixture.Device, authErrs []error, needsCode bool) (*Authenticator, *int, *[]time.Duration) {
	t.Helper()
	a, err := NewAuthenticator(AuthenticatorOptions{Store: store})
	if err != nil {
		t.Fatal(err)
	}
	var flowCalls int
	var slept []time.Duration
	a.sleep = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}
	a.newFlow = func(_ context.Context, client *http.Client) (loginFlow, error) {
		flowCalls++
		attempt := flowCalls
		if len(a.state.Idms) == 0 {
			a.state.Idms = syntheticProvisionedIdms(t, fixture, byte(attempt))
			a.state.IdmsGeneration = idmsProvisioningGeneration
			a.state.Routing = uint64(1_000 + attempt)
		}
		var stepErr error
		if attempt-1 < len(authErrs) {
			stepErr = authErrs[attempt-1]
		}
		amd, err := adi.NewAmd(a.state.Uuid)
		if err != nil {
			return nil, err
		}
		a.amd = amd
		return &fakeLoginFlow{
			t:         t,
			uuid:      a.state.Uuid,
			amd:       amd,
			http:      client,
			password:  "pw",
			needsCode: needsCode,
			authErr:   stepErr,
		}, nil
	}
	return a, &flowCalls, &slept
}

func TestAuthenticatorInitialProvisioningRetriesAndSavesOnlyAcceptedIdms(t *testing.T) {
	fixture := testfixture.Load(t)
	reject := &configurator.StageError{
		Stage: "grandslam",
		Cause: &grandslam.StatusError{HttpStatus: 200, Status: grandslam.Status{Code: -29_004, ServerStatus: 433}},
	}

	t.Run("succeeds on third attempt", func(t *testing.T) {
		store := &recordingDeviceStore{}
		a, flowCalls, slept := newInitialProvisioningTestAuth(t, store, fixture, []error{reject, reject}, true)
		_, err := a.SignIn(context.Background(), "person@example.invalid", "pw", "")
		if !errors.Is(err, ErrTwoFactorRequired) {
			t.Fatalf("expected ErrTwoFactorRequired, got %v", err)
		}
		if *flowCalls != 3 {
			t.Fatalf("flowCalls = %d, want 3", *flowCalls)
		}
		if len(*slept) != 2 {
			t.Fatalf("len(slept) = %d, want 2 (%v)", len(*slept), *slept)
		}
		for _, d := range *slept {
			if d < initialProvisioningRetryMin || d > initialProvisioningRetryMax {
				t.Fatalf("retry delay %v outside [%v, %v]", d, initialProvisioningRetryMin, initialProvisioningRetryMax)
			}
		}
		wantIdms := syntheticProvisionedIdms(t, fixture, 3)
		if !bytes.Equal(store.record.Idms, wantIdms) || store.record.IdmsGeneration != idmsProvisioningGeneration || store.record.Routing != 1_003 {
			t.Fatalf("unexpected persisted Idms: gen=%d routing=%d equal=%v", store.record.IdmsGeneration, store.record.Routing, bytes.Equal(store.record.Idms, wantIdms))
		}
		for i, s := range store.saves {
			if len(s.Idms) > 0 && !bytes.Equal(s.Idms, wantIdms) {
				t.Fatalf("save[%d] persisted rejected Idms", i)
			}
		}
	})

	t.Run("exhausts max attempts without persisting rejected Idms", func(t *testing.T) {
		store := &recordingDeviceStore{}
		errs := make([]error, maxInitialProvisioningAttempts)
		for i := range errs {
			errs[i] = reject
		}
		a, flowCalls, slept := newInitialProvisioningTestAuth(t, store, fixture, errs, false)
		_, err := a.SignIn(context.Background(), "person@example.invalid", "pw", "")
		if ClassifyLoginError(err) != LoginDeviceRejected {
			t.Fatalf("expected LoginDeviceRejected, got %v (class=%v)", err, ClassifyLoginError(err))
		}
		if *flowCalls != maxInitialProvisioningAttempts {
			t.Fatalf("flowCalls = %d, want %d", *flowCalls, maxInitialProvisioningAttempts)
		}
		if len(*slept) != maxInitialProvisioningAttempts-1 {
			t.Fatalf("len(slept) = %d, want %d (%v)", len(*slept), maxInitialProvisioningAttempts-1, *slept)
		}
		for _, d := range *slept {
			if d < initialProvisioningRetryMin || d > initialProvisioningRetryMax {
				t.Fatalf("retry delay %v outside [%v, %v]", d, initialProvisioningRetryMin, initialProvisioningRetryMax)
			}
		}
		if len(a.state.Idms) != 0 || a.state.IdmsGeneration != 0 || a.state.Routing != 0 {
			t.Fatalf("rejected Idms remained in memory: len=%d gen=%d routing=%d", len(a.state.Idms), a.state.IdmsGeneration, a.state.Routing)
		}
		if len(store.record.Idms) != 0 || store.record.IdmsGeneration != 0 || store.record.Routing != 0 {
			t.Fatalf("rejected Idms persisted: len=%d gen=%d routing=%d", len(store.record.Idms), store.record.IdmsGeneration, store.record.Routing)
		}
	})

	t.Run("already provisioned device does not retry", func(t *testing.T) {
		existingIdms := syntheticProvisionedIdms(t, fixture, 99)
		store := &recordingDeviceStore{
			has: true,
			record: DeviceRecord{
				Uuid:           fixture.Uuid,
				LocalUser:      strings.Repeat("A", 64),
				IdmsGeneration: idmsProvisioningGeneration,
				Idms:           existingIdms,
				Routing:        7_777,
				Settings:       DefDeviceSettings(),
			},
		}
		a, flowCalls, _ := newInitialProvisioningTestAuth(t, store, fixture, []error{reject}, false)
		_, err := a.SignIn(context.Background(), "person@example.invalid", "pw", "")
		if ClassifyLoginError(err) != LoginDeviceRejected {
			t.Fatalf("expected LoginDeviceRejected, got %v", err)
		}
		if *flowCalls != 1 {
			t.Fatalf("flowCalls = %d, want 1", *flowCalls)
		}
		if !bytes.Equal(a.state.Idms, existingIdms) || a.state.Routing != 7_777 {
			t.Fatalf("existing Idms modified in memory")
		}
		if !bytes.Equal(store.record.Idms, existingIdms) || store.record.Routing != 7_777 {
			t.Fatalf("existing Idms modified in store")
		}
	})

	t.Run("password and credential rejections persist accepted Idms without retry", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code int64
		}{
			{"password_rejected", -22_406},
			{"credentials_rejected", -20_101},
			{"account_locked", -20_209},
		} {
			t.Run(tc.name, func(t *testing.T) {
				store := &recordingDeviceStore{}
				authErr := &configurator.StageError{
					Stage: "grandslam",
					Cause: &grandslam.StatusError{HttpStatus: 200, Status: grandslam.Status{Code: tc.code}},
				}
				a, flowCalls, _ := newInitialProvisioningTestAuth(t, store, fixture, []error{authErr}, false)
				_, err := a.SignIn(context.Background(), "person@example.invalid", "pw", "")
				if err == nil {
					t.Fatal("expected error")
				}
				if tc.code == -20_209 && (!errors.Is(err, ErrAccountLocked) || ClassifyLoginError(err) != LoginAccountLocked) {
					t.Fatalf("expected LoginAccountLocked / ErrAccountLocked, got %v (class=%v)", err, ClassifyLoginError(err))
				}
				if *flowCalls != 1 {
					t.Fatalf("flowCalls = %d, want 1", *flowCalls)
				}
				wantIdms := syntheticProvisionedIdms(t, fixture, 1)
				if !bytes.Equal(store.record.Idms, wantIdms) || store.record.IdmsGeneration != idmsProvisioningGeneration || store.record.Routing != 1_001 {
					t.Fatalf("accepted Idms was not persisted on %s", tc.name)
				}
			})
		}
	})

	t.Run("hsc 434 and transport errors clear fresh Idms without retry", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{
				name: "hsc_434",
				err: &configurator.StageError{
					Stage: "grandslam",
					Cause: &grandslam.StatusError{HttpStatus: 200, Status: grandslam.Status{Code: -22_421, ServerStatus: 434, DeviceData: "AAAA"}},
				},
			},
			{
				name: "transport_error",
				err:  errors.New("network reset"),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				store := &recordingDeviceStore{}
				a, flowCalls, _ := newInitialProvisioningTestAuth(t, store, fixture, []error{tc.err}, false)
				_, err := a.SignIn(context.Background(), "person@example.invalid", "pw", "")
				if err == nil {
					t.Fatal("expected error")
				}
				if *flowCalls != 1 {
					t.Fatalf("flowCalls = %d, want 1", *flowCalls)
				}
				if len(a.state.Idms) != 0 || a.state.IdmsGeneration != 0 || a.state.Routing != 0 {
					t.Fatalf("unverified Idms remained in memory for %s", tc.name)
				}
				if len(store.record.Idms) != 0 || store.record.IdmsGeneration != 0 || store.record.Routing != 0 {
					t.Fatalf("unverified Idms persisted for %s", tc.name)
				}
			})
		}
	})

	t.Run("closes idle connections before each unprovisioned attempt only", func(t *testing.T) {
		spy := &closeIdleSpyTransport{}
		store := &recordingDeviceStore{}
		a, flowCalls, _ := newInitialProvisioningTestAuth(t, store, fixture, []error{reject, reject}, true)
		a.transport = spy
		if _, err := a.SignIn(context.Background(), "person@example.invalid", "pw", ""); !errors.Is(err, ErrTwoFactorRequired) {
			t.Fatalf("expected ErrTwoFactorRequired, got %v", err)
		}
		if *flowCalls != 3 || spy.closed != 3 {
			t.Fatalf("unprovisioned retry: flowCalls=%d closed=%d, want 3/3", *flowCalls, spy.closed)
		}

		spy2 := &closeIdleSpyTransport{}
		store2 := &recordingDeviceStore{
			has: true,
			record: DeviceRecord{
				Uuid:           fixture.Uuid,
				LocalUser:      strings.Repeat("A", 64),
				IdmsGeneration: idmsProvisioningGeneration,
				Idms:           syntheticProvisionedIdms(t, fixture, 42),
				Routing:        5_555,
				Settings:       DefDeviceSettings(),
			},
		}
		a2, flowCalls2, _ := newInitialProvisioningTestAuth(t, store2, fixture, []error{reject}, false)
		a2.transport = spy2
		_, _ = a2.SignIn(context.Background(), "person@example.invalid", "pw", "")
		if *flowCalls2 != 1 || spy2.closed != 0 {
			t.Fatalf("provisioned attempt: flowCalls=%d closed=%d, want 1/0", *flowCalls2, spy2.closed)
		}
	})

	t.Run("retries transient 503 during provisioning with backoff and honors cancel", func(t *testing.T) {
		store := &recordingDeviceStore{}
		a, err := NewAuthenticator(AuthenticatorOptions{Store: store})
		if err != nil {
			t.Fatal(err)
		}
		spy := &closeIdleSpyTransport{}
		a.transport = spy
		var slept []time.Duration
		a.sleep = func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			return nil
		}
		var calls int
		a.newFlow = func(_ context.Context, client *http.Client) (loginFlow, error) {
			calls++
			if calls == 1 {
				return nil, storekit.NewLoginError("idms_provisioning", &httpx.HttpError{StatusCode: http.StatusServiceUnavailable})
			}
			a.state.Idms = syntheticProvisionedIdms(t, fixture, 2)
			a.state.IdmsGeneration = idmsProvisioningGeneration
			a.state.Routing = 2_002
			amd, err := adi.NewAmd(a.state.Uuid)
			if err != nil {
				return nil, err
			}
			a.amd = amd
			return &fakeLoginFlow{t: t, uuid: a.state.Uuid, amd: amd, http: client, password: "pw", needsCode: true}, nil
		}
		if _, err := a.SignIn(context.Background(), "person@example.invalid", "pw", ""); !errors.Is(err, ErrTwoFactorRequired) {
			t.Fatalf("expected ErrTwoFactorRequired after 503 retry, got %v", err)
		}
		if calls != 2 || spy.closed != 2 || len(slept) != 1 || slept[0] < initialProvisioning503Min || slept[0] > initialProvisioning503Max {
			t.Fatalf("unexpected retry state: calls=%d closed=%d slept=%v (want [%v, %v])", calls, spy.closed, slept, initialProvisioning503Min, initialProvisioning503Max)
		}

		// Canceled sleep during -29004 retry stops immediately.
		cancelRejectStore := &recordingDeviceStore{}
		aCancelReject, cancelRejectCalls, _ := newInitialProvisioningTestAuth(t, cancelRejectStore, fixture, []error{reject, reject}, false)
		aCancelReject.sleep = func(_ context.Context, _ time.Duration) error {
			return context.Canceled
		}
		if _, err := aCancelReject.SignIn(context.Background(), "person@example.invalid", "pw", ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled during -29004 retry sleep, got %v", err)
		}
		if *cancelRejectCalls != 1 {
			t.Fatalf("cancelRejectCalls = %d, want 1", *cancelRejectCalls)
		}

		// Canceled sleep stops retrying immediately.
		cancelStore := &recordingDeviceStore{}
		aCancel, err := NewAuthenticator(AuthenticatorOptions{Store: cancelStore})
		if err != nil {
			t.Fatal(err)
		}
		aCancel.sleep = func(_ context.Context, _ time.Duration) error {
			return context.Canceled
		}
		cancelCalls := 0
		aCancel.newFlow = func(context.Context, *http.Client) (loginFlow, error) {
			cancelCalls++
			return nil, storekit.NewLoginError("idms_provisioning", &httpx.HttpError{StatusCode: http.StatusServiceUnavailable})
		}
		if _, err := aCancel.SignIn(context.Background(), "person@example.invalid", "pw", ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if cancelCalls != 1 {
			t.Fatalf("cancelCalls = %d, want 1", cancelCalls)
		}
	})
	t.Run("synchronizeDevice persists only when already provisioned", func(t *testing.T) {
		sim := make([]byte, 32)
		binary.BigEndian.PutUint32(sim, 4)
		binary.BigEndian.PutUint32(sim[8:], 1)
		challenge := &grandslam.StatusError{Status: grandslam.Status{Code: -22_421, ServerStatus: 434, DeviceTarget: "native", DeviceData: base64.StdEncoding.EncodeToString(sim)}}
		for _, wasProvisioned := range []bool{false, true} {
			store := &recordingDeviceStore{}
			a, err := NewAuthenticator(AuthenticatorOptions{Store: store})
			if err != nil {
				t.Fatal(err)
			}
			a.state = &installation{Version: 1, Uuid: fixture.Uuid, LocalUser: fixture.LocalUser, Idms: append([]byte("IDM1"), fixture.Idms.Record...), IdmsGeneration: idmsProvisioningGeneration, Routing: 7}
			backend := applebackemu.NewTest(t, applebackemu.InMemory, applebackemu.Step{
				Method:   http.MethodPost,
				Url:      "https://gsa.apple.com/grandslam/MidService/syncMachine",
				Response: sdkReply(t, map[string]any{"Response": map[string]any{"Status": map[string]any{"ec": 0}, "X-Apple-I-MD-RINFO": 99}}),
			})
			client := storekit.NewSessionHttpClientWithTransport(backend.Client().Transport)
			if err := a.synchronizeDevice(context.Background(), client, challenge, wasProvisioned); err != nil {
				t.Fatalf("synchronizeDevice(wasProvisioned=%t): %v", wasProvisioned, err)
			}
			if a.state.Routing != 99 {
				t.Fatalf("routing = %d, want 99", a.state.Routing)
			}
			wantSaves := 0
			if wasProvisioned {
				wantSaves = 1
			}
			if len(store.saves) != wantSaves {
				t.Fatalf("wasProvisioned=%t: saves=%d, want %d", wasProvisioned, len(store.saves), wantSaves)
			}
		}
	})
}

func TestAuthenticatorReprovisionsStaleIdmsOn22410(t *testing.T) {
	fixture := testfixture.Load(t)
	oldIdms := append([]byte("IDM1"), fixture.Idms.Record...)
	reject22410 := &configurator.StageError{
		Stage: "grandslam",
		Cause: &grandslam.StatusError{HttpStatus: 200, Status: grandslam.Status{Code: -22_410, ServerStatus: 200}},
	}
	reject29004 := &configurator.StageError{
		Stage: "grandslam",
		Cause: &grandslam.StatusError{HttpStatus: 200, Status: grandslam.Status{Code: -29_004, ServerStatus: 433}},
	}
	preprovisionedStore := func() *recordingDeviceStore {
		return &recordingDeviceStore{
			has: true,
			record: DeviceRecord{
				Uuid:           fixture.Uuid,
				LocalUser:      strings.Repeat("A", 64),
				IdmsGeneration: idmsProvisioningGeneration,
				Idms:           bytes.Clone(oldIdms),
				Routing:        7,
				Settings:       DefDeviceSettings(),
			},
		}
	}

	t.Run("reprovisions once and persists new Idms", func(t *testing.T) {
		store := preprovisionedStore()
		a, flowCalls, slept := newInitialProvisioningTestAuth(t, store, fixture, []error{reject22410}, true)
		_, err := a.SignIn(context.Background(), "person@example.invalid", "pw", "")
		if !errors.Is(err, ErrTwoFactorRequired) {
			t.Fatalf("expected ErrTwoFactorRequired, got %v", err)
		}
		if *flowCalls != 2 || len(*slept) != 0 {
			t.Fatalf("flowCalls=%d slept=%d, want 2 and 0", *flowCalls, len(*slept))
		}
		wantIdms := syntheticProvisionedIdms(t, fixture, 2)
		if len(store.saves) != 1 || !bytes.Equal(store.record.Idms, wantIdms) || store.record.IdmsGeneration != idmsProvisioningGeneration || store.record.Routing != 1_002 {
			t.Fatalf("unexpected persisted Idms: saves=%d gen=%d routing=%d equal=%v", len(store.saves), store.record.IdmsGeneration, store.record.Routing, bytes.Equal(store.record.Idms, wantIdms))
		}
	})

	t.Run("does not loop on repeated 22410 and leaves stale Idms cleared", func(t *testing.T) {
		store := preprovisionedStore()
		a, flowCalls, _ := newInitialProvisioningTestAuth(t, store, fixture, []error{reject22410, reject22410, reject22410, reject22410, reject22410}, false)
		_, err := a.SignIn(context.Background(), "person@example.invalid", "pw", "")
		var diagnostic *LoginError
		if !errors.As(err, &diagnostic) || diagnostic.Failure != "-22410" || ClassifyLoginError(err) != LoginSignInNotCompleted {
			t.Fatalf("expected LoginSignInNotCompleted -22410, got %v (class=%v)", err, ClassifyLoginError(err))
		}
		if *flowCalls != 2 || len(store.saves) != 0 {
			t.Fatalf("flowCalls=%d saves=%d, want 2 and 0", *flowCalls, len(store.saves))
		}
		if len(a.state.Idms) != 0 || a.state.IdmsGeneration != 0 {
			t.Fatalf("stale Idms not cleared: len=%d gen=%d", len(a.state.Idms), a.state.IdmsGeneration)
		}
	})

	t.Run("allows standard 29004 retries during reprovisioning", func(t *testing.T) {
		store := preprovisionedStore()
		a, flowCalls, slept := newInitialProvisioningTestAuth(t, store, fixture, []error{reject22410, reject29004}, true)
		_, err := a.SignIn(context.Background(), "person@example.invalid", "pw", "")
		if !errors.Is(err, ErrTwoFactorRequired) {
			t.Fatalf("expected ErrTwoFactorRequired, got %v", err)
		}
		if *flowCalls != 3 || len(*slept) != 1 {
			t.Fatalf("flowCalls=%d slept=%d, want 3 and 1", *flowCalls, len(*slept))
		}
		wantIdms := syntheticProvisionedIdms(t, fixture, 3)
		if !bytes.Equal(store.record.Idms, wantIdms) || store.record.Routing != 1_003 {
			t.Fatalf("unexpected persisted Idms: routing=%d equal=%v", store.record.Routing, bytes.Equal(store.record.Idms, wantIdms))
		}
	})

	t.Run("fresh unprovisioned device does not retry on 22410", func(t *testing.T) {
		store := &recordingDeviceStore{}
		a, flowCalls, _ := newInitialProvisioningTestAuth(t, store, fixture, []error{reject22410, reject22410, reject22410}, false)
		_, err := a.SignIn(context.Background(), "person@example.invalid", "pw", "")
		var diagnostic *LoginError
		if !errors.As(err, &diagnostic) || diagnostic.Failure != "-22410" || ClassifyLoginError(err) != LoginSignInNotCompleted {
			t.Fatalf("expected LoginSignInNotCompleted -22410, got %v (class=%v)", err, ClassifyLoginError(err))
		}
		if *flowCalls != 1 || len(store.record.Idms) != 0 || len(a.state.Idms) != 0 {
			t.Fatalf("flowCalls=%d savedIdmsLen=%d idmsLen=%d, want 1, 0, 0", *flowCalls, len(store.record.Idms), len(a.state.Idms))
		}
	})
}

type closeIdleSpyTransport struct {
	closed int
}

func (t *closeIdleSpyTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected roundtrip")
}

func (t *closeIdleSpyTransport) CloseIdleConnections() {
	t.closed++
}
