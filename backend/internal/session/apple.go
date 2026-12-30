package session

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

const (
	signInTimeout  = 2 * time.Minute
	reauthInterval = time.Minute
)

type httpRoundTripper = http.RoundTripper

func (w *Workspace) call(ctx context.Context, action func(account.Session) error) error {
	return w.callWithAuth(ctx, func(_ *applekit.Authenticator, session account.Session) error {
		return action(session)
	})
}

func (w *Workspace) callWithAuth(ctx context.Context, action func(*applekit.Authenticator, account.Session) error) error {
	w.mu.Lock()
	hasIdentity, login := w.identity != nil, w.login
	w.mu.Unlock()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case !hasIdentity:
		return context.Canceled
	case login.required:
		return cmp.Or(login.err, fault.AppleUnavailable)
	}
	err := w.performWithAuth(ctx, action)
	if !errors.Is(err, applekit.ErrSessionExpired) || ctx.Err() != nil {
		return err
	}
	if reauthErr := w.trySilentReauth(ctx, err); reauthErr != nil {
		return reauthErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err = w.performWithAuth(ctx, action); errors.Is(err, applekit.ErrSessionExpired) {
		rawlog.Log("auth reauth code=%s still_expired=true error=%s", fault.ReauthenticationFailed, rawlog.Error(err))
		w.mu.Lock()
		w.login.required, w.login.err = true, fault.ReauthenticationFailed
		w.mu.Unlock()
		return fault.ReauthenticationFailed
	}
	if err == nil {
		rawlog.Log("auth reauth code=none still_expired=false error=none")
	} else {
		rawlog.Log("auth reauth code=%s still_expired=false error=%s", fault.Of(err), rawlog.Error(err))
	}
	return err
}

func (w *Workspace) trySilentReauth(ctx context.Context, triggerErr error) error {
	var known account.Identity
	w.mu.Lock()
	login := w.login
	hasIdentity := w.identity != nil
	if hasIdentity {
		known = *w.identity
		known.AvInnerKey = w.innerKeyFor(w.identity.AvInnerKey)
	}
	w.mu.Unlock()
	defer clear(known.AvInnerKey)
	if !hasIdentity {
		return context.Canceled
	}
	if login.required || login.busy || time.Now().Before(login.retryAfter) {
		rawlog.Log("auth reauth skipped required=%t busy=%t throttled=%t error=%s", login.required, login.busy, time.Now().Before(login.retryAfter), rawlog.Error(triggerErr))
		return cmp.Or(login.err, fault.AppleUnavailable)
	}
	password, e := w.rememberedPassword(ctx)
	if e != nil {
		w.r.cfg.Report("credentials_read", e)
		return fault.Of(e)
	}
	if password == "" {
		rawlog.Log("auth reauth triggered has_password=false error=%s", rawlog.Error(triggerErr))
		return triggerErr
	}
	rawlog.Log("auth reauth triggered has_password=true error=%s", rawlog.Error(triggerErr))
	endReauth := rawlog.Begin("auth reauth")
	w.setReauth(true)
	defer w.setReauth(false)
	authCtx, cancel := context.WithTimeout(ctx, signInTimeout)
	defer cancel()
	e = w.authenticate(authCtx, wire.LoginRequest{Email: known.Login, Password: password, Remember: true}, known.Dsid, &known)
	endReauth()
	if e != nil {
		code := account.LoginFailure(e)
		rawlog.Log("auth reauth code=%s still_expired=false error=%s", code, rawlog.Error(e))
		// Only Apple's explicit refusal asks the user; a network failure is retried later.
		if code == fault.TwoFactorRequired || code == fault.VerificationCodeUnavailable || code == fault.VerificationCodeLimit || code == fault.AppleAccountLocked || code == fault.AppleAccountSetupRequired || errors.Is(e, applekit.ErrCredentialsRejected) || errors.Is(e, applekit.ErrPasswordRejected) {
			w.mu.Lock()
			w.login.required, w.login.verification, w.login.err = true, code == fault.TwoFactorRequired || code == fault.VerificationCodeUnavailable || code == fault.VerificationCodeLimit, code
			w.mu.Unlock()
		}
		return code
	}
	return nil
}

func (w *Workspace) setReauth(busy bool) {
	w.mu.Lock()
	w.login.busy, w.login.retryAfter = busy, time.Now().Add(reauthInterval)
	w.mu.Unlock()
}

func (w *Workspace) perform(ctx context.Context, action func(account.Session) error) error {
	return w.performWithAuth(ctx, func(_ *applekit.Authenticator, session account.Session) error {
		return action(session)
	})
}

func dropZeroedCookies(cookies []applekit.SessionCookie) ([]applekit.SessionCookie, int) {
	if len(cookies) == 0 {
		return cookies, 0
	}
	cleaned := make([]applekit.SessionCookie, 0, len(cookies))
	dropped := 0
	for _, c := range cookies {
		if c.URL == "" && c.Created == 0 && c.Cookie.Name == "" {
			dropped++
			continue
		}
		cleaned = append(cleaned, c)
	}
	if dropped == 0 {
		return cookies, 0
	}
	return cleaned, dropped
}

func (w *Workspace) performWithAuth(ctx context.Context, action func(*applekit.Authenticator, account.Session) error) error {
	defer rawlog.Begin("apple call")()
	sessionKey := w.sessionKey()
	defer clear(sessionKey)
	if len(sessionKey) != vault.KeySize {
		return fault.SessionKeyRequired
	}
	w.mu.Lock()
	if w.identity == nil {
		w.mu.Unlock()
		return fault.SignInRequired
	}
	anch := w.identity.Anch
	deviceId := w.identity.DeviceId
	innerKey := w.innerKeyFor(w.identity.AvInnerKey)
	w.mu.Unlock()
	defer clear(innerKey)

	var deviceRec applekit.DeviceRecord
	if w.r.cfg.Public {
		acctLock := w.r.accountLock(anch)
		if err := acctLock.Lock(ctx); err != nil {
			return err
		}
		av, avErr := w.openAccountVault(ctx, anch, innerKey)
		if avErr != nil {
			acctLock.Unlock()
			w.r.cfg.Report("account_vault_open", avErr)
			return fault.Of(avErr)
		}
		idx := findDeviceIndex(av.Devices, deviceId)
		if idx < 0 {
			av.Clear()
			acctLock.Unlock()
			return applekit.ErrSessionExpired
		}
		deviceRec = cloneDeviceRecord(av.Devices[idx].Record)
		av.Clear()
		acctLock.Unlock()
	}

	w.sessionVaultMu.Lock()
	sv, hasVault, err := w.openSessionVault(ctx, sessionKey)
	w.sessionVaultMu.Unlock()
	if err != nil {
		w.r.cfg.Report("session_vault_open", err)
		return fault.Of(err)
	}
	defer sv.Clear()
	if !hasVault || sv.Auth == nil || sv.Auth.AccountAnch != anch {
		return fault.SignInRequired
	}
	if !w.r.cfg.Public {
		idx := findDeviceIndex(sv.Devices, deviceId)
		if idx < 0 {
			return applekit.ErrSessionExpired
		}
		deviceRec = cloneDeviceRecord(sv.Devices[idx].Record)
	}
	store := newMemoryDeviceStore(deviceRec, true)
	defer store.Clear()

	w.mu.Lock()
	epoch := w.accountCtx
	transport := w.transport
	var rt httpRoundTripper
	if transport != nil {
		rt = transport.Transport
	}
	w.mu.Unlock()

	auth, err := applekit.NewAuthenticator(applekit.AuthenticatorOptions{Store: store, Transport: rt})
	if err != nil {
		w.r.cfg.Report("authenticator_new", err)
		return fault.Of(err)
	}
	identity := account.Identity{
		Anch:       sv.Auth.AccountAnch,
		Dsid:       sv.Auth.Dsid,
		Login:      sv.Auth.Login,
		Name:       sv.Auth.Name,
		Parameters: sv.Auth.Parameters,
		DeviceId:   sv.DeviceId,
	}
	cookies, dropped := dropZeroedCookies(sv.Auth.Cookies)
	if dropped > 0 {
		defer clear(cookies)
		rawlog.Log("session open dropped zeroed_cookies=%d", dropped)
	}
	session, err := w.r.cfg.Apple.Open(auth, identity, applekit.SessionSecrets{PasswordToken: sv.Auth.PasswordToken, Cookies: cookies}, transport)
	if err != nil {
		w.r.cfg.Report("session_open", err)
		return fault.Of(err)
	}
	err = action(auth, session)
	saveErr := w.saveAfterCall(ctx, sessionKey, anch, innerKey, deviceId, auth, store, session, epoch)
	w.mu.Lock()
	if tr := account.Release(session); tr != nil {
		w.transport = tr
	}
	w.mu.Unlock()
	if saveErr != nil {
		w.r.cfg.Report("session_save", saveErr)
		return fault.Of(saveErr)
	}
	return err
}

func (w *Workspace) saveAfterCall(ctx context.Context, sessionKey []byte, anch string, innerKey []byte, deviceId string, auth *applekit.Authenticator, store *memoryDeviceStore, session account.Session, epoch context.Context) error {
	ctx = context.WithoutCancel(ctx)
	if w.r.cfg.Public {
		acctLock := w.r.accountLock(anch)
		if err := acctLock.Lock(ctx); err != nil {
			return err
		}
		defer acctLock.Unlock()
	}
	w.sessionVaultMu.Lock()
	defer w.sessionVaultMu.Unlock()

	w.mu.Lock()
	current := w.accountCtx == epoch && epoch.Err() == nil
	w.mu.Unlock()
	if !current {
		return nil
	}
	_ = account.Register(auth, session)

	sv, _, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		return err
	}
	defer sv.Clear()
	if sv.Auth == nil || sv.Auth.AccountAnch != anch {
		return nil
	}

	secrets, err := session.SessionSecrets()
	if err != nil {
		return err
	}
	defer func() {
		secrets.PasswordToken = ""
		clear(secrets.Cookies)
	}()

	params := session.SessionParameters()
	sv.Auth.PasswordToken = secrets.PasswordToken
	sv.Auth.Cookies = secrets.Cookies
	sv.Auth.Parameters = params
	nowText := time.Now().UTC().Format(time.RFC3339)
	if !w.r.cfg.Public {
		if idx := findDeviceIndex(sv.Devices, deviceId); idx >= 0 {
			mergeDeviceAt(sv.Devices, idx, store, nowText)
		}
		if err := w.saveSessionVault(ctx, sessionKey, sv); err != nil {
			return err
		}
	} else {
		sealedSv, err := vault.SealSessionVault(sessionKey, w.Id, sv)
		if err != nil {
			return err
		}
		av, err := w.openAccountVault(ctx, anch, innerKey)
		if err != nil {
			return err
		}
		defer av.Clear()
		if idx := findDeviceIndex(av.Devices, deviceId); idx >= 0 {
			mergeDeviceAt(av.Devices, idx, store, nowText)
		}
		sealedAv, err := vault.SealAccountVault(innerKey, anch, av)
		if err != nil {
			return err
		}
		if err := w.r.db.CommitAppleSave(ctx, anch, sealedAv, w.Id, sealedSv, false); err != nil {
			return err
		}
	}
	w.mu.Lock()
	if w.identity != nil && w.identity.Anch == anch {
		w.identity.Parameters = params
	}
	w.mu.Unlock()
	return nil
}

func (w *Workspace) passwordSaved() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.identity != nil && w.identity.PasswordSaved
}

func (w *Workspace) rememberedPassword(ctx context.Context) (string, error) {
	sessionKey := w.sessionKey()
	defer clear(sessionKey)
	if len(sessionKey) != vault.KeySize {
		return "", fault.SessionKeyRequired
	}
	sv, hasVault, err := w.openSessionVault(ctx, sessionKey)
	if err != nil || !hasVault || sv.Auth == nil {
		return "", err
	}
	pw := sv.Auth.Password
	sv.Clear()
	return pw, nil
}

func (w *Workspace) appleFailure(ctx context.Context, err error) fault.Code {
	var code fault.Code
	switch {
	case errors.As(err, &code):
		return code
	case applekit.IsPurchaseHistoryAuthentication(err):
		return fault.PurchaseHistoryAuthentication
	case !errors.Is(err, applekit.ErrSessionExpired):
		return fault.AppleUnavailable
	}
	w.mu.Lock()
	signedIn := w.identity != nil
	expiredAnch := ""
	if signedIn {
		expiredAnch = w.identity.Anch
		w.accountCancel()
		w.identity.Clear()
		w.identity = nil
		w.catalog.status, w.catalog.err = wire.CatalogFailed, fault.SessionExpired
		w.drm.autoCheckedDsid = ""
		w.drm.lastStatus = ""
		w.drm.lastError = ""
		w.clearLoginStageLocked()
	}
	w.mu.Unlock()
	if signedIn {
		sessionKey := w.sessionKey()
		defer clear(sessionKey)
		if len(sessionKey) == vault.KeySize {
			editErr := w.editSessionVault(context.WithoutCancel(ctx), sessionKey, func(sv *vault.SessionVault) (bool, error) {
				if sv.Auth == nil || sv.Auth.AccountAnch != expiredAnch {
					return false, nil
				}
				sv.ClearAuth(w.r.cfg.Public)
				if !w.r.cfg.Public {
					sv.DeviceId = ""
				}
				return true, nil
			})
			w.r.cfg.Report("session_expire", editErr)
		}
	}
	return fault.SessionExpired
}
