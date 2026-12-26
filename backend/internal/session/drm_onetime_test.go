package session

import (
	"context"
	"net/http"
	"testing"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/wire"
)

type oneTimeAppleMock struct {
	signIn func(ctx context.Context, auth *applekit.Authenticator, login, password, code string) (account.Session, error)
}

func (m oneTimeAppleMock) SignIn(ctx context.Context, auth *applekit.Authenticator, login, password, code string) (account.Session, error) {
	return m.signIn(ctx, auth, login, password, code)
}

func (oneTimeAppleMock) Open(_ *applekit.Authenticator, identity account.Identity, _ applekit.SessionSecrets, _ *http.Client) (account.Session, error) {
	return signedSession{identity: identity}, nil
}

func (oneTimeAppleMock) FetchFairPlayKeys(context.Context, *applekit.Authenticator, account.Session) (applekit.FairPlayAccountKeys, error) {
	return applekit.FairPlayAccountKeys{}, nil
}

func TestOneTimeDrmLoginRetains2FaWhenCodeDeliveryUnavailable(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, false, nil)
	w := f.r.Local()
	release, locked, err := w.Acquire(ctx, f.r.localKey)
	if err != nil || locked {
		t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
	}
	defer release()

	var prevAuth *applekit.Authenticator
	var sawCode string
	var sameAuth bool
	f.r.cfg.Apple = oneTimeAppleMock{
		signIn: func(_ context.Context, auth *applekit.Authenticator, _, _, code string) (account.Session, error) {
			if code == "" {
				prevAuth = auth
				return nil, &applekit.LoginError{Stage: "verification_request", Reason: "verification_code_unavailable", Status: 200, Failure: "-28248", Message: "hsc_500"}
			}
			sawCode = code
			sameAuth = auth == prevAuth
			return nil, applekit.ErrVerificationCodeRejected
		},
	}

	_, err = w.OneTimeDrmLogin(ctx, wire.OneTimeDrmLoginRequest{Email: "one@example.test", Password: "pw"})
	if fault.Of(err) != fault.VerificationCodeUnavailable {
		t.Fatalf("expected verification_code_unavailable, got %v", err)
	}
	if w.oneTime.auth == nil || w.oneTime.appleId != "one@example.test" {
		t.Fatalf("one-time 2FA state was not retained: %+v", w.oneTime)
	}
	_, err = w.OneTimeDrmLogin(ctx, wire.OneTimeDrmLoginRequest{Email: "one@example.test", Password: "pw", Code: "123456"})
	if fault.Of(err) != fault.VerificationCodeRejected || sawCode != "123456" || !sameAuth {
		t.Fatalf("offline code continuation was not kept: err=%v sawCode=%q sameAuth=%v", err, sawCode, sameAuth)
	}
}

func TestOneTimeDrmLoginLocalDeviceSelection(t *testing.T) {
	ctx := context.Background()
	var seenGuid string
	apple := oneTimeAppleMock{
		signIn: func(_ context.Context, auth *applekit.Authenticator, login, _, _ string) (account.Session, error) {
			profile, err := auth.Device()
			if err != nil {
				return nil, err
			}
			seenGuid = profile.Guid
			dsid := "1001"
			if login == "b@example.test" {
				dsid = "1002"
			}
			return signedSession{identity: account.Identity{Dsid: dsid, Login: login, Name: login}}, nil
		},
	}
	f := newFixture(t, false, apple)
	w := f.r.Local()
	release, locked, err := w.Acquire(ctx, f.r.localKey)
	if err != nil || locked {
		t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
	}
	defer release()

	// Create accounts A and B so each gets its own LastDeviceId in the local pool.
	if _, err := w.Login(ctx, wire.LoginRequest{Email: "a@example.test", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	guidA := seenGuid
	if _, err := w.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Login(ctx, wire.LoginRequest{Email: "b@example.test", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	guidB := seenGuid
	if guidA == guidB {
		t.Fatalf("expected distinct devices for A and B")
	}
	if _, err := w.Logout(ctx); err != nil {
		t.Fatal(err)
	}

	// Sign in as A; OneTimeDrmLogin for known account B must pick B's own device (not A's).
	if _, err := w.Login(ctx, wire.LoginRequest{Email: "a@example.test", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.OneTimeDrmLogin(ctx, wire.OneTimeDrmLoginRequest{Email: "b@example.test", Password: "pw"}); err != nil {
		t.Fatalf("OneTimeDrmLogin for B failed: %v", err)
	}
	if seenGuid != guidB {
		t.Fatalf("OneTimeDrmLogin for known account B used guid %s, want B's own guid %s", seenGuid, guidB)
	}

	// Logout (sv.DeviceId == ""); OneTimeDrmLogin for unknown account C must reuse a pool device instead of generating a throwaway one.
	if _, err := w.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := w.OneTimeDrmLogin(ctx, wire.OneTimeDrmLoginRequest{Email: "c@example.test", Password: "pw"}); err != nil {
		t.Fatalf("OneTimeDrmLogin for C failed: %v", err)
	}
	if seenGuid != guidA && seenGuid != guidB {
		t.Fatalf("OneTimeDrmLogin for unknown account C generated throwaway guid %s instead of reusing pool", seenGuid)
	}
}
