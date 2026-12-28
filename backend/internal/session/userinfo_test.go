package session

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

type fakeHandlesFetcher struct {
	handles []string
	err     error
	cleared bool
}

func (f *fakeHandlesFetcher) Fetch(_ context.Context, _ *applekit.Authenticator) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.handles, nil
}

func (f *fakeHandlesFetcher) Clear() {
	f.cleared = true
	f.handles = nil
}

type userInfoApple struct {
	mu           sync.Mutex
	handles      []string
	err          error
	signInCalls  int
	lastDeviceId string
	deviceIds    []string
}

func (a *userInfoApple) SignIn(_ context.Context, device *applekit.Authenticator, login, _, _ string) (account.Session, error) {
	profile, err := device.Device()
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.signInCalls++
	a.lastDeviceId = profile.Id
	a.deviceIds = append(a.deviceIds, profile.Id)
	a.mu.Unlock()
	return fakeUserInfoSession{
		dsid:  "123456789",
		login: login,
		email: "alice@example.test",
	}, nil
}

func (a *userInfoApple) Open(_ *applekit.Authenticator, identity account.Identity, secrets applekit.SessionSecrets, _ *http.Client) (account.Session, error) {
	return fakeUserInfoSession{
		dsid:    identity.Dsid,
		login:   identity.Login,
		email:   identity.Login,
		secrets: secrets,
	}, nil
}

func (a *userInfoApple) TakeLoginHandlesFetcher(_ account.Session) account.LoginHandlesFetcher {
	a.mu.Lock()
	defer a.mu.Unlock()
	return &fakeHandlesFetcher{
		handles: slices.Clone(a.handles),
		err:     a.err,
	}
}

type fakeUserInfoSession struct {
	dsid    string
	login   string
	email   string
	secrets applekit.SessionSecrets
}

func (s fakeUserInfoSession) Account() applekit.Account {
	return applekit.Account{Email: s.email, Name: "Alice", StoreFront: "143441-1,29", Country: "US"}
}
func (s fakeUserInfoSession) OwnerId() string                              { return s.dsid }
func (s fakeUserInfoSession) SessionParameters() applekit.SessionParameters { return applekit.SessionParameters{Storefront: "143441-1,29", AuthenticatedAt: time.Now().UTC()} }
func (s fakeUserInfoSession) SessionSecrets() (applekit.SessionSecrets, error) {
	return s.secrets, nil
}
func (s fakeUserInfoSession) Catalog(context.Context, func(float64)) ([]applekit.CatalogApp, error) {
	return nil, nil
}
func (s fakeUserInfoSession) PrepareDownload(context.Context, int64, string) (applekit.Download, applekit.DownloadInfo, error) {
	return nil, applekit.DownloadInfo{}, errors.New("unused")
}
func (s fakeUserInfoSession) Versions(context.Context, int64) ([]string, string, error) {
	return nil, "", nil
}
func (s fakeUserInfoSession) VersionInfo(context.Context, int64, string, func(float64)) (applekit.VersionMetadata, error) {
	return applekit.VersionMetadata{}, errors.New("unused")
}

func unlockPublicWorkspace(t *testing.T, f fixture, id string) (*Workspace, []byte, func()) {
	t.Helper()
	f.browserSession(t, id, time.Now().Add(Lifetime))
	key, err := vault.RandomKey()
	if err != nil {
		t.Fatal(err)
	}
	w, err := f.r.workspace(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	release, locked, err := w.Acquire(context.Background(), key)
	if err != nil || locked {
		t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
	}
	return w, key, release
}

func waitUserInfoSync(t *testing.T, w *Workspace) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		w.mu.Lock()
		running := w.userInfoRunning
		w.mu.Unlock()
		if !running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for userInfo sync")
}

func TestMergeLogins(t *testing.T) {
	got := mergeLogins("8 (901) 754-32-67", "  User@Example.COM ", "+7 901 754-32-67", "alias@example.com", "user@example.com", " ", "\u202a79017543267\u202c")
	want := []string{"user@example.com", "alias@example.com", "79017543267"}
	if !slices.Equal(got, want) {
		t.Fatalf("mergeLogins() = %v, want %v", got, want)
	}
	if empty := mergeLogins("", "   ", "\u200e"); empty != nil {
		t.Fatalf("mergeLogins(empty) = %v, want nil", empty)
	}
}

func TestUserInfoSyncPublicMatchesPhoneAndPrunesRemovedAlias(t *testing.T) {
	ctx := context.Background()
	apple := &userInfoApple{
		handles: []string{"alice@example.test", "old-alias@example.test", "79017543267"},
	}
	f := newFixture(t, true, apple)

	// 1. First browser logs in by email; background sync adds phone & old-alias envelopes.
	w1, _, rel1 := unlockPublicWorkspace(t, f, "browser-1")
	defer rel1()
	if _, err := w1.Login(ctx, wire.LoginRequest{Email: "Alice@Example.test", Password: "pw"}); err != nil {
		t.Fatalf("browser-1 login failed: %v", err)
	}
	waitUserInfoSync(t, w1)

	profile, err := w1.Profile(ctx)
	if err != nil {
		t.Fatalf("Profile failed: %v", err)
	}
	wantLogins := []string{"alice@example.test", "old-alias@example.test", "79017543267"}
	if !slices.Equal(profile.Logins, wantLogins) || profile.LoginsPending {
		t.Fatalf("Profile logins=(%v, pending=%t), want (%v, false)", profile.Logins, profile.LoginsPending, wantLogins)
	}

	salt, params := f.s.Kdf()
	phoneHash, _, _ := vault.DeriveLogin(ctx, vault.DomainLogin, vault.NormalizeLogin("+7 (901) 754-32-67"), salt, params)
	oldAliasHash, _, _ := vault.DeriveLogin(ctx, vault.DomainLogin, "old-alias@example.test", salt, params)
	dsidHash, _, _ := vault.DeriveLogin(ctx, vault.DomainDsid, "123456789", salt, params)

	anch1 := w1.Actor().Owner
	if got, _, err := f.s.LookupLoginKey(ctx, phoneHash); err != nil || got != anch1 {
		t.Fatalf("phone envelope lookup = (%q, %v), want %q", got, err, anch1)
	}

	// 2. Second browser logs in by formatted Russian phone after old-alias is removed on Apple side.
	apple.mu.Lock()
	apple.handles = []string{"alice@example.test", "79017543267"}
	apple.mu.Unlock()

	w2, _, rel2 := unlockPublicWorkspace(t, f, "browser-2")
	defer rel2()
	if _, err := w2.Login(ctx, wire.LoginRequest{Email: "+7 (901) 754-32-67", Password: "pw"}); err != nil {
		t.Fatalf("browser-2 login failed: %v", err)
	}
	waitUserInfoSync(t, w2)

	apple.mu.Lock()
	deviceIds := slices.Clone(apple.deviceIds)
	apple.mu.Unlock()
	if len(deviceIds) != 2 || deviceIds[0] != deviceIds[1] {
		t.Fatalf("expected second browser phone login to reuse virtual device ID, got %v", deviceIds)
	}

	// old-alias envelope must be pruned; dsidHash and phoneHash must remain.
	if _, _, err := f.s.LookupLoginKey(ctx, oldAliasHash); err == nil {
		t.Fatal("expected removed alias envelope to be pruned")
	}
	if _, _, err := f.s.LookupLoginKey(ctx, dsidHash); err != nil {
		t.Fatalf("expected dsid envelope to remain: %v", err)
	}
	if _, _, err := f.s.LookupLoginKey(ctx, phoneHash); err != nil {
		t.Fatalf("expected phone envelope to remain: %v", err)
	}

	// 3. Error from Fetch must not fail login, prune existing envelopes, or wipe saved logins on manual re-login.
	apple.mu.Lock()
	apple.err = errors.New("temporary failure")
	apple.mu.Unlock()
	w2.mu.Lock()
	w2.login.required = true
	w2.mu.Unlock()
	if _, err := w2.Login(ctx, wire.LoginRequest{Email: "alice@example.test", Password: "pw"}); err != nil {
		t.Fatalf("manual re-login on w2 should succeed despite userinfo failure: %v", err)
	}
	waitUserInfoSync(t, w2)

	profile2, err := w2.Profile(ctx)
	if err != nil {
		t.Fatalf("w2 Profile failed: %v", err)
	}
	wantKept := []string{"alice@example.test", "79017543267"}
	if !slices.Equal(profile2.Logins, wantKept) {
		t.Fatalf("manual re-login lost previously synced logins: got %v, want %v", profile2.Logins, wantKept)
	}
	if _, _, err := f.s.LookupLoginKey(ctx, phoneHash); err != nil {
		t.Fatalf("phone envelope must remain after userinfo error: %v", err)
	}
}
