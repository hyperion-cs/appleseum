package session

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/wire"
)

type deviceNameApple struct {
	mu          sync.Mutex
	creds       applekit.HeartbeatCredentials
	reportErr   error
	reportErrs  []error
	calls       []string
	callCreds   []applekit.HeartbeatCredentials
	signInCalls int
}

func (a *deviceNameApple) set(fn func(*deviceNameApple)) {
	a.mu.Lock()
	fn(a)
	a.mu.Unlock()
}

func (a *deviceNameApple) SignIn(_ context.Context, device *applekit.Authenticator, login, _, _ string) (account.Session, error) {
	if _, err := device.Device(); err != nil {
		return nil, err
	}
	a.set(func(s *deviceNameApple) { s.signInCalls++ })
	return fakeUserInfoSession{dsid: "987654321", login: login, email: "alice@example.test"}, nil
}

func (a *deviceNameApple) Open(_ *applekit.Authenticator, identity account.Identity, secrets applekit.SessionSecrets, _ *http.Client) (account.Session, error) {
	return fakeUserInfoSession{dsid: identity.Dsid, login: identity.Login, email: identity.Login, secrets: secrets}, nil
}

func (a *deviceNameApple) HeartbeatCredentials(_ account.Session) applekit.HeartbeatCredentials {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.creds
}

func (a *deviceNameApple) ReportDeviceName(_ context.Context, device *applekit.Authenticator, creds applekit.HeartbeatCredentials, machineName string) (string, int64, error) {
	prof, err := device.Device()
	if err != nil {
		return "", 0, err
	}
	name := cmp.Or(machineName, prof.MachineName)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, name)
	a.callCreds = append(a.callCreds, creds)
	if len(a.reportErrs) > 0 {
		err := a.reportErrs[0]
		a.reportErrs = a.reportErrs[1:]
		return name, 0, err
	}
	return name, 86_400_000, a.reportErr
}

func waitDeviceNameIdle(t *testing.T, w *Workspace) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		w.mu.Lock()
		leases, workerLease := w.leases, w.workerLease
		w.mu.Unlock()
		want := 1
		if workerLease {
			want = 2
		}
		if leases <= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for background device name sync")
}

func TestDeviceNameSyncAndRename(t *testing.T) {
	for _, public := range []bool{false, true} {
		mode := "local"
		if public {
			mode = "public"
		}
		t.Run(mode, func(t *testing.T) {
			apple := &deviceNameApple{creds: applekit.HeartbeatCredentials{Adsid: "adsid-1", HbToken: "hb-1"}}
			f := newFixture(t, public, apple)
			ctx := context.Background()

			openWs := func(sid string) (*Workspace, func()) {
				if public {
					w, _, rel := unlockPublicWorkspace(t, f, sid)
					return w, rel
				}
				w := f.r.Local()
				rel, locked, err := w.Acquire(ctx, f.r.localKey)
				if err != nil || locked {
					t.Fatalf("Acquire = (locked=%t, err=%v)", locked, err)
				}
				return w, rel
			}
			loginAndWait := func(w *Workspace, remember bool) {
				t.Helper()
				if _, err := w.Login(ctx, wire.LoginRequest{Email: "alice@example.test", Password: "pw", Remember: remember}); err != nil {
					t.Fatal(err)
				}
				waitDeviceNameIdle(t, w)
			}
			reopen := func(w *Workspace, sid string) *Workspace {
				t.Helper()
				if _, err := w.Logout(ctx); err != nil {
					t.Fatal(err)
				}
				if !public {
					return w
				}
				nw, rel := openWs(sid)
				t.Cleanup(rel)
				return nw
			}

			w, release := openWs("s1")
			defer release()

			// Signed-out rename fails with SignInRequired.
			created, err := w.CreateDevice(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.RenameDevice(ctx, created.Id, wire.RenameDeviceRequest{Name: "Early"}); !fault.Is(err, fault.SignInRequired) {
				t.Fatalf("signed-out RenameDevice err = %v, want SignInRequired", err)
			}

			// First login fails postdata once -> SyncedName remains empty.
			apple.set(func(a *deviceNameApple) { a.reportErr = errors.New("apple temporary error") })
			loginAndWait(w, true)
			list, err := w.ListDevices(ctx)
			if err != nil || len(list.Items) != 1 || !list.Items[0].CanRename {
				t.Fatalf("unexpected device list after login: (%+v, %v)", list.Items, err)
			}
			active := list.Items[0]

			// Re-login after logout retries background sync and succeeds.
			w = reopen(w, "s2")
			apple.set(func(a *deviceNameApple) { a.reportErr, a.calls = nil, nil })
			loginAndWait(w, true)
			apple.mu.Lock()
			if len(apple.calls) != 1 || apple.calls[0] != active.DefMachineName {
				apple.mu.Unlock()
				t.Fatalf("first successful sync calls = %v, want [%s]", apple.calls, active.DefMachineName)
			}
			apple.mu.Unlock()

			// Third login skips background sync because SyncedName is already set.
			w = reopen(w, "s3")
			apple.set(func(a *deviceNameApple) { a.calls = nil })
			loginAndWait(w, true)
			apple.mu.Lock()
			if len(apple.calls) != 0 {
				apple.mu.Unlock()
				t.Fatalf("expected skipped sync on subsequent login, got calls=%v", apple.calls)
			}
			apple.mu.Unlock()

			// Non-active device cannot be renamed.
			spare, err := w.CreateDevice(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.RenameDevice(ctx, spare.Id, wire.RenameDeviceRequest{Name: "Spare"}); !fault.Is(err, fault.ActionUnavailable) {
				t.Fatalf("non-active RenameDevice err = %v, want ActionUnavailable", err)
			}

			// Canceled request returns Canceled instead of DeviceRenameFailed.
			canceledCtx, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := w.RenameDevice(canceledCtx, active.Id, wire.RenameDeviceRequest{Name: "Canceled"}); !fault.Is(err, fault.Canceled) {
				t.Fatalf("canceled RenameDevice err = %v, want Canceled", err)
			}

			// Rename failure preserves old name, returns DeviceRenameFailed, and keeps session active.
			apple.set(func(a *deviceNameApple) { a.reportErr, a.calls = errors.New("boom"), nil })
			if _, err := w.RenameDevice(ctx, active.Id, wire.RenameDeviceRequest{Name: "My Studio Mac"}); !fault.Is(err, fault.DeviceRenameFailed) {
				t.Fatalf("failed RenameDevice err = %v, want DeviceRenameFailed", err)
			}
			if !w.Actor().SignedIn {
				t.Fatal("failed RenameDevice should not sign out the account")
			}

			// Manual rename succeeds and persists custom name.
			apple.set(func(a *deviceNameApple) { a.reportErr, a.calls = nil, nil })
			renamed, err := w.RenameDevice(ctx, active.Id, wire.RenameDeviceRequest{Name: "My Studio Mac"})
			if err != nil || renamed.MachineName != "My Studio Mac" || renamed.DefMachineName != active.DefMachineName || !renamed.CanRename {
				t.Fatalf("RenameDevice = (%+v, %v)", renamed, err)
			}

			// Unchanged name is a no-op (no Apple call).
			apple.set(func(a *deviceNameApple) { a.calls = nil })
			if noop, err := w.RenameDevice(ctx, active.Id, wire.RenameDeviceRequest{Name: "My Studio Mac"}); err != nil || noop.MachineName != "My Studio Mac" {
				t.Fatalf("noop rename = (%+v, %v)", noop, err)
			}
			apple.mu.Lock()
			if len(apple.calls) != 0 {
				apple.mu.Unlock()
				t.Fatalf("expected no Apple call for unchanged name, got %v", apple.calls)
			}
			apple.mu.Unlock()

			// Expired HbToken triggers silent re-auth and succeeds with fresh creds.
			var beforeSignIns int
			apple.set(func(a *deviceNameApple) {
				a.creds = applekit.HeartbeatCredentials{Adsid: "adsid-2", HbToken: "hb-2"}
				a.reportErrs = []error{applekit.ErrSessionExpired}
				a.calls, a.callCreds = nil, nil
				beforeSignIns = a.signInCalls
			})
			reset, err := w.RenameDevice(ctx, active.Id, wire.RenameDeviceRequest{Name: "   "})
			if err != nil || reset.MachineName != active.DefMachineName {
				t.Fatalf("reset RenameDevice = (%+v, %v), want %q", reset, err, active.DefMachineName)
			}
			apple.mu.Lock()
			if apple.signInCalls != beforeSignIns+1 || len(apple.callCreds) != 2 || apple.callCreds[1].HbToken != "hb-2" {
				apple.mu.Unlock()
				t.Fatalf("expected silent reauth with fresh hb-2, signIns=%d->%d callCreds=%+v", beforeSignIns, apple.signInCalls, apple.callCreds)
			}
			apple.mu.Unlock()

			// Expired HbToken without saved password triggers re-auth flow without wiping the account.
			w = reopen(w, "s4")
			loginAndWait(w, false)
			apple.set(func(a *deviceNameApple) { a.reportErr = applekit.ErrSessionExpired })
			if _, err := w.RenameDevice(ctx, active.Id, wire.RenameDeviceRequest{Name: "NoPasswordMac"}); !fault.Is(err, fault.ReauthenticationFailed) {
				t.Fatalf("expired HbToken without saved password err = %v, want ReauthenticationFailed", err)
			}
			if !w.Actor().SignedIn {
				t.Fatal("expired HbToken without saved password must not sign out the account")
			}
			state, err := w.State(ctx, false)
			if err != nil || state.Auth.State != wire.AuthPassword || state.Auth.Error != "" {
				t.Fatalf("unexpected auth state after rename reauth failure: (%+v, %v)", state.Auth, err)
			}
		})
	}
}
