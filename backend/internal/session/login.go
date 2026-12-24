package session

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/db"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

const (
	stageNew stageSource = iota
	stageGuest
	stageAccount
)

type stageSource int

type loginStage struct {
	source        stageSource
	store         *memoryDeviceStore
	auth          *applekit.Authenticator
	deviceId      string
	candidateAnch string
	login         string
	loginHash     []byte
	avOuterKey    []byte
	remember      bool
}

func (s *loginStage) clear() {
	if s == nil {
		return
	}
	if s.auth != nil {
		s.auth.CancelVerification()
		s.auth = nil
	}
	if s.store != nil {
		s.store.Clear()
		s.store = nil
	}
	clear(s.loginHash)
	clear(s.avOuterKey)
	s.loginHash = nil
	s.avOuterKey = nil
}

// Requires mu.
func (w *Workspace) clearLoginStageLocked() {
	if w.stage != nil {
		w.stage.clear()
		w.stage = nil
	}
}

// Requires mu.
func (w *Workspace) stagePending() bool {
	return w.stage != nil && w.stage.auth != nil && w.stage.auth.VerificationPending()
}

// LoginFailed carries Apple's diagnostic beside the code the client receives.
type LoginFailed struct {
	Code   fault.Code
	Detail string
}

func (e *LoginFailed) Error() string { return e.Detail }

func (e *LoginFailed) Unwrap() error { return e.Code }

// Login signs the workspace in: the service account by its startup password,
// an Apple account through Apple. It returns the account, or nil for the service.
func (w *Workspace) Login(ctx context.Context, input wire.LoginRequest) (*wire.Account, error) {
	input.Email = vault.NormalizeLogin(input.Email)
	if w.r.cfg.Public && input.Email == ServiceLogin {
		return nil, w.loginService(ctx, input.Password)
	}
	w.mu.Lock()
	switch {
	case w.service:
		w.mu.Unlock()
		return nil, fault.Busy
	case len(w.key) != vault.KeySize:
		w.mu.Unlock()
		return nil, fault.SessionKeyRequired
	case w.identity != nil && !w.login.required || w.login.busy:
		w.mu.Unlock()
		return nil, fault.Busy
	}
	w.login.busy = true
	w.mu.Unlock()
	defer func() { w.mu.Lock(); w.login.busy = false; w.mu.Unlock() }()
	if err := w.apple.Lock(ctx); err != nil {
		return nil, err
	}
	defer w.apple.Unlock()

	w.mu.Lock()
	verification := w.login.verification && input.Password == "" && input.Code != "" && w.identity != nil
	if verification {
		input.Email = w.identity.Login
	}
	w.mu.Unlock()
	if verification {
		var err error
		if input.Password, err = w.rememberedPassword(ctx); err != nil {
			return nil, err
		}
		input.Remember = true
	}
	if input.Email == "" || input.Password == "" {
		return nil, fault.InvalidCredentials
	}
	if !w.r.cfg.AllowLogin(input.Email) {
		return nil, fault.RateLimited
	}
	ctx, cancel := context.WithTimeout(w.r.cfg.Trace(ctx), signInTimeout)
	defer cancel()
	defer context.AfterFunc(w.ctx, cancel)()
	err := w.authenticate(ctx, input, "", nil)
	if err == nil {
		rawlog.Log("auth login verification=%t has_code=%t remember=%t code=none error=none", verification, input.Code != "", input.Remember)
		summary := AccountSummary(*w.currentIdentity())
		return &summary, nil
	}
	code := account.LoginFailure(err)
	rawlog.Log("auth login verification=%t has_code=%t remember=%t code=%s error=%s", verification, input.Code != "", input.Remember, code, rawlog.Error(err))
	if code == fault.TwoFactorRequired {
		return nil, code
	}
	w.mu.Lock()
	if verification && !errors.Is(err, applekit.ErrVerificationCodeRejected) {
		w.login.verification = false
	}
	if w.login.required {
		w.login.err = code
	}
	w.mu.Unlock()
	var diagnostic *applekit.LoginError
	if errors.As(err, &diagnostic) {
		return nil, &LoginFailed{Code: code, Detail: diagnostic.Error()}
	}
	return nil, code
}

func (w *Workspace) currentIdentity() *account.Identity {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.identity
}

func (w *Workspace) loginService(ctx context.Context, password string) error {
	if !w.r.cfg.AllowLogin(ServiceLogin) {
		return fault.RateLimited
	}
	if !w.r.serviceLogin(password) {
		return fault.PasswordRejected
	}
	w.mu.Lock()
	busy := w.identity != nil || w.login.busy
	w.mu.Unlock()
	if busy {
		return fault.Busy
	}
	if err := w.r.db.LoginService(ctx, w.Id); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clearLoginStageLocked()
	w.service = true
	return nil
}

func (w *Workspace) resolveLoginDevice(ctx context.Context, st *loginStage, known *account.Identity, sessionKey []byte) (applekit.DeviceRecord, bool, error) {
	pickFromAccount := func(anch string, innerKey []byte, preferredId string) (applekit.DeviceRecord, bool) {
		av, avErr := w.openAccountVault(ctx, anch, innerKey)
		if avErr != nil {
			return applekit.DeviceRecord{}, false
		}
		defer av.Clear()
		if len(av.Devices) == 0 {
			return applekit.DeviceRecord{}, false
		}
		idx := -1
		if preferredId != "" {
			idx = findDeviceIndex(av.Devices, preferredId)
		}
		if idx < 0 {
			idx = latestDeviceIndex(av.Devices)
		}
		st.source = stageAccount
		st.deviceId = av.Devices[idx].Id
		st.candidateAnch = anch
		return cloneDeviceRecord(av.Devices[idx].Record), true
	}

	if known != nil {
		// Automatic silent re-auth already knows anch, avInnerKey, and deviceId: skip Argon2id.
		innerKey := w.innerKeyFor(known.AvInnerKey)
		rec, ok := pickFromAccount(known.Anch, innerKey, known.DeviceId)
		clear(innerKey)
		if ok {
			return rec, true, nil
		}
	} else {
		sv, _, err := w.openSessionVault(ctx, sessionKey)
		if err != nil {
			return applekit.DeviceRecord{}, false, err
		}
		defer sv.Clear()

		salt, params := w.r.db.Kdf()
		loginHash, avOuterKey, err := vault.DeriveLogin(ctx, vault.DomainLogin, st.login, salt, params)
		if err != nil {
			return applekit.DeviceRecord{}, false, err
		}
		st.loginHash = loginHash
		st.avOuterKey = avOuterKey

		// Keep a guest device the user explicitly created/imported before login.
		if sv.DeviceId != "" {
			if idx := findDeviceIndex(sv.GuestDevices, sv.DeviceId); idx >= 0 {
				st.source = stageGuest
				st.deviceId = sv.GuestDevices[idx].Id
				return cloneDeviceRecord(sv.GuestDevices[idx].Record), false, nil
			}
		}

		anch, sealedInner, lookupErr := w.r.db.LookupLoginKey(ctx, loginHash)
		if lookupErr != nil && !fault.Is(lookupErr, fault.NotFound) {
			return applekit.DeviceRecord{}, false, lookupErr
		}
		if lookupErr == nil {
			if innerKey, openErr := vault.OpenInnerKey(avOuterKey, anch, sealedInner); openErr == nil {
				rec, ok := pickFromAccount(anch, innerKey, sv.DeviceId)
				clear(innerKey)
				if ok {
					return rec, true, nil
				}
			}
		}
	}

	rec, err := applekit.NewDeviceRecord()
	if err != nil {
		return applekit.DeviceRecord{}, false, err
	}
	st.deviceId = db.NewId()
	return rec, false, nil
}

func (w *Workspace) prepareStage(ctx context.Context, login string, remember bool, known *account.Identity) (*loginStage, error) {
	sessionKey := w.sessionKey()
	defer clear(sessionKey)
	if len(sessionKey) != vault.KeySize {
		return nil, fault.SessionKeyRequired
	}
	st := &loginStage{login: login, remember: remember}
	baseRec, hasBaseline, err := w.resolveLoginDevice(ctx, st, known, sessionKey)
	if err != nil {
		st.clear()
		return nil, err
	}

	var onSave func(applekit.DeviceRecord) error
	if st.source == stageGuest || st.source == stageNew {
		onSave = func(rec applekit.DeviceRecord) error {
			return w.saveStagedDevice(st, rec)
		}
	}
	st.store = newMemoryDeviceStoreWithSave(baseRec, hasBaseline, onSave)
	var transport httpRoundTripper
	w.mu.Lock()
	if w.transport != nil {
		transport = w.transport.Transport
	}
	w.mu.Unlock()
	auth, err := applekit.NewAuthenticator(applekit.AuthenticatorOptions{Store: st.store, Transport: transport})
	if err != nil {
		st.clear()
		return nil, err
	}
	if _, err := auth.Device(); err != nil {
		st.clear()
		return nil, err
	}
	st.auth = auth
	return st, nil
}

func (w *Workspace) saveStagedDevice(st *loginStage, rec applekit.DeviceRecord) error {
	defer clear(rec.Idms)
	defer clear(rec.Amd)
	if st.source != stageGuest && st.source != stageNew {
		return nil
	}
	sessionKey := w.sessionKey()
	defer clear(sessionKey)
	if len(sessionKey) != vault.KeySize {
		return fault.SessionKeyRequired
	}
	return w.editSessionVault(context.WithoutCancel(w.ctx), sessionKey, func(sv *vault.SessionVault) (bool, error) {
		if sv.Auth != nil {
			return false, nil
		}
		nowText := time.Now().UTC().Format(time.RFC3339)
		idx := findDeviceIndex(sv.GuestDevices, st.deviceId)
		if idx < 0 {
			idx = findDeviceIndexByUuid(sv.GuestDevices, rec.Uuid)
		}
		if idx >= 0 {
			sv.GuestDevices[idx].Record = cloneDeviceRecord(rec)
			sv.GuestDevices[idx].UpdatedAt = nowText
		} else if st.source == stageNew {
			sv.GuestDevices = append(sv.GuestDevices, vault.DeviceEntry{
				Id:        st.deviceId,
				Record:    cloneDeviceRecord(rec),
				UpdatedAt: nowText,
			})
			if sv.DeviceId == "" || (w.r.cfg.Public && !hasDevice(sv.GuestDevices, sv.DeviceId)) {
				sv.DeviceId = st.deviceId
			}
		} else {
			return false, nil
		}
		return true, nil
	})
}

// authenticate signs in on the staged device (copy-on-write) and commits atomically on success.
func (w *Workspace) authenticate(ctx context.Context, input wire.LoginRequest, expectedDsid string, known *account.Identity) error {
	var st *loginStage
	if input.Code != "" {
		w.mu.Lock()
		if w.stage != nil && w.stage.auth != nil && w.stage.login == input.Email {
			st = w.stage
		}
		w.mu.Unlock()
	}
	if st == nil {
		var err error
		st, err = w.prepareStage(ctx, input.Email, input.Remember, known)
		if err != nil {
			return err
		}
		w.mu.Lock()
		w.clearLoginStageLocked()
		w.stage = st
		w.mu.Unlock()
	}
	dropStage := func() {
		w.mu.Lock()
		if w.stage == st {
			w.clearLoginStageLocked()
		}
		w.mu.Unlock()
	}

	session, err := w.r.cfg.Apple.SignIn(ctx, st.auth, input.Email, input.Password, input.Code)
	if err != nil {
		if !errors.Is(err, applekit.ErrTwoFactorRequired) && !errors.Is(err, applekit.ErrVerificationCodeRejected) && !errors.Is(err, applekit.ErrVerificationCodeUnavailable) && !errors.Is(err, applekit.ErrVerificationCodeLimit) {
			dropStage()
		}
		return err
	}
	if session == nil || expectedDsid != "" && session.OwnerId() != expectedDsid {
		dropStage()
		return errors.New("unexpected Apple account")
	}
	if err = ctx.Err(); err != nil {
		dropStage()
		return err
	}
	return w.install(ctx, session, st, input, known)
}

type loginCommitData struct {
	sessionKey    []byte
	dsidHash      []byte
	dsidOuterKey  []byte
	emailHash     []byte
	emailOuterKey []byte
	password      string
	loginName     string
	secrets       applekit.SessionSecrets
}

func (w *Workspace) install(ctx context.Context, session account.Session, st *loginStage, input wire.LoginRequest, known *account.Identity) (err error) {
	automatic := known != nil
	defer func() { w.r.cfg.Report("login_save", err) }()
	ctx = context.WithoutCancel(ctx)
	sessionKey := w.sessionKey()
	defer clear(sessionKey)
	if len(sessionKey) != vault.KeySize {
		return fault.SessionKeyRequired
	}
	password := ""
	if automatic || st.remember || input.Remember {
		password = input.Password
	}
	secrets, err := session.SessionSecrets()
	if err != nil {
		return err
	}
	defer func() {
		secrets.PasswordToken = ""
		clear(secrets.Cookies)
	}()

	dsid := session.OwnerId()
	acct := session.Account()
	data := loginCommitData{
		sessionKey: sessionKey,
		password:   password,
		loginName:  cmp.Or(acct.Email, st.login),
		secrets:    secrets,
	}
	if !automatic {
		salt, kdfParams := w.r.db.Kdf()
		data.dsidHash, data.dsidOuterKey, err = vault.DeriveLogin(ctx, vault.DomainDsid, dsid, salt, kdfParams)
		if err != nil {
			return err
		}
		defer clear(data.dsidOuterKey)
		// Derive the secondary email envelope before taking any lock so Argon2id never holds dsidLock/acctLock/sessionVaultMu.
		canonEmail := vault.NormalizeLogin(acct.Email)
		if canonEmail != "" && canonEmail != st.login {
			data.emailHash, data.emailOuterKey, err = vault.DeriveLogin(ctx, vault.DomainLogin, canonEmail, salt, kdfParams)
			if err != nil {
				return err
			}
			defer clear(data.emailOuterKey)
		}
	}
	if err = w.commitLogin(ctx, session, st, known, data); err != nil {
		return err
	}
	if !automatic {
		w.startDrmFetch(dsid, cmp.Or(data.loginName, acct.Name), true)
	}
	return nil
}

func (w *Workspace) resolveCommitAccount(ctx context.Context, known *account.Identity, data loginCommitData) (anch string, innerKey []byte, existing bool, err error) {
	if known != nil {
		return known.Anch, w.innerKeyFor(known.AvInnerKey), true, nil
	}
	existingAnch, existingSealedInner, lookupErr := w.r.db.LookupLoginKey(ctx, data.dsidHash)
	if lookupErr != nil && !fault.Is(lookupErr, fault.NotFound) {
		return "", nil, false, lookupErr
	}
	if lookupErr == nil {
		openedInner, openErr := vault.OpenInnerKey(data.dsidOuterKey, existingAnch, existingSealedInner)
		if openErr != nil {
			return "", nil, false, openErr
		}
		return existingAnch, openedInner, true, nil
	}
	anch = db.NewId()
	if w.r.cfg.Public {
		innerKey, err = vault.RandomKey()
		if err != nil {
			return "", nil, false, err
		}
		return anch, innerKey, false, nil
	}
	return anch, append([]byte(nil), w.r.localKey...), false, nil
}

// mergeLoginDevices merges the staged device into av and transfers all sv.GuestDevices (dedup by Apple Uuid).
// If this login belonged to a different account than candidateAnch (e.g. reassigned phone),
// keep candidateAnch completely untouched and give this entry a fresh Id in actualAnch.
func mergeLoginDevices(av *vault.AccountVault, sv *vault.SessionVault, st *loginStage, actualAnch, nowText string) (string, error) {
	activeDeviceId := st.deviceId
	stagedRec, _ := st.store.Load()
	reassigned := st.source == stageAccount && st.candidateAnch != "" && st.candidateAnch != actualAnch
	if reassigned {
		if len(av.Devices) > 0 {
			activeDeviceId = av.Devices[latestDeviceIndex(av.Devices)].Id
		} else {
			freshRec, err := applekit.NewDeviceRecord()
			if err != nil {
				return "", err
			}
			activeDeviceId = db.NewId()
			av.Devices = append(av.Devices, vault.DeviceEntry{
				Id:        activeDeviceId,
				Record:    freshRec,
				UpdatedAt: nowText,
			})
		}
	} else if idx := findDeviceIndexByUuid(av.Devices, stagedRec.Uuid); idx >= 0 {
		merged, changed := st.store.mergeInto(av.Devices[idx].Record)
		if changed {
			av.Devices[idx].Record = merged
			av.Devices[idx].UpdatedAt = nowText
		}
		activeDeviceId = av.Devices[idx].Id
	} else if idx := findDeviceIndex(av.Devices, activeDeviceId); idx >= 0 {
		merged, _ := st.store.mergeInto(av.Devices[idx].Record)
		av.Devices[idx].Record = merged
		av.Devices[idx].UpdatedAt = nowText
	} else {
		av.Devices = append(av.Devices, vault.DeviceEntry{
			Id:        activeDeviceId,
			Record:    cloneDeviceRecord(stagedRec),
			UpdatedAt: nowText,
		})
	}

	for _, guest := range sv.GuestDevices {
		if idx := findDeviceIndexByUuid(av.Devices, guest.Record.Uuid); idx >= 0 {
			if st.source == stageGuest && guest.Id == st.deviceId {
				// Already merged from stagedRec above.
				activeDeviceId = av.Devices[idx].Id
			}
			continue
		}
		av.Devices = append(av.Devices, guest.Clone())
	}
	return activeDeviceId, nil
}

// buildLoginEnvelopes builds login/DSID envelopes pointing to actualAnch and wrapping actualInnerKey.
func buildLoginEnvelopes(actualAnch string, actualInnerKey []byte, st *loginStage, data loginCommitData) ([]db.LoginEnvelope, error) {
	envelopes := make([]db.LoginEnvelope, 0, 3)
	appendEnv := func(hash, outerKey []byte) error {
		if len(hash) == 0 || len(outerKey) == 0 {
			return nil
		}
		sealedInner, err := vault.SealInnerKey(outerKey, actualAnch, actualInnerKey)
		if err != nil {
			return err
		}
		envelopes = append(envelopes, db.LoginEnvelope{
			Hash:             hash,
			Anch:             actualAnch,
			SealedAvInnerKey: sealedInner,
		})
		return nil
	}
	if err := appendEnv(data.dsidHash, data.dsidOuterKey); err != nil {
		return nil, err
	}
	if err := appendEnv(st.loginHash, st.avOuterKey); err != nil {
		return nil, err
	}
	if err := appendEnv(data.emailHash, data.emailOuterKey); err != nil {
		return nil, err
	}
	return envelopes, nil
}

func (w *Workspace) commitLogin(ctx context.Context, session account.Session, st *loginStage, known *account.Identity, data loginCommitData) error {
	automatic := known != nil
	dsid := session.OwnerId()
	acct := session.Account()
	params := session.SessionParameters()

	if !automatic {
		// Serialize concurrent first-ever logins for the same DSID so both browsers reuse one accountAnch.
		dsidLock := w.r.dsidLock(dsid)
		if err := dsidLock.Lock(ctx); err != nil {
			return err
		}
		defer dsidLock.Unlock()
	}

	actualAnch, actualInnerKey, existingAccount, err := w.resolveCommitAccount(ctx, known, data)
	if err != nil {
		return err
	}
	defer clear(actualInnerKey)

	acctLock := w.r.accountLock(actualAnch)
	if err := acctLock.Lock(ctx); err != nil {
		return err
	}
	defer acctLock.Unlock()

	var av vault.AccountVault
	if existingAccount {
		av, err = w.openAccountVault(ctx, actualAnch, actualInnerKey)
		if err != nil && !fault.Is(err, fault.NotFound) {
			return err
		}
	}
	defer av.Clear()

	w.sessionVaultMu.Lock()
	defer w.sessionVaultMu.Unlock()

	sv, _, err := w.openSessionVault(ctx, data.sessionKey)
	if err != nil {
		return err
	}
	defer sv.Clear()

	nowText := time.Now().UTC().Format(time.RFC3339)
	activeDeviceId, err := mergeLoginDevices(&av, &sv, st, actualAnch, nowText)
	if err != nil {
		return err
	}
	sealedAv, err := vault.SealAccountVault(actualInnerKey, actualAnch, av)
	if err != nil {
		return err
	}

	// Automatic re-auth reuses existing envelopes without running Argon2id.
	var envelopes []db.LoginEnvelope
	if !automatic {
		envelopes, err = buildLoginEnvelopes(actualAnch, actualInnerKey, st, data)
		if err != nil {
			return err
		}
	}

	var storedInner []byte
	if w.r.cfg.Public {
		storedInner = append([]byte(nil), actualInnerKey...)
	}
	ephemeral := !automatic && !st.remember && data.password == ""
	if automatic {
		w.mu.Lock()
		if w.identity != nil {
			ephemeral = w.identity.Ephemeral
		}
		w.mu.Unlock()
	}
	sv.DeviceId = activeDeviceId
	sv.GuestDevices = nil
	sv.Auth = &vault.AuthState{
		Password:      data.password,
		PasswordToken: data.secrets.PasswordToken,
		Cookies:       data.secrets.Cookies,
		Parameters:    params,
		Login:         data.loginName,
		Name:          acct.Name,
		Dsid:          dsid,
		AccountAnch:   actualAnch,
		AvInnerKey:    storedInner,
		Ephemeral:     ephemeral,
	}
	sealedSv, err := vault.SealSessionVault(data.sessionKey, w.Id, sv)
	if err != nil {
		return err
	}

	w.mu.Lock()
	previous := w.identity
	cancelDownloads := previous != nil && previous.Anch != actualAnch
	w.mu.Unlock()

	if err = w.r.db.CommitLogin(ctx, db.LoginCommit{
		AccountAnch:     actualAnch,
		AccountVault:    sealedAv,
		Envelopes:       envelopes,
		SessionId:       w.Id,
		SessionVault:    sealedSv,
		CancelDownloads: cancelDownloads,
	}); err != nil {
		return err
	}

	newIdentity := &account.Identity{
		Anch:          actualAnch,
		Dsid:          dsid,
		Login:         data.loginName,
		Name:          acct.Name,
		Parameters:    params,
		DeviceId:      activeDeviceId,
		PasswordSaved: data.password != "",
		Ephemeral:     ephemeral,
		AvInnerKey:    append([]byte(nil), actualInnerKey...),
	}

	w.mu.Lock()
	if !automatic {
		w.accountCancel()
		w.accountCtx, w.accountCancel = context.WithCancel(w.ctx)
		w.catalog = catalogState{status: catalogIdle}
		w.login.retryAfter = time.Time{}
	}
	if w.identity != nil {
		w.identity.Clear()
	}
	w.identity = newIdentity
	w.login.required, w.login.verification, w.login.err = false, false, ""
	if w.stage == st {
		w.clearLoginStageLocked()
	}
	if transport := account.Release(session); transport != nil {
		w.transport = transport
	}
	w.wakeWorker()
	w.mu.Unlock()
	return nil
}

// Logout signs the account out and cancels its downloads.
// In public mode, the browser session ends too while accounts.vault remains intact.
func (w *Workspace) Logout(ctx context.Context) (ended bool, err error) {
	defer func() {
		rawlog.Log("auth logout ended=%t error=%s", ended, rawlog.Error(err))
	}()
	w.mu.Lock()
	if w.login.busy {
		w.mu.Unlock()
		return false, fault.Busy
	}
	w.accountCancel()
	w.mu.Unlock()
	if err = w.apple.Lock(context.WithoutCancel(ctx)); err != nil {
		return false, err
	}
	defer w.apple.Unlock()
	ctx = context.WithoutCancel(ctx)
	if w.r.cfg.Public {
		if err = func() error {
			w.sessionVaultMu.Lock()
			defer w.sessionVaultMu.Unlock()
			if err := w.r.db.ExpirePublicSession(ctx, w.Id); err != nil {
				return err
			}
			w.mu.Lock()
			w.clearAccountStateLocked()
			w.mu.Unlock()
			return nil
		}(); err != nil {
			return false, err
		}
		w.r.remove(w)
		w.r.retire(w)
		return true, nil
	}

	sessionKey := w.sessionKey()
	defer clear(sessionKey)
	if err = func() error {
		w.sessionVaultMu.Lock()
		defer w.sessionVaultMu.Unlock()
		if len(sessionKey) == vault.KeySize {
			sv, _, openErr := w.openSessionVault(ctx, sessionKey)
			if openErr != nil {
				return openErr
			}
			sv.ClearAuth(false)
			sealed, sealErr := vault.SealSessionVault(sessionKey, w.Id, sv)
			sv.Clear()
			if sealErr != nil {
				return sealErr
			}
			if err := w.r.db.UpdateSessionVaultAndCancel(ctx, w.Id, sealed); err != nil {
				return err
			}
		}
		w.mu.Lock()
		w.clearAccountStateLocked()
		w.mu.Unlock()
		return nil
	}(); err != nil {
		return false, err
	}
	return false, nil
}
