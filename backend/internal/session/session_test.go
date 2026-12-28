package session

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/db"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/library"
	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

type fixture struct {
	r    *Registry
	s    *db.Db
	conn *sql.DB
	dir  string
}

// newFixture starts a registry on a fresh data directory; conn is a second
// connection for arranging rows the API has no way to write.
func newFixture(t *testing.T, public bool, apple account.Apple) fixture {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := db.OpenWith(dir, db.OpenOptions{Public: public})
	if err != nil {
		t.Fatal(err)
	}
	report := func(string, error) {}
	lib := library.New(s, func(context.Context, string) ([]byte, error) { return nil, errors.New("offline") }, report, public)
	r, err := New(context.Background(), Config{Public: public, Apple: apple, AllowLogin: func(string) bool { return true }, Report: report,
		Trace: func(ctx context.Context) context.Context { return ctx }}, s, lib)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(); r.Close(); s.Close() })
	return fixture{r: r, s: s, conn: conn, dir: dir}
}

func (f fixture) browserSession(t *testing.T, id string, expires time.Time) {
	t.Helper()
	if err := f.s.CreateBrowserSession(context.Background(), id, "synthetic-csrf", expires); err != nil {
		t.Fatal(err)
	}
}

func TestSessionExpiryDoesNotRevokeRenewedSession(t *testing.T) {
	f := newFixture(t, true, nil)
	cutoff := time.Now()
	renewed := cutoff.Add(Lifetime)
	f.browserSession(t, "renewed", renewed)
	if _, err := f.conn.Exec("UPDATE sessions SET vault=? WHERE id='renewed'", []byte("synthetic-encrypted-vault")); err != nil {
		t.Fatal(err)
	}
	w, err := f.r.workspace(context.Background(), "renewed")
	if err != nil {
		t.Fatal(err)
	}
	// The sweep chose this session before a browser renewed it.
	f.r.revoke("renewed", cutoff)
	var expiry int64
	var sv []byte
	if err = f.conn.QueryRow("SELECT expires_at,vault FROM sessions WHERE id='renewed'").Scan(&expiry, &sv); err != nil {
		t.Fatal(err)
	}
	if expiry != renewed.Unix() || len(sv) == 0 || w.ctx.Err() != nil {
		t.Fatal("stale expiry decision revoked a renewed session")
	}
	if _, err = f.conn.Exec("UPDATE sessions SET expires_at=? WHERE id='renewed'", cutoff.Add(-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	f.r.revoke("renewed", cutoff)
	if w.ctx.Err() == nil {
		t.Fatal("expired workspace remains usable")
	}
	if _, err = f.r.workspace(context.Background(), "renewed"); err == nil {
		t.Fatal("revoked session started another workspace")
	}
}

func TestConcurrentWorkspaceCreationAndClose(t *testing.T) {
	f := newFixture(t, true, nil)
	f.browserSession(t, "parallel", time.Now().Add(Lifetime))
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan *Workspace, 24)
	for range 24 {
		wg.Go(func() {
			<-start
			w, err := f.r.workspace(context.Background(), "parallel")
			if err != nil {
				t.Error(err)
				return
			}
			results <- w
		})
	}
	close(start)
	wg.Wait()
	close(results)
	var first *Workspace
	for w := range results {
		if first == nil {
			first = w
		}
		if w != first {
			t.Fatal("one session got several workspaces")
		}
	}
	for range 4 {
		wg.Go(f.r.Close)
	}
	wg.Wait()
	if _, err := f.r.workspace(context.Background(), "late"); !errors.Is(err, context.Canceled) {
		t.Fatal("closed registry started a workspace", err)
	}
}

func TestIdleWorkspaceReleasesRuntimeWithoutRevokingCookie(t *testing.T) {
	f := newFixture(t, true, nil)
	expires := time.Now().Add(Lifetime)
	f.browserSession(t, "idle", expires)
	w, err := f.r.workspace(context.Background(), "idle")
	if err != nil {
		t.Fatal(err)
	}
	if !w.begin() {
		t.Fatal("new workspace unavailable")
	}
	w.Finish()
	w.mu.Lock()
	w.lastRequest = time.Now().Add(-20 * time.Minute)
	w.mu.Unlock()
	f.r.evictIdle(time.Now())
	if w.ctx.Err() == nil {
		t.Fatal("idle workspace remains active")
	}
	var after int64
	if err = f.conn.QueryRow("SELECT expires_at FROM sessions WHERE id='idle'").Scan(&after); err != nil || after != expires.Unix() {
		t.Fatal("eviction revoked the browser session", err)
	}
	next, err := f.r.workspace(context.Background(), "idle")
	if err != nil || next == w || next.csrf != "synthetic-csrf" {
		t.Fatal("the cookie cannot restore an evicted workspace", err)
	}
	if !next.begin() {
		t.Fatal("restored workspace unavailable")
	}
	f.r.evictIdle(time.Now().Add(time.Hour))
	if next.ctx.Err() != nil {
		t.Fatal("evicted a workspace while it served a request")
	}
	next.Finish()
}

func TestDeviceChangesWaitForSignInAndRespectImmutableModel(t *testing.T) {
	f := newFixture(t, false, nil)
	w := f.r.Local()
	ctx := context.Background()
	release, locked, err := w.Acquire(ctx, f.r.localKey)
	if err != nil || locked {
		t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
	}
	defer release()

	initial, err := w.ListDevices(ctx)
	if err != nil || len(initial.Items) != 0 {
		t.Fatalf("expected empty initial local list, got %+v err=%v", initial.Items, err)
	}
	firstCreated, err := w.CreateDevice(ctx)
	if err != nil || !firstCreated.Current {
		t.Fatalf("CreateDevice = (%+v, %v)", firstCreated, err)
	}
	list, err := w.ListDevices(ctx)
	if err != nil || len(list.Items) != 1 {
		t.Fatal(err, list)
	}
	before := list.Items[0]
	busy := func(what string, change func()) {
		t.Helper()
		change()
		if _, err := w.UpdateDevice(ctx, before.Id, before.Settings); !fault.Is(err, fault.Busy) {
			t.Fatal(what, "did not block a device change", err)
		}
	}
	busy("a sign-in", func() { w.mu.Lock(); w.login.busy = true; w.mu.Unlock() })
	w.mu.Lock()
	w.login.busy = false
	w.identity, w.login.verification = &account.Identity{Anch: "synthetic-owner"}, true
	w.mu.Unlock()
	busy("a pending verification", func() {})
	w.mu.Lock()
	w.identity = nil
	w.mu.Unlock()

	invalid := before.Settings
	invalid.Locale = "invalid"
	if _, err = w.UpdateDevice(ctx, before.Id, invalid); !fault.Is(err, fault.InvalidDeviceSettings) {
		t.Fatal("invalid settings accepted", err)
	}

	// Changing hardware model on an unprovisioned device succeeds without rotating identity.
	changedModel := before.Settings
	foundAlt := false
	for _, m := range list.Models {
		if m.Id == before.Settings.Model {
			continue
		}
		for _, v := range list.OsVersions {
			candidate := before.Settings
			candidate.Model = m.Id
			candidate.OsVersion = v.Version
			if parsed, parseErr := account.AppleSettings(candidate); parseErr == nil && applekit.ValidDeviceSettings(parsed) {
				changedModel = candidate
				foundAlt = true
				break
			}
		}
		if foundAlt {
			break
		}
	}
	if !foundAlt {
		t.Fatal("no alternate compatible device model found")
	}
	remodeled, err := w.UpdateDevice(ctx, before.Id, changedModel)
	if err != nil || remodeled.DeviceId != before.DeviceId || remodeled.Settings != changedModel || remodeled.ModelLocked {
		t.Fatalf("model change on unprovisioned device failed: %+v err=%v", remodeled, err)
	}
	before = remodeled

	if err = w.apple.Lock(ctx); err != nil {
		t.Fatal(err)
	}
	busy("an Apple operation", func() {})
	w.apple.Unlock()

	w.mu.Lock()
	w.login = loginState{required: true, verification: true, err: fault.VerificationCodeRejected}
	w.mu.Unlock()
	settings := before.Settings
	settings.Locale = "en-GB"
	after, err := w.UpdateDevice(ctx, before.Id, settings)
	if err != nil || after.DeviceId != before.DeviceId {
		t.Fatal("locale change failed or replaced the identity", err)
	}
	created, err := w.CreateDevice(ctx)
	if err != nil || created.Current || created.DeviceId == before.DeviceId {
		t.Fatal("CreateDevice failed or reused identity", created, err)
	}
	activated, err := w.ActivateDevice(ctx, created.Id)
	if err != nil || !activated.Current || activated.DeviceId != created.DeviceId {
		t.Fatal("ActivateDevice failed", activated, err)
	}

	// Once provisioned with Apple state (e.g. Storefront), modelLocked becomes true and model changes are rejected.
	if err := w.editSessionVault(ctx, w.sessionKey(), func(sv *vault.SessionVault) (bool, error) {
		idx := findDeviceIndex(sv.Devices, created.Id)
		if idx < 0 {
			return false, fault.NotFound
		}
		sv.Devices[idx].Record.Storefront = "143441-1,29"
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	lockedList, err := w.ListDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var lockedTarget bool
	for _, item := range lockedList.Items {
		if item.Id == created.Id {
			lockedTarget = item.ModelLocked
		}
	}
	if !lockedTarget {
		t.Fatalf("provisioned device should report modelLocked=true: %+v", lockedList.Items)
	}
	lockedChange := activated.Settings
	foundLockedAlt := false
	for _, m := range lockedList.Models {
		if m.Id == activated.Settings.Model {
			continue
		}
		for _, v := range lockedList.OsVersions {
			candidate := activated.Settings
			candidate.Model = m.Id
			candidate.OsVersion = v.Version
			if parsed, parseErr := account.AppleSettings(candidate); parseErr == nil && applekit.ValidDeviceSettings(parsed) {
				lockedChange = candidate
				foundLockedAlt = true
				break
			}
		}
		if foundLockedAlt {
			break
		}
	}
	if !foundLockedAlt {
		t.Fatal("no alternate compatible model found for locked device check")
	}
	if _, err = w.UpdateDevice(ctx, created.Id, lockedChange); !fault.Is(err, fault.InvalidDeviceSettings) {
		t.Fatalf("model change on provisioned device should be rejected, got %v", err)
	}
}

// signedSession is a saved session whose secrets reopen as a synthetic one.
type signedSession struct {
	account.Session
	identity account.Identity
}

func (s signedSession) OwnerId() string { return s.identity.Dsid }
func (s signedSession) Account() applekit.Account {
	return applekit.Account{Email: s.identity.Login, Name: s.identity.Name}
}
func (s signedSession) SessionParameters() applekit.SessionParameters { return s.identity.Parameters }
func (signedSession) SessionSecrets() (applekit.SessionSecrets, error) {
	return applekit.SessionSecrets{PasswordToken: "synthetic-token"}, nil
}

type reopen struct{ opened func(*applekit.Authenticator) }

func (reopen) SignIn(context.Context, *applekit.Authenticator, string, string, string) (account.Session, error) {
	return nil, errors.New("not used")
}

func (o reopen) Open(device *applekit.Authenticator, identity account.Identity, _ applekit.SessionSecrets, _ *http.Client) (account.Session, error) {
	o.opened(device)
	return signedSession{identity: identity}, nil
}

// A sign-in that failed on a draft device must not move the saved session there.
func TestAppleOperationUsesAuthenticatedDeviceAfterUnsuccessfulNewLogin(t *testing.T) {
	var usedGuid string
	f := newFixture(t, false, reopen{opened: func(device *applekit.Authenticator) {
		if info, err := device.Device(); err == nil {
			usedGuid = info.Guid
		}
	}})
	w := f.r.Local()
	ctx := context.Background()
	release, locked, err := w.Acquire(ctx, f.r.localKey)
	if err != nil || locked {
		t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
	}

	rec, err := applekit.NewDeviceRecord()
	if err != nil {
		release()
		t.Fatal(err)
	}
	wantGuid := applekit.DeviceProfileOf(rec).Guid
	anch := "synthetic-owner"
	devId := db.NewId()
	av := vault.AccountVault{
		LastDeviceId: devId,
	}
	sealedAv, err := vault.SealAccountVault(f.r.localKey, anch, av)
	if err != nil {
		release()
		t.Fatal(err)
	}
	sv := vault.SessionVault{
		DeviceId: devId,
		Devices:  []vault.DeviceEntry{{Id: devId, Record: rec, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}},
		Auth: &vault.AuthState{
			PasswordToken: "synthetic-token",
			Login:         "alice@example.com",
			Dsid:          "10001",
			AccountAnch:   anch,
		},
	}
	sealedSv, err := vault.SealSessionVault(f.r.localKey, w.Id, sv)
	if err != nil {
		release()
		t.Fatal(err)
	}
	if err := f.s.CommitLogin(ctx, db.LoginCommit{
		AccountAnch:  anch,
		AccountVault: sealedAv,
		SessionId:    w.Id,
		SessionVault: sealedSv,
	}); err != nil {
		release()
		t.Fatal(err)
	}
	release()
	release2, locked, err := w.Acquire(ctx, f.r.localKey)
	if err != nil || locked {
		t.Fatalf("Acquire after CommitLogin = (locked=%t, err=%v)", locked, err)
	}
	defer release2()

	if err = w.perform(ctx, func(account.Session) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if usedGuid != wantGuid {
		t.Fatalf("perform used guid %q, want %q", usedGuid, wantGuid)
	}
}

type codeLimitApple struct {
	account.Apple
	firstAuth  *applekit.Authenticator
	secondAuth *applekit.Authenticator
}

func (a *codeLimitApple) SignIn(_ context.Context, device *applekit.Authenticator, login, _, code string) (account.Session, error) {
	if code == "" {
		a.firstAuth = device
		return nil, errors.Join(&applekit.LoginError{Stage: "verification_request", Reason: "verification_code_limit", Status: 200, Failure: "-21666001", Message: "hsc_423"}, applekit.ErrVerificationCodeLimit)
	}
	a.secondAuth = device
	return signedSession{identity: account.Identity{Dsid: "12345", Login: login, Name: "Test User"}}, nil
}

func (codeLimitApple) Open(*applekit.Authenticator, account.Identity, applekit.SessionSecrets, *http.Client) (account.Session, error) {
	return nil, errors.New("not used")
}

func TestLoginKeepsStageOnVerificationCodeLimit(t *testing.T) {
	apple := &codeLimitApple{}
	f := newFixture(t, false, apple)
	ctx := context.Background()
	w := f.r.Local()
	release, locked, err := w.Acquire(ctx, f.r.localKey)
	if err != nil || locked {
		t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
	}
	defer release()
	_, err = w.Login(ctx, wire.LoginRequest{Email: "person@example.test", Password: "secret"})
	if !fault.Is(err, fault.VerificationCodeLimit) {
		t.Fatalf("first login = %v, want verification_code_limit", err)
	}
	w.mu.Lock()
	hasStage := w.stage != nil && w.stage.auth != nil
	w.mu.Unlock()
	if !hasStage || apple.firstAuth == nil {
		t.Fatal("verification_code_limit dropped the staged authenticator")
	}
	if _, err = w.Login(ctx, wire.LoginRequest{Email: "person@example.test", Password: "secret", Code: "123456"}); err != nil {
		t.Fatalf("follow-up code login failed: %v", err)
	}
	if apple.secondAuth != apple.firstAuth {
		t.Fatal("follow-up code login did not reuse the staged authenticator")
	}
}

type provisioningApple struct {
	account.Apple
	signIn func(login, password string) (account.Session, error)
	open   func(identity account.Identity) (account.Session, error)
}

func (a *provisioningApple) SignIn(_ context.Context, _ *applekit.Authenticator, login, password, _ string) (account.Session, error) {
	return a.signIn(login, password)
}

func (a *provisioningApple) Open(_ *applekit.Authenticator, identity account.Identity, _ applekit.SessionSecrets, _ *http.Client) (account.Session, error) {
	if a.open != nil {
		return a.open(identity)
	}
	return nil, errors.New("not used")
}

func syntheticIdmsForTest(tag byte) []byte {
	idms := make([]byte, 0, 4+560)
	idms = append(idms, "IDM1"...)
	idms = binary.BigEndian.AppendUint32(idms, 1)
	idms = binary.BigEndian.AppendUint32(idms, 0x30392033)
	idms = binary.BigEndian.AppendUint32(idms, 548)
	appendField := func(ftag uint32, body []byte) {
		idms = binary.BigEndian.AppendUint32(idms, ftag)
		idms = binary.BigEndian.AppendUint32(idms, uint32(len(body)))
		idms = append(idms, body...)
	}
	var accountId [8]byte
	binary.BigEndian.PutUint64(accountId[:], ^uint64(1))
	appendField(0x34203837, accountId[:])
	appendField(0x20356520, make([]byte, 60))
	appendField(0x63332035, make([]byte, 400))
	appendField(0x320a3030, make([]byte, 32))
	tail := make([]byte, 8)
	tail[7] = tag
	appendField(0x8f72b01c, tail)
	return idms
}

func TestLoginPersistsAcceptedIdmsViaStoreSave(t *testing.T) {
	ctx := context.Background()

	t.Run("stageNew public saves accepted idms then moves deduped to accountVault", func(t *testing.T) {
		wantIdms := syntheticIdmsForTest(0x11)
		var w *Workspace
		var seenUuids [][16]byte
		var seenIdms [][]byte
		apple := &provisioningApple{}
		apple.signIn = func(login, password string) (account.Session, error) {
			w.mu.Lock()
			st := w.stage
			w.mu.Unlock()
			rec, err := st.store.Load()
			if err != nil {
				return nil, err
			}
			seenUuids = append(seenUuids, rec.Uuid)
			seenIdms = append(seenIdms, append([]byte(nil), rec.Idms...))
			if password == "wrong" {
				rec.IdmsGeneration = 2
				rec.Idms = append([]byte(nil), wantIdms...)
				rec.Routing = 42
				if err := st.store.Save(rec); err != nil {
					return nil, err
				}
				return nil, applekit.ErrPasswordRejected
			}
			return signedSession{identity: account.Identity{Dsid: "111", Login: login, Name: "Pub User"}}, nil
		}
		f := newFixture(t, true, apple)
		key, err := vault.RandomKey()
		if err != nil {
			t.Fatal(err)
		}
		w, _, _, err = f.r.Admit(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		defer w.Finish()
		release, locked, err := w.Acquire(ctx, key)
		if err != nil || locked {
			t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
		}
		defer release()

		if _, err = w.Login(ctx, wire.LoginRequest{Email: "pub@example.test", Password: "wrong"}); !fault.Is(err, fault.PasswordRejected) {
			t.Fatalf("first login = %v, want password_rejected", err)
		}
		list, err := w.ListDevices(ctx)
		if err != nil || len(list.Items) != 0 {
			t.Fatalf("expected 0 persisted devices before commit (pendingNew in RAM), got %+v err=%v", list.Items, err)
		}
		var acctCount int
		if err := f.conn.QueryRow("SELECT count(*) FROM accounts").Scan(&acctCount); err != nil || acctCount != 0 {
			t.Fatalf("accounts count = %d err=%v, want 0", acctCount, err)
		}

		if _, err = w.Login(ctx, wire.LoginRequest{Email: "pub@example.test", Password: "right"}); err != nil {
			t.Fatalf("second login failed: %v", err)
		}
		if len(seenUuids) != 2 || seenUuids[0] != seenUuids[1] || string(seenIdms[1]) != string(wantIdms) {
			t.Fatalf("second login did not reuse provisioned pendingNew device: uuids=%x idms_len=%d", seenUuids, len(seenIdms[1]))
		}
		sv, _, err := w.openSessionVault(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if len(sv.Devices) != 0 || sv.Auth == nil {
			t.Fatalf("expected Devices cleared after commit, got %+v", sv.Devices)
		}
		innerKey := w.innerKeyFor(sv.Auth.AvInnerKey)
		defer clear(innerKey)
		av, err := w.openAccountVault(ctx, sv.Auth.AccountAnch, innerKey)
		if err != nil {
			t.Fatal(err)
		}
		if len(av.Devices) != 1 || av.Devices[0].Record.Uuid != seenUuids[0] || string(av.Devices[0].Record.Idms) != string(wantIdms) || av.Devices[0].Record.Routing != 42 {
			t.Fatalf("unexpected accountVault devices: %+v", av.Devices)
		}
	})

	t.Run("stageGuest local updates guest device in pool and sets LastDeviceId", func(t *testing.T) {
		wantIdms := syntheticIdmsForTest(0x22)
		var w *Workspace
		var seenIdms [][]byte
		apple := &provisioningApple{}
		apple.signIn = func(login, password string) (account.Session, error) {
			w.mu.Lock()
			st := w.stage
			w.mu.Unlock()
			rec, err := st.store.Load()
			if err != nil {
				return nil, err
			}
			seenIdms = append(seenIdms, append([]byte(nil), rec.Idms...))
			if password == "wrong" {
				rec.IdmsGeneration = 2
				rec.Idms = append([]byte(nil), wantIdms...)
				rec.Routing = 99
				if err := st.store.Save(rec); err != nil {
					return nil, err
				}
				return nil, applekit.ErrCredentialsRejected
			}
			return signedSession{identity: account.Identity{Dsid: "222", Login: login, Name: "Local User"}}, nil
		}
		f := newFixture(t, false, apple)
		w = f.r.Local()
		release, locked, err := w.Acquire(ctx, f.r.localKey)
		if err != nil || locked {
			t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
		}
		defer release()

		created, err := w.CreateDevice(ctx)
		if err != nil || !created.Current || created.ModelLocked {
			t.Fatalf("unexpected created guest device: %+v err=%v", created, err)
		}
		if _, err = w.Login(ctx, wire.LoginRequest{Email: "local@example.test", Password: "wrong"}); !fault.Is(err, fault.AccountCredentialsRejected) {
			t.Fatalf("first login = %v, want account_credentials_rejected", err)
		}
		afterWrong, err := w.ListDevices(ctx)
		if err != nil || len(afterWrong.Items) != 1 || afterWrong.Items[0].Id != created.Id || afterWrong.Items[0].DeviceId != created.DeviceId || !afterWrong.Items[0].ModelLocked {
			t.Fatalf("guest device not updated with modelLocked=true: %+v err=%v", afterWrong.Items, err)
		}
		if _, err = w.Login(ctx, wire.LoginRequest{Email: "local@example.test", Password: "right"}); err != nil {
			t.Fatalf("second login failed: %v", err)
		}
		if len(seenIdms) != 2 || string(seenIdms[1]) != string(wantIdms) {
			t.Fatalf("second login did not reuse guest idms: len=%d", len(seenIdms))
		}
		sv, _, err := w.openSessionVault(ctx, f.r.localKey)
		if err != nil {
			t.Fatal(err)
		}
		if len(sv.Devices) != 1 || sv.Devices[0].Id != created.Id || string(sv.Devices[0].Record.Idms) != string(wantIdms) || sv.Auth == nil {
			t.Fatalf("unexpected local session vault after commit: %+v", sv)
		}
		av, err := w.openAccountVault(ctx, sv.Auth.AccountAnch, f.r.localKey)
		if err != nil {
			t.Fatal(err)
		}
		if len(av.Devices) != 0 || av.LastDeviceId != created.Id {
			t.Fatalf("unexpected local accountVault: Devices=%+v LastDeviceId=%q", av.Devices, av.LastDeviceId)
		}
	})

	t.Run("stageNew public survives 2FA expiry and ignores rejected provisioning", func(t *testing.T) {
		wantIdms := syntheticIdmsForTest(0x44)
		var w *Workspace
		var seenUuids [][16]byte
		var seenIdms [][]byte
		attempt := 0
		apple := &provisioningApple{}
		apple.signIn = func(login, _ string) (account.Session, error) {
			attempt++
			w.mu.Lock()
			st := w.stage
			w.mu.Unlock()
			rec, err := st.store.Load()
			if err != nil {
				return nil, err
			}
			if attempt == 1 {
				// Simulated -29004 rejection: applekit does not call store.Save.
				return nil, &applekit.LoginError{Stage: "grandslam", Reason: "device_rejected", Status: 200, Failure: "-29004", Message: "hsc_433"}
			}
			seenUuids = append(seenUuids, rec.Uuid)
			seenIdms = append(seenIdms, append([]byte(nil), rec.Idms...))
			if attempt == 2 {
				rec.IdmsGeneration = 2
				rec.Idms = append([]byte(nil), wantIdms...)
				rec.Routing = 77
				if err := st.store.Save(rec); err != nil {
					return nil, err
				}
				return nil, applekit.ErrTwoFactorRequired
			}
			return signedSession{identity: account.Identity{Dsid: "444", Login: login, Name: "2FA User"}}, nil
		}
		f := newFixture(t, true, apple)
		key, err := vault.RandomKey()
		if err != nil {
			t.Fatal(err)
		}
		w, _, _, err = f.r.Admit(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		defer w.Finish()
		release, locked, err := w.Acquire(ctx, key)
		if err != nil || locked {
			t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
		}
		defer release()

		// Rejected provisioning without store.Save must leave GuestDevices empty.
		if _, err = w.Login(ctx, wire.LoginRequest{Email: "twofa@example.test", Password: "pw"}); !fault.Is(err, fault.AppleDeviceRejected) {
			t.Fatalf("attempt 1 = %v, want apple_device_rejected", err)
		}
		if list, err := w.ListDevices(ctx); err != nil || len(list.Items) != 0 {
			t.Fatalf("rejected provisioning polluted GuestDevices: %+v err=%v", list.Items, err)
		}

		// Accepted Idms saved by applekit during 2FA challenge persists in memory (pendingNew) even if w.stage expires.
		if _, err = w.Login(ctx, wire.LoginRequest{Email: "twofa@example.test", Password: "pw"}); !fault.Is(err, fault.TwoFactorRequired) {
			t.Fatalf("attempt 2 = %v, want two_factor_required", err)
		}
		w.mu.Lock()
		w.clearLoginStageLocked()
		w.mu.Unlock()

		list, err := w.ListDevices(ctx)
		if err != nil || len(list.Items) != 0 {
			t.Fatalf("expected 0 persisted devices before commit (pendingNew in RAM), got %+v err=%v", list.Items, err)
		}
		if _, err = w.Login(ctx, wire.LoginRequest{Email: "twofa@example.test", Password: "pw"}); err != nil {
			t.Fatalf("attempt 3 failed: %v", err)
		}
		if len(seenUuids) != 2 || seenUuids[0] != seenUuids[1] || string(seenIdms[1]) != string(wantIdms) {
			t.Fatalf("attempt 3 did not reuse saved pendingNew device: uuids=%x idms_len=%d", seenUuids, len(seenIdms[1]))
		}
		sv, _, err := w.openSessionVault(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if len(sv.Devices) != 0 || sv.Auth == nil {
			t.Fatalf("expected GuestDevices cleared after commit, got %+v", sv.Devices)
		}
		innerKey := w.innerKeyFor(sv.Auth.AvInnerKey)
		defer clear(innerKey)
		av, err := w.openAccountVault(ctx, sv.Auth.AccountAnch, innerKey)
		if err != nil {
			t.Fatal(err)
		}
		if len(av.Devices) != 1 || av.Devices[0].Record.Uuid != seenUuids[0] || string(av.Devices[0].Record.Idms) != string(wantIdms) || av.Devices[0].Record.Routing != 77 {
			t.Fatalf("unexpected accountVault devices: %+v", av.Devices)
		}
	})

	t.Run("stageAccount public persists fresh and reprovisioned idms without downgrading", func(t *testing.T) {
		var active *Workspace
		var lastSource stageSource
		wantIdms := syntheticIdmsForTest(0x33)
		otherIdms := syntheticIdmsForTest(0x99)
		nextIdms := wantIdms
		nextGen := 2
		apple := &provisioningApple{}
		apple.signIn = func(login, password string) (account.Session, error) {
			active.mu.Lock()
			st := active.stage
			active.mu.Unlock()
			lastSource = st.source
			if password == "wrong" {
				rec, err := st.store.Load()
				if err != nil {
					return nil, err
				}
				rec.IdmsGeneration = nextGen
				rec.Idms = append([]byte(nil), nextIdms...)
				if err := st.store.Save(rec); err != nil {
					return nil, err
				}
				return nil, applekit.ErrPasswordRejected
			}
			return signedSession{identity: account.Identity{Dsid: "333", Login: login, Name: "Existing"}}, nil
		}
		f := newFixture(t, true, apple)
		key1, err := vault.RandomKey()
		if err != nil {
			t.Fatal(err)
		}
		w1, _, _, err := f.r.Admit(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		defer w1.Finish()
		rel1, _, err := w1.Acquire(ctx, key1)
		if err != nil {
			t.Fatal(err)
		}
		active = w1
		if _, err = w1.Login(ctx, wire.LoginRequest{Email: "existing@example.test", Password: "right"}); err != nil {
			rel1()
			t.Fatal(err)
		}
		sv1, _, err := w1.openSessionVault(ctx, key1)
		if err != nil {
			rel1()
			t.Fatal(err)
		}
		anch := sv1.Auth.AccountAnch
		innerKey := w1.innerKeyFor(sv1.Auth.AvInnerKey)
		defer clear(innerKey)
		rel1()

		key2, err := vault.RandomKey()
		if err != nil {
			t.Fatal(err)
		}
		w2, _, _, err := f.r.Admit(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		defer w2.Finish()
		rel2, _, err := w2.Acquire(ctx, key2)
		if err != nil {
			t.Fatal(err)
		}
		defer rel2()
		active = w2
		if _, err = w2.Login(ctx, wire.LoginRequest{Email: "existing@example.test", Password: "wrong"}); !fault.Is(err, fault.PasswordRejected) {
			t.Fatalf("wrong password login = %v, want password_rejected", err)
		}
		if lastSource != stageAccount {
			t.Fatalf("stage source = %v, want stageAccount", lastSource)
		}
		list, err := w2.ListDevices(ctx)
		if err != nil || len(list.Items) != 0 {
			t.Fatalf("wrong password on stageAccount leaked guest device: %+v err=%v", list.Items, err)
		}
		av, err := w2.openAccountVault(ctx, anch, innerKey)
		if err != nil {
			t.Fatal(err)
		}
		if len(av.Devices) != 1 || string(av.Devices[0].Record.Idms) != string(wantIdms) {
			t.Fatalf("expected unprovisioned device in accountVault to receive fresh Idms, got: %+v", av.Devices)
		}

		// Subsequent attempt with a newly accepted equal-generation Idms updates the accountVault device.
		nextIdms = otherIdms
		if _, err = w2.Login(ctx, wire.LoginRequest{Email: "existing@example.test", Password: "wrong"}); !fault.Is(err, fault.PasswordRejected) {
			t.Fatalf("second wrong password login = %v, want password_rejected", err)
		}
		av2, err := w2.openAccountVault(ctx, anch, innerKey)
		if err != nil {
			t.Fatal(err)
		}
		if len(av2.Devices) != 1 || string(av2.Devices[0].Record.Idms) != string(otherIdms) {
			t.Fatalf("second wrong password did not persist reprovisioned Idms: got len=%d", len(av2.Devices[0].Record.Idms))
		}

		// Obsolete generation must never downgrade stored Idms.
		nextGen = 1
		nextIdms = wantIdms
		if _, err = w2.Login(ctx, wire.LoginRequest{Email: "existing@example.test", Password: "wrong"}); !fault.Is(err, fault.PasswordRejected) {
			t.Fatalf("third wrong password login = %v, want password_rejected", err)
		}
		av3, err := w2.openAccountVault(ctx, anch, innerKey)
		if err != nil {
			t.Fatal(err)
		}
		if len(av3.Devices) != 1 || string(av3.Devices[0].Record.Idms) != string(otherIdms) {
			t.Fatalf("obsolete Idms generation downgraded stored Idms: got len=%d", len(av3.Devices[0].Record.Idms))
		}
	})

	t.Run("stageNew public email typo does not hijack existing account device", func(t *testing.T) {
		var active *Workspace
		var seenUuids [][16]byte
		wantIdms := syntheticIdmsForTest(0x55)
		apple := &provisioningApple{}
		apple.signIn = func(login, password string) (account.Session, error) {
			active.mu.Lock()
			st := active.stage
			active.mu.Unlock()
			rec, err := st.store.Load()
			if err != nil {
				return nil, err
			}
			seenUuids = append(seenUuids, rec.Uuid)
			if password == "wrong" {
				rec.IdmsGeneration = 2
				rec.Idms = append([]byte(nil), wantIdms...)
				if err := st.store.Save(rec); err != nil {
					return nil, err
				}
				return nil, applekit.ErrPasswordRejected
			}
			return signedSession{identity: account.Identity{Dsid: "556", Login: login, Name: "Existing"}}, nil
		}
		f := newFixture(t, true, apple)
		key1, _ := vault.RandomKey()
		w1, _, _, err := f.r.Admit(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		defer w1.Finish()
		rel1, _, err := w1.Acquire(ctx, key1)
		if err != nil {
			t.Fatal(err)
		}
		active = w1
		if _, err = w1.Login(ctx, wire.LoginRequest{Email: "real@example.test", Password: "right"}); err != nil {
			rel1()
			t.Fatal(err)
		}
		sv1, _, _ := w1.openSessionVault(ctx, key1)
		anch := sv1.Auth.AccountAnch
		innerKey := w1.innerKeyFor(sv1.Auth.AvInnerKey)
		defer clear(innerKey)
		existingUuid := seenUuids[0]
		rel1()

		key2, _ := vault.RandomKey()
		w2, _, _, err := f.r.Admit(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		defer w2.Finish()
		rel2, _, err := w2.Acquire(ctx, key2)
		if err != nil {
			t.Fatal(err)
		}
		defer rel2()
		active = w2
		if _, err = w2.Login(ctx, wire.LoginRequest{Email: "typo@example.test", Password: "wrong"}); !fault.Is(err, fault.PasswordRejected) {
			t.Fatalf("typo login = %v, want password_rejected", err)
		}
		if list, err := w2.ListDevices(ctx); err != nil || len(list.Items) != 0 {
			t.Fatalf("expected 0 guest devices after typo stageNew, got %+v err=%v", list.Items, err)
		}
		if _, err = w2.Login(ctx, wire.LoginRequest{Email: "real@example.test", Password: "right"}); err != nil {
			t.Fatalf("real login failed: %v", err)
		}
		if seenUuids[len(seenUuids)-1] != existingUuid {
			t.Fatalf("typo pendingNew hijacked existing account device: got %x want %x", seenUuids[len(seenUuids)-1], existingUuid)
		}
		av, err := w2.openAccountVault(ctx, anch, innerKey)
		if err != nil {
			t.Fatal(err)
		}
		if len(av.Devices) != 1 {
			t.Fatalf("expected 1 device in accountVault, got %d", len(av.Devices))
		}
		w2.mu.Lock()
		leftover := w2.pendingNew
		w2.mu.Unlock()
		if leftover != nil {
			t.Fatalf("expected pendingNew cleared after commit, got %+v", leftover)
		}
	})
}

func TestPerformWithAuthDoesNotHoldAccountLockAcrossAction(t *testing.T) {
	ctx := context.Background()
	apple := &provisioningApple{
		signIn: func(login, _ string) (account.Session, error) {
			return signedSession{identity: account.Identity{Dsid: "555", Login: login, Name: "Concurrent User"}}, nil
		},
		open: func(identity account.Identity) (account.Session, error) {
			return signedSession{identity: identity}, nil
		},
	}
	f := newFixture(t, true, apple)
	key, err := vault.RandomKey()
	if err != nil {
		t.Fatal(err)
	}
	w, _, _, err := f.r.Admit(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Finish()
	release, _, err := w.Acquire(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err = w.Login(ctx, wire.LoginRequest{Email: "lock@example.test", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	anch, _, innerKey := w.signedInAccount()
	defer clear(innerKey)

	entered := make(chan struct{})
	proceed := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- w.performWithAuth(ctx, func(*applekit.Authenticator, account.Session) error {
			close(entered)
			<-proceed
			return nil
		})
	}()
	<-entered

	// Acquire accountLock with a short timeout while action is blocked: must succeed immediately.
	lockCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	acctLock := w.r.accountLock(anch)
	if err := acctLock.Lock(lockCtx); err != nil {
		close(proceed)
		<-done
		t.Fatalf("accountLock was held across Apple action: %v", err)
	}
	extraRec, err := applekit.NewDeviceRecord()
	if err != nil {
		acctLock.Unlock()
		close(proceed)
		<-done
		t.Fatal(err)
	}
	av, err := w.openAccountVault(ctx, anch, innerKey)
	if err != nil {
		acctLock.Unlock()
		close(proceed)
		<-done
		t.Fatal(err)
	}
	av.Devices = append(av.Devices, vault.DeviceEntry{Id: "concurrent-dev", Record: extraRec, UpdatedAt: "2026-12-24T00:00:00Z"})
	if err := w.saveAccountVault(ctx, anch, innerKey, av); err != nil {
		acctLock.Unlock()
		close(proceed)
		<-done
		t.Fatal(err)
	}
	acctLock.Unlock()

	close(proceed)
	if err := <-done; err != nil {
		t.Fatalf("performWithAuth failed: %v", err)
	}
	after, err := w.openAccountVault(ctx, anch, innerKey)
	if err != nil {
		t.Fatal(err)
	}
	if findDeviceIndex(after.Devices, "concurrent-dev") < 0 {
		t.Fatalf("saveAfterCall clobbered concurrent accountVault update: %+v", after.Devices)
	}
}

func TestLocalSwitchToNewAccountDoesNotBorrowOldAccountDevice(t *testing.T) {
	ctx := context.Background()
	var w *Workspace
	apple := &provisioningApple{}
	apple.signIn = func(login, _ string) (account.Session, error) {
		if login == "alpha@example.test" {
			return signedSession{identity: account.Identity{Dsid: "1001", Login: login, Name: "Alpha"}}, nil
		}
		w.mu.Lock()
		st := w.stage
		w.mu.Unlock()
		rec, err := st.store.Load()
		if err != nil {
			return nil, err
		}
		rec.IdmsGeneration = 2
		rec.Idms = syntheticIdmsForTest(0x55)
		rec.Routing = 55
		if err := st.store.Save(rec); err != nil {
			return nil, err
		}
		return signedSession{identity: account.Identity{Dsid: "1002", Login: login, Name: "Beta"}}, nil
	}
	f := newFixture(t, false, apple)
	w = f.r.Local()
	release, locked, err := w.Acquire(ctx, f.r.localKey)
	if err != nil || locked {
		t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
	}
	defer release()

	if _, err = w.Login(ctx, wire.LoginRequest{Email: "alpha@example.test", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	alphaAnch, alphaDevId, _ := w.signedInAccount()
	alphaSpare, err := w.CreateDevice(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Plain Logout clears sv.DeviceId, so signing in as new account Beta creates a fresh device.
	if _, err = w.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Login(ctx, wire.LoginRequest{Email: "beta@example.test", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	betaAnch, betaDevId, _ := w.signedInAccount()
	if betaAnch == alphaAnch {
		t.Fatal("Beta reused Alpha's accountAnch")
	}
	if betaDevId == alphaDevId || betaDevId == alphaSpare.Id {
		t.Fatalf("Beta unexpectedly borrowed Alpha's device: %s", betaDevId)
	}

	// Explicitly activating alphaSpare pins it for the next login into Gamma.
	if _, err = w.ActivateDevice(ctx, alphaSpare.Id); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Login(ctx, wire.LoginRequest{Email: "gamma@example.test", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	_, gammaDevId, _ := w.signedInAccount()
	if gammaDevId != alphaSpare.Id {
		t.Fatalf("Gamma did not use explicitly pinned device: got %s want %s", gammaDevId, alphaSpare.Id)
	}
}

func TestMigrateLocalDevicePoolStartup(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, false, nil)
	nowText := "2026-12-25T10:00:00Z"

	recShared, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	recSharedOld := cloneDeviceRecord(recShared)
	recSharedNew := cloneDeviceRecord(recShared)
	recSharedNew.IdmsGeneration = 2
	recSharedNew.Idms = syntheticIdmsForTest(0x77)

	recA, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	recGuest, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}

	sealedAvA, err := vault.SealAccountVault(f.r.localKey, "anch-a", vault.AccountVault{
		Devices: []vault.DeviceEntry{
			{Id: "dev-a", Record: recA, UpdatedAt: "2026-12-25T09:00:00Z"},
			{Id: "dev-shared-old", Record: recSharedOld, UpdatedAt: "2026-12-25T10:00:00Z"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	sealedAvB, err := vault.SealAccountVault(f.r.localKey, "anch-b", vault.AccountVault{
		Devices: []vault.DeviceEntry{
			{Id: "dev-shared-new", Record: recSharedNew, UpdatedAt: "2026-12-25T11:00:00Z"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.conn.Exec("INSERT INTO accounts(anch,vault) VALUES('anch-a',?),('anch-b',?)", sealedAvA, sealedAvB); err != nil {
		t.Fatal(err)
	}
	// Signed-out session pointing to a stale account device.
	sealedSv, err := vault.SealSessionVault(f.r.localKey, db.LocalSessionId, vault.SessionVault{
		DeviceId: "dev-a",
		Devices:  []vault.DeviceEntry{{Id: "dev-guest", Record: recGuest, UpdatedAt: nowText}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.WriteSessionVault(ctx, db.LocalSessionId, sealedSv); err != nil {
		t.Fatal(err)
	}

	if err := f.r.migrateLocalDevicePool(ctx); err != nil {
		t.Fatalf("migrateLocalDevicePool failed: %v", err)
	}

	rawSv, err := f.s.ReadSessionVault(ctx, db.LocalSessionId)
	if err != nil {
		t.Fatal(err)
	}
	sv, err := vault.OpenSessionVault(f.r.localKey, db.LocalSessionId, rawSv)
	if err != nil {
		t.Fatal(err)
	}
	if sv.DeviceId != "" {
		t.Fatalf("stale signed-out account DeviceId should be cleared, got %q", sv.DeviceId)
	}
	if len(sv.Devices) != 3 {
		t.Fatalf("expected 3 deduped devices in pool, got %d: %+v", len(sv.Devices), sv.Devices)
	}
	for _, tc := range []struct {
		anch, wantLast string
	}{
		{"anch-a", "dev-shared-new"},
		{"anch-b", "dev-shared-new"},
	} {
		rawAv, err := f.s.ReadAccountVault(ctx, tc.anch)
		if err != nil {
			t.Fatal(err)
		}
		av, err := vault.OpenAccountVault(f.r.localKey, tc.anch, rawAv)
		if err != nil {
			t.Fatal(err)
		}
		if len(av.Devices) != 0 || av.LastDeviceId != tc.wantLast {
			t.Fatalf("account %s: got Devices=%d LastDeviceId=%q, want 0 and %q", tc.anch, len(av.Devices), av.LastDeviceId, tc.wantLast)
		}
	}
	// Second run is a clean no-op.
	if err := f.r.migrateLocalDevicePool(ctx); err != nil {
		t.Fatalf("second migrateLocalDevicePool failed: %v", err)
	}

	// Regression: when signed-out sv.DeviceId points to a pre-existing guest device whose UUID
	// collides with a newer account device, wasGuest must be checked before remap so sv.DeviceId
	// follows the surviving ID instead of being wiped.
	f2 := newFixture(t, false, nil)
	recCollide, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	recCollideOld := cloneDeviceRecord(recCollide)
	recCollideNew := cloneDeviceRecord(recCollide)
	recCollideNew.IdmsGeneration = 2
	recCollideNew.Idms = syntheticIdmsForTest(0x88)

	sealedAvC, err := vault.SealAccountVault(f2.r.localKey, "anch-c", vault.AccountVault{
		Devices: []vault.DeviceEntry{
			{Id: "dev-acct-new", Record: recCollideNew, UpdatedAt: "2026-12-25T12:00:00Z"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f2.conn.Exec("INSERT INTO accounts(anch,vault) VALUES('anch-c',?)", sealedAvC); err != nil {
		t.Fatal(err)
	}
	sealedSv2, err := vault.SealSessionVault(f2.r.localKey, db.LocalSessionId, vault.SessionVault{
		DeviceId: "dev-guest-old",
		Devices:  []vault.DeviceEntry{{Id: "dev-guest-old", Record: recCollideOld, UpdatedAt: "2026-12-25T10:00:00Z"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f2.s.WriteSessionVault(ctx, db.LocalSessionId, sealedSv2); err != nil {
		t.Fatal(err)
	}
	if err := f2.r.migrateLocalDevicePool(ctx); err != nil {
		t.Fatalf("collide migrateLocalDevicePool failed: %v", err)
	}
	rawSv2, err := f2.s.ReadSessionVault(ctx, db.LocalSessionId)
	if err != nil {
		t.Fatal(err)
	}
	sv2, err := vault.OpenSessionVault(f2.r.localKey, db.LocalSessionId, rawSv2)
	if err != nil {
		t.Fatal(err)
	}
	if sv2.DeviceId != "dev-acct-new" {
		t.Fatalf("pre-guest DeviceId should remap to surviving ID dev-acct-new, got %q", sv2.DeviceId)
	}
	if len(sv2.Devices) != 1 || sv2.Devices[0].Id != "dev-acct-new" {
		t.Fatalf("expected single surviving device dev-acct-new, got %+v", sv2.Devices)
	}
	rawAvC, err := f2.s.ReadAccountVault(ctx, "anch-c")
	if err != nil {
		t.Fatal(err)
	}
	avC, err := vault.OpenAccountVault(f2.r.localKey, "anch-c", rawAvC)
	if err != nil {
		t.Fatal(err)
	}
	if len(avC.Devices) != 0 || avC.LastDeviceId != "dev-acct-new" {
		t.Fatalf("account anch-c: got Devices=%d LastDeviceId=%q, want 0 and dev-acct-new", len(avC.Devices), avC.LastDeviceId)
	}

	// Regression: actively signed-in device must become LastDeviceId instead of a newer spare,
	// and Acquire must keep the active session intact after migration.
	f3 := newFixture(t, false, nil)
	recActive, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	recSpare, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	sealedAvD, err := vault.SealAccountVault(f3.r.localKey, "anch-d", vault.AccountVault{
		Devices: []vault.DeviceEntry{
			{Id: "dev-active", Record: recActive, UpdatedAt: "2026-12-25T10:00:00Z"},
			{Id: "dev-spare", Record: recSpare, UpdatedAt: "2026-12-25T12:00:00Z"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f3.conn.Exec("INSERT INTO accounts(anch,vault) VALUES('anch-d',?)", sealedAvD); err != nil {
		t.Fatal(err)
	}
	sealedSv3, err := vault.SealSessionVault(f3.r.localKey, db.LocalSessionId, vault.SessionVault{
		DeviceId: "dev-active",
		Auth: &vault.AuthState{
			AccountAnch: "anch-d",
			Dsid:        "400",
			Login:       "d@example.test",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f3.s.WriteSessionVault(ctx, db.LocalSessionId, sealedSv3); err != nil {
		t.Fatal(err)
	}
	if err := f3.r.migrateLocalDevicePool(ctx); err != nil {
		t.Fatalf("active migrateLocalDevicePool failed: %v", err)
	}
	rawSv3, err := f3.s.ReadSessionVault(ctx, db.LocalSessionId)
	if err != nil {
		t.Fatal(err)
	}
	sv3, err := vault.OpenSessionVault(f3.r.localKey, db.LocalSessionId, rawSv3)
	if err != nil {
		t.Fatal(err)
	}
	if sv3.Auth == nil || sv3.DeviceId != "dev-active" {
		t.Fatalf("expected active session on dev-active preserved, got Auth=%v DeviceId=%q", sv3.Auth, sv3.DeviceId)
	}
	rawAvD, err := f3.s.ReadAccountVault(ctx, "anch-d")
	if err != nil {
		t.Fatal(err)
	}
	avD, err := vault.OpenAccountVault(f3.r.localKey, "anch-d", rawAvD)
	if err != nil {
		t.Fatal(err)
	}
	if len(avD.Devices) != 0 || avD.LastDeviceId != "dev-active" {
		t.Fatalf("account anch-d: got Devices=%d LastDeviceId=%q, want 0 and dev-active", len(avD.Devices), avD.LastDeviceId)
	}
	rel3, locked3, err := f3.r.Local().Acquire(ctx, f3.r.localKey)
	if err != nil || locked3 {
		t.Fatalf("Acquire after migration = (locked=%t, err=%v)", locked3, err)
	}
	defer rel3()
	actor3 := f3.r.Local().Actor()
	if !actor3.SignedIn || actor3.Owner != "anch-d" {
		t.Fatalf("expected signed-in actor for anch-d after Acquire, got %+v", actor3)
	}
}

func TestLocalTypoStageNewDoesNotHijackExistingAccount(t *testing.T) {
	ctx := context.Background()
	var w *Workspace
	var seenUuids [][16]byte
	apple := &provisioningApple{}
	apple.signIn = func(login, password string) (account.Session, error) {
		w.mu.Lock()
		st := w.stage
		w.mu.Unlock()
		rec, err := st.store.Load()
		if err != nil {
			return nil, err
		}
		seenUuids = append(seenUuids, rec.Uuid)
		if password == "wrong" {
			rec.IdmsGeneration = 2
			rec.Idms = syntheticIdmsForTest(0x88)
			if err := st.store.Save(rec); err != nil {
				return nil, err
			}
			return nil, applekit.ErrPasswordRejected
		}
		return signedSession{identity: account.Identity{Dsid: "8001", Login: login, Name: "Real User"}}, nil
	}
	f := newFixture(t, false, apple)
	w = f.r.Local()
	release, locked, err := w.Acquire(ctx, f.r.localKey)
	if err != nil || locked {
		t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
	}
	defer release()

	if _, err = w.Login(ctx, wire.LoginRequest{Email: "real@example.test", Password: "right"}); err != nil {
		t.Fatal(err)
	}
	realDevUuid := seenUuids[0]
	if _, err = w.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	// Typo'd email triggers stageNew provisioning and fails password.
	if _, err = w.Login(ctx, wire.LoginRequest{Email: "rea1@example.test", Password: "wrong"}); !fault.Is(err, fault.PasswordRejected) {
		t.Fatalf("typo login = %v, want password_rejected", err)
	}
	// Fixing the email must still use real@example.test's LastDeviceId, not the typo's stageNew device,
	// and must discard pendingNew without leaving any orphan device in ListDevices.
	if _, err = w.Login(ctx, wire.LoginRequest{Email: "real@example.test", Password: "right"}); err != nil {
		t.Fatal(err)
	}
	if seenUuids[2] != realDevUuid {
		t.Fatalf("real account login was hijacked by typo stageNew device: got %x want %x", seenUuids[2], realDevUuid)
	}
	list, err := w.ListDevices(ctx)
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("expected exactly 1 device (no orphan from typo), got %+v err=%v", list.Items, err)
	}
	w.mu.Lock()
	leftover := w.pendingNew
	w.mu.Unlock()
	if leftover != nil {
		t.Fatalf("expected pendingNew cleared after commit, got %+v", leftover)
	}
}

func TestLocalStageNewReusesVerifiedPendingWithoutOrphan(t *testing.T) {
	ctx := context.Background()
	wantIdms := syntheticIdmsForTest(0x66)

	for _, tc := range []struct {
		name, firstEmail, secondEmail string
	}{
		{"wrong password retry", "fresh@example.test", "fresh@example.test"},
		{"new email typo corrected", "fres1@example.test", "fresh@example.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w *Workspace
			var seenUuids [][16]byte
			var seenIdms [][]byte
			apple := &provisioningApple{}
			apple.signIn = func(login, password string) (account.Session, error) {
				w.mu.Lock()
				st := w.stage
				w.mu.Unlock()
				rec, err := st.store.Load()
				if err != nil {
					return nil, err
				}
				seenUuids = append(seenUuids, rec.Uuid)
				seenIdms = append(seenIdms, append([]byte(nil), rec.Idms...))
				if password == "wrong" {
					rec.IdmsGeneration = 2
					rec.Idms = append([]byte(nil), wantIdms...)
					rec.Routing = 66
					if err := st.store.Save(rec); err != nil {
						return nil, err
					}
					return nil, applekit.ErrPasswordRejected
				}
				return signedSession{identity: account.Identity{Dsid: "8500", Login: login, Name: "Fresh User"}}, nil
			}
			f := newFixture(t, false, apple)
			w = f.r.Local()
			release, locked, err := w.Acquire(ctx, f.r.localKey)
			if err != nil || locked {
				t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
			}
			defer release()

			if _, err = w.Login(ctx, wire.LoginRequest{Email: tc.firstEmail, Password: "wrong"}); !fault.Is(err, fault.PasswordRejected) {
				t.Fatalf("first login = %v, want password_rejected", err)
			}
			// Must NOT pollute sv.Devices before login succeeds.
			if list, err := w.ListDevices(ctx); err != nil || len(list.Items) != 0 {
				t.Fatalf("expected 0 persisted devices after failed stageNew, got %+v err=%v", list.Items, err)
			}
			// Retry reuses the verified in-memory pendingNew device without re-provisioning.
			if _, err = w.Login(ctx, wire.LoginRequest{Email: tc.secondEmail, Password: "right"}); err != nil {
				t.Fatalf("second login failed: %v", err)
			}
			if len(seenUuids) != 2 || seenUuids[0] != seenUuids[1] || string(seenIdms[1]) != string(wantIdms) {
				t.Fatalf("second login did not reuse verified pendingNew device: uuids=%x idms_len=%d", seenUuids, len(seenIdms[1]))
			}
			list, err := w.ListDevices(ctx)
			if err != nil || len(list.Items) != 1 || !list.Items[0].Current || !list.Items[0].ModelLocked {
				t.Fatalf("expected exactly 1 current modelLocked device after commit, got %+v err=%v", list.Items, err)
			}
			w.mu.Lock()
			leftover := w.pendingNew
			w.mu.Unlock()
			if leftover != nil {
				t.Fatalf("expected pendingNew cleared after commit, got %+v", leftover)
			}
		})
	}
}

func TestLocalReassignedAliasDoesNotMutateCandidateDevice(t *testing.T) {
	ctx := context.Background()
	var w *Workspace
	var seenUuids [][16]byte
	apple := &provisioningApple{}
	apple.signIn = func(login, _ string) (account.Session, error) {
		w.mu.Lock()
		st := w.stage
		w.mu.Unlock()
		rec, err := st.store.Load()
		if err != nil {
			return nil, err
		}
		seenUuids = append(seenUuids, rec.Uuid)
		if len(seenUuids) == 1 {
			return signedSession{identity: account.Identity{Dsid: "9001", Login: login, Name: "Old Owner"}}, nil
		}
		return signedSession{identity: account.Identity{Dsid: "9002", Login: login, Name: "New Owner"}}, nil
	}
	f := newFixture(t, false, apple)
	w = f.r.Local()
	release, locked, err := w.Acquire(ctx, f.r.localKey)
	if err != nil || locked {
		t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
	}
	defer release()

	if _, err = w.Login(ctx, wire.LoginRequest{Email: "phone@example.test", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	oldAnch, oldDevId, _ := w.signedInAccount()
	if _, err = w.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Login(ctx, wire.LoginRequest{Email: "phone@example.test", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	newAnch, newDevId, _ := w.signedInAccount()
	if newAnch == oldAnch {
		t.Fatal("reassigned alias reused old accountAnch")
	}
	if newDevId == oldDevId {
		t.Fatalf("reassigned alias took old account's device %s", oldDevId)
	}
}

func seedLocalSession(t *testing.T, s *db.Db, w *Workspace, localKey []byte, cookies []applekit.SessionCookie) func() {
	t.Helper()
	ctx := context.Background()
	release, locked, err := w.Acquire(ctx, localKey)
	if err != nil || locked {
		t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
	}
	rec, err := applekit.NewDeviceRecord()
	if err != nil {
		release()
		t.Fatal(err)
	}
	anch := "synthetic-owner"
	devId := db.NewId()
	sealedAv, err := vault.SealAccountVault(localKey, anch, vault.AccountVault{
		LastDeviceId: devId,
	})
	if err != nil {
		release()
		t.Fatal(err)
	}
	sealedSv, err := vault.SealSessionVault(localKey, w.Id, vault.SessionVault{
		DeviceId: devId,
		Devices:  []vault.DeviceEntry{{Id: devId, Record: rec, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}},
		Auth: &vault.AuthState{
			PasswordToken: "synthetic-token",
			Login:         "alice@example.com",
			Dsid:          "10001",
			AccountAnch:   anch,
			Cookies:       cookies,
		},
	})
	if err != nil {
		release()
		t.Fatal(err)
	}
	if err := s.CommitLogin(ctx, db.LoginCommit{
		AccountAnch:  anch,
		AccountVault: sealedAv,
		SessionId:    w.Id,
		SessionVault: sealedSv,
	}); err != nil {
		release()
		t.Fatal(err)
	}
	release()
	release2, locked, err := w.Acquire(ctx, localKey)
	if err != nil || locked {
		t.Fatalf("Acquire after CommitLogin = (locked=%t, err=%v)", locked, err)
	}
	return release2
}

type failingOpenApple struct {
	err error
}

func (failingOpenApple) SignIn(context.Context, *applekit.Authenticator, string, string, string) (account.Session, error) {
	return nil, errors.New("not used")
}

func (a failingOpenApple) Open(*applekit.Authenticator, account.Identity, applekit.SessionSecrets, *http.Client) (account.Session, error) {
	return nil, a.err
}

func TestRefreshCatalogReportsSessionOpenInsteadOfCatalogSave(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := db.OpenWith(dir, db.OpenOptions{Public: false})
	if err != nil {
		t.Fatal(err)
	}
	type reportEvent struct {
		op  string
		err error
	}
	var mu sync.Mutex
	var events []reportEvent
	report := func(op string, err error) {
		mu.Lock()
		events = append(events, reportEvent{op: op, err: err})
		mu.Unlock()
	}
	wantErr := errors.New("invalid Apple session parameters")
	lib := library.New(s, func(context.Context, string) ([]byte, error) { return nil, errors.New("offline") }, report, false)
	r, err := New(context.Background(), Config{
		Public:     false,
		Apple:      failingOpenApple{err: wantErr},
		AllowLogin: func(string) bool { return true },
		Report:     report,
		Trace:      func(ctx context.Context) context.Context { return ctx },
	}, s, lib)
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); s.Close() })

	w := r.Local()
	defer seedLocalSession(t, s, w, r.localKey, nil)()

	if err := w.RefreshCatalog(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var status wire.CatalogStatus
	var catErr fault.Code
	for {
		w.mu.Lock()
		status, catErr = w.catalog.status, w.catalog.err
		w.mu.Unlock()
		if status != wire.CatalogLoading {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for catalog refresh")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status != wire.CatalogFailed || catErr != fault.StorageFailed {
		t.Fatalf("catalog state = (%s, %s), want (failed, storage_failed)", status, catErr)
	}

	mu.Lock()
	defer mu.Unlock()
	var sawOpen, sawCatalogSave bool
	for _, ev := range events {
		if ev.op == "session_open" && errors.Is(ev.err, wantErr) {
			sawOpen = true
		}
		if ev.op == "catalog_save" {
			sawCatalogSave = true
		}
	}
	if !sawOpen {
		t.Fatalf("expected session_open report with original error, got %+v", events)
	}
	if sawCatalogSave {
		t.Fatalf("unexpected catalog_save report for OpenSession failure: %+v", events)
	}
}

type captureCookiesApple struct {
	got applekit.SessionSecrets
}

func (captureCookiesApple) SignIn(context.Context, *applekit.Authenticator, string, string, string) (account.Session, error) {
	return nil, errors.New("not used")
}

func (a *captureCookiesApple) Open(_ *applekit.Authenticator, identity account.Identity, secrets applekit.SessionSecrets, _ *http.Client) (account.Session, error) {
	a.got = applekit.SessionSecrets{
		PasswordToken: secrets.PasswordToken,
		Cookies:       slices.Clone(secrets.Cookies),
	}
	return signedSession{identity: identity}, nil
}

func TestDropZeroedCookiesAndPerformWithAuth(t *testing.T) {
	valid := applekit.SessionCookie{
		Created: 1,
		URL:     "https://buy.itunes.apple.com/auth/login",
		Cookie:  http.Cookie{Name: "myacinfo", Value: "tok-cookie"},
	}
	malformed := applekit.SessionCookie{
		Created: 2,
		URL:     "not-a-url",
		Cookie:  http.Cookie{Name: "bad", Value: "val"},
	}
	cleaned, dropped := dropZeroedCookies([]applekit.SessionCookie{{}, valid, {}, malformed})
	if dropped != 2 || len(cleaned) != 2 {
		t.Fatalf("dropZeroedCookies = (len=%d, dropped=%d), want (2, 2)", len(cleaned), dropped)
	}
	if cleaned[0].Cookie.Name != "myacinfo" || cleaned[1].URL != "not-a-url" {
		t.Fatalf("unexpected cleaned cookies: %+v", cleaned)
	}

	apple := &captureCookiesApple{}
	f := newFixture(t, false, apple)
	w := f.r.Local()
	defer seedLocalSession(t, f.s, w, f.r.localKey, []applekit.SessionCookie{{}, valid, {}})()

	if err := w.perform(context.Background(), func(account.Session) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(apple.got.Cookies) != 1 || apple.got.Cookies[0].URL != valid.URL || apple.got.Cookies[0].Cookie.Name != valid.Cookie.Name {
		t.Fatalf("Apple.Open received cookies %+v, want only %+v", apple.got.Cookies, valid)
	}
}

func TestDeleteLocalDeviceClearsLastDeviceAcrossAccounts(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, false, nil)
	w := f.r.Local()
	release, locked, err := w.Acquire(ctx, f.r.localKey)
	if err != nil || locked {
		t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
	}
	defer release()

	created, err := w.CreateDevice(ctx)
	if err != nil {
		t.Fatal(err)
	}
	anchs := []string{"anch-one", "anch-two"}
	for _, anch := range anchs {
		sealedAv, err := vault.SealAccountVault(f.r.localKey, anch, vault.AccountVault{LastDeviceId: created.Id})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.conn.Exec("INSERT INTO accounts(anch,vault) VALUES(?,?)", anch, sealedAv); err != nil {
			t.Fatal(err)
		}
	}

	delCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := w.DeleteDevices(delCtx, []string{created.Id}); err != nil {
		t.Fatalf("DeleteDevices failed: %v", err)
	}
	for _, anch := range anchs {
		av, err := w.openAccountVault(ctx, anch, f.r.localKey)
		if err != nil {
			t.Fatal(err)
		}
		if av.LastDeviceId != "" {
			t.Fatalf("account %s still references deleted device %q", anch, av.LastDeviceId)
		}
	}
}

func TestPublicConcurrentAcquireLazyMigration(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true, nil)
	sessionKey, err := vault.RandomKey()
	if err != nil {
		t.Fatal(err)
	}
	innerKey, err := vault.RandomKey()
	if err != nil {
		t.Fatal(err)
	}
	dev, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	anch := "anch-lazy-race"
	devId := "dev-lazy-race"
	sessId := "sess-lazy-race"
	av := vault.AccountVault{
		Devices: []vault.DeviceEntry{{Id: devId, Record: dev, UpdatedAt: "2026-12-23T00:00:00Z"}},
	}
	sealedAv, err := vault.SealAccountVault(innerKey, anch, av)
	if err != nil {
		t.Fatal(err)
	}
	sv := vault.SessionVault{
		DeviceId: devId,
		Auth: &vault.AuthState{
			Login:       "race@example.test",
			Name:        "Race User",
			Dsid:        "990001",
			AccountAnch: anch,
			AvInnerKey:  innerKey,
		},
		DrmKeys: []vault.DrmKeyEntry{{
			Dsid:      990_001,
			UserId:    0x01020304,
			Label:     "race@example.test",
			Source:    wire.DrmSourceAuto,
			Keys:      []vault.DrmKeyModel{{KeyId: 3, ModelKey: [16]byte{3, 4, 5}}},
			UpdatedAt: "2026-12-23T00:00:00Z",
		}},
	}
	sealedSv, err := vault.SealSessionVault(sessionKey, sessId, sv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.conn.Exec("INSERT INTO accounts(anch,vault) VALUES(?,?)", anch, sealedAv); err != nil {
		t.Fatal(err)
	}
	if _, err := f.conn.Exec("INSERT INTO sessions(id,csrf,expires_at,vault) VALUES(?,?,?,?)", sessId, "csrf-race", time.Now().Add(time.Hour).Unix(), sealedSv); err != nil {
		t.Fatal(err)
	}

	w, err := f.r.workspace(ctx, sessId)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			release, locked, acqErr := w.Acquire(ctx, sessionKey)
			if acqErr != nil {
				errs <- acqErr
				return
			}
			if locked {
				errs <- errors.New("unexpected locked state")
				return
			}
			defer release()
			list, listErr := w.ListDrmKeys(ctx)
			if listErr != nil {
				errs <- listErr
				return
			}
			if len(list.Items) != 1 || list.Items[0].Dsid != "990001" {
				errs <- fmt.Errorf("expected migrated DRM key immediately after Acquire, got %+v", list.Items)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	afterSv, _, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterSv.DrmKeys) != 0 {
		t.Fatalf("expected sv.DrmKeys cleared after lazy migration, got %+v", afterSv.DrmKeys)
	}
	afterAv, err := w.openAccountVault(ctx, anch, innerKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterAv.DrmKeys) != 1 || afterAv.DrmKeys[0].Dsid != 990_001 {
		t.Fatalf("expected av.DrmKeys populated after lazy migration, got %+v", afterAv.DrmKeys)
	}
}
