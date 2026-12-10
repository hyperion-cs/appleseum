package session

import (
	"context"
	"errors"
	"net/http"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/db"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/wire"
)

type additionalLogin struct {
	email  string
	device *db.Device
	auth   *applekit.Authenticator
}

func (w *Workspace) authenticateAdditional(ctx context.Context, input wire.LoginRequest) error {
	w.mu.Lock()
	pending := w.additional
	var transport http.RoundTripper
	if w.transport != nil {
		transport = w.transport.Transport
	}
	w.mu.Unlock()
	if input.Code == "" {
		deviceId, err := w.r.db.FindLoginDevice(ctx, account.NormalizeLogin(input.Email))
		if err != nil {
			return err
		}
		device := w.r.db.Device(deviceId, "")
		auth, err := applekit.NewAuthenticator(applekit.AuthenticatorOptions{Store: device, Transport: transport})
		if err != nil {
			return err
		}
		if _, err = auth.Device(); err != nil {
			return err
		}
		pending = &additionalLogin{email: account.NormalizeLogin(input.Email), device: device, auth: auth}
		w.mu.Lock()
		previous := w.additional
		w.additional = pending
		w.mu.Unlock()
		if previous != nil {
			previous.auth.CancelVerification()
		}
	} else if pending == nil || pending.email != account.NormalizeLogin(input.Email) {
		return fault.InvalidCredentials
	}

	deviceLock := w.r.deviceLock(pending.device.Id())
	if err := deviceLock.Lock(ctx); err != nil {
		return err
	}
	defer deviceLock.Unlock()
	session, err := w.r.cfg.Apple.SignIn(ctx, pending.auth, input.Email, input.Password, input.Code)
	if err != nil {
		if account.LoginFailure(err) != fault.TwoFactorRequired && !errors.Is(err, applekit.ErrVerificationCodeRejected) {
			w.clearAdditionalLogin(pending)
		}
		return err
	}
	if session == nil {
		w.clearAdditionalLogin(pending)
		return errors.New("Apple returned an empty account session")
	}
	if err = ctx.Err(); err != nil {
		account.Release(session)
		w.clearAdditionalLogin(pending)
		return err
	}

	w.mu.Lock()
	previousDevice, previousAuth := w.device, w.auth
	w.device, w.auth = pending.device, pending.auth
	w.mu.Unlock()
	if err = w.install(ctx, session, input, false); err != nil {
		account.Release(session)
		w.mu.Lock()
		if w.additional == pending {
			w.device, w.auth, w.additional = previousDevice, previousAuth, nil
		}
		w.mu.Unlock()
		pending.auth.CancelVerification()
		return err
	}
	pending.device.AttachSession(w.Id)
	w.mu.Lock()
	if w.additional == pending {
		w.additional = nil
	}
	w.mu.Unlock()
	return nil
}

func (w *Workspace) clearAdditionalLogin(pending *additionalLogin) {
	w.mu.Lock()
	if w.additional == pending {
		w.additional = nil
	}
	w.mu.Unlock()
	pending.auth.CancelVerification()
}

func (w *Workspace) cancelAdditionalLoginLocked() {
	if w.additional != nil {
		w.additional.auth.CancelVerification()
		w.additional = nil
	}
}

// CancelAccountAddition drops a pending verification challenge without signing
// out the currently active Apple account.
func (w *Workspace) CancelAccountAddition() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.login.busy {
		return fault.Busy
	}
	w.cancelAdditionalLoginLocked()
	return nil
}

// SwitchAccount activates a saved Apple account in this workspace. The account
// being left is saved with its own device and its App Store queue is paused.
func (w *Workspace) SwitchAccount(ctx context.Context, owner string) (wire.Account, error) {
	w.mu.Lock()
	if w.service || w.login.busy {
		w.mu.Unlock()
		return wire.Account{}, fault.Busy
	}
	if len(w.key) != account.KeySize {
		w.mu.Unlock()
		return wire.Account{}, fault.SessionKeyRequired
	}
	if w.identity != nil && w.identity.Owner == owner {
		result := AccountSummary(*w.identity)
		w.mu.Unlock()
		return result, nil
	}
	w.mu.Unlock()

	saved, err := w.r.db.SavedAccountIdentities(ctx, w.Id)
	if err != nil {
		return wire.Account{}, err
	}
	found := false
	for _, identity := range saved {
		if identity.Owner == owner {
			found = true
			break
		}
	}
	if !found {
		return wire.Account{}, fault.NotFound
	}

	w.mu.Lock()
	if w.service || w.login.busy {
		w.mu.Unlock()
		return wire.Account{}, fault.Busy
	}
	if len(w.key) != account.KeySize {
		w.mu.Unlock()
		return wire.Account{}, fault.SessionKeyRequired
	}
	if w.identity != nil && w.identity.Owner == owner {
		result := AccountSummary(*w.identity)
		w.mu.Unlock()
		return result, nil
	}
	w.cancelAdditionalLoginLocked()
	w.login.busy = true
	w.accountCancel()
	w.mu.Unlock()

	// Cancel the old account's work, then wait for its Apple operations to leave
	// before replacing the active session and authenticator.
	if err := w.apple.Lock(context.WithoutCancel(ctx)); err != nil {
		w.resumeAccountAfterSwitchFailure()
		return wire.Account{}, err
	}
	defer w.apple.Unlock()

	ctx = context.WithoutCancel(ctx)
	record, deviceId, err := w.r.db.SwitchAccount(ctx, w.Id, owner)
	if err != nil {
		w.resumeAccountAfterSwitchFailure()
		return wire.Account{}, err
	}

	w.mu.Lock()
	w.auth.CancelVerification()
	w.cancelOneTimeLocked()
	w.device = w.r.db.Device(deviceId, w.Id)
	err = w.renewAuthenticator()
	w.accountCtx, w.accountCancel = context.WithCancel(w.ctx)
	w.identity = &record.Identity
	w.login = loginState{}
	w.catalog = catalogState{status: catalogIdle}
	w.drm.autoCheckedOwner = ""
	w.wakeWorker()
	w.mu.Unlock()
	if err != nil {
		return wire.Account{}, err
	}
	return AccountSummary(record.Identity), nil
}

// A failed switch still needs a fresh account context because the old one was
// canceled before waiting for Apple operations to stop.
func (w *Workspace) resumeAccountAfterSwitchFailure() {
	w.mu.Lock()
	if w.accountCtx.Err() != nil {
		w.accountCtx, w.accountCancel = context.WithCancel(w.ctx)
	}
	w.login.busy = false
	w.mu.Unlock()
}
