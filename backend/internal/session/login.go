package session

import (
	"cmp"
	"context"
	"errors"
	"slices"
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
	source            stageSource
	store             *memoryDeviceStore
	auth              *applekit.Authenticator
	deviceId          string
	candidateAnch     string
	candidateInnerKey []byte
	login             string
	loginHash         []byte
	avOuterKey        []byte
	remember          bool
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
	clear(s.candidateInnerKey)
	clear(s.loginHash)
	clear(s.avOuterKey)
	s.candidateInnerKey = nil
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
		return w.currentAccountSummary(), nil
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

func (w *Workspace) currentAccountSummary() *wire.Account {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.identity == nil {
		return nil
	}
	summary := AccountSummary(*w.identity)
	return &summary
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

func (w *Workspace) pickPublicAccountDevice(ctx context.Context, st *loginStage, anch string, innerKey []byte, preferredId string) (applekit.DeviceRecord, bool) {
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
	if idx < 0 && av.LastDeviceId != "" {
		idx = findDeviceIndex(av.Devices, av.LastDeviceId)
	}
	if idx < 0 {
		idx = latestDeviceIndex(av.Devices)
	}
	st.source = stageAccount
	st.deviceId = av.Devices[idx].Id
	st.candidateAnch = anch
	clear(st.candidateInnerKey)
	st.candidateInnerKey = append([]byte(nil), innerKey...)
	return cloneDeviceRecord(av.Devices[idx].Record), true
}

func (w *Workspace) resolveKnownDevice(ctx context.Context, st *loginStage, known *account.Identity, sessionKey []byte) (applekit.DeviceRecord, bool, error) {
	if !w.r.cfg.Public {
		sv, _, err := w.openSessionVault(ctx, sessionKey)
		if err != nil {
			return applekit.DeviceRecord{}, false, err
		}
		defer sv.Clear()
		if idx := findDeviceIndex(sv.Devices, known.DeviceId); idx >= 0 {
			st.source = stageAccount
			st.deviceId = sv.Devices[idx].Id
			st.candidateAnch = known.Anch
			return cloneDeviceRecord(sv.Devices[idx].Record), true, nil
		}
		return applekit.DeviceRecord{}, false, nil
	}
	// Automatic silent re-auth already knows anch, avInnerKey, and deviceId: skip Argon2id.
	innerKey := w.innerKeyFor(known.AvInnerKey)
	defer clear(innerKey)
	rec, ok := w.pickPublicAccountDevice(ctx, st, known.Anch, innerKey, known.DeviceId)
	return rec, ok, nil
}

func (w *Workspace) pickAccountLoginDevice(ctx context.Context, st *loginStage, anch string, avOuterKey, sealedInner []byte, sv vault.SessionVault) (applekit.DeviceRecord, bool) {
	if !w.r.cfg.Public {
		av, avErr := w.openAccountVault(ctx, anch, w.r.localKey)
		if avErr != nil {
			return applekit.DeviceRecord{}, false
		}
		lastId := av.LastDeviceId
		av.Clear()
		if lastId == "" {
			return applekit.DeviceRecord{}, false
		}
		idx := findDeviceIndex(sv.Devices, lastId)
		if idx < 0 {
			return applekit.DeviceRecord{}, false
		}
		st.source = stageAccount
		st.deviceId = sv.Devices[idx].Id
		st.candidateAnch = anch
		return cloneDeviceRecord(sv.Devices[idx].Record), true
	}
	innerKey, openErr := vault.OpenInnerKey(avOuterKey, anch, sealedInner)
	if openErr != nil {
		return applekit.DeviceRecord{}, false
	}
	defer clear(innerKey)
	return w.pickPublicAccountDevice(ctx, st, anch, innerKey, sv.DeviceId)
}

func (w *Workspace) resolveLoginDevice(ctx context.Context, st *loginStage, known *account.Identity, sessionKey []byte) (applekit.DeviceRecord, bool, error) {
	if known != nil {
		rec, ok, err := w.resolveKnownDevice(ctx, st, known, sessionKey)
		if err != nil || ok {
			return rec, ok, err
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

		// Keep a guest/pinned device the user explicitly created, imported, or activated before login.
		if sv.DeviceId != "" {
			if idx := findDeviceIndex(sv.Devices, sv.DeviceId); idx >= 0 {
				st.source = stageGuest
				st.deviceId = sv.Devices[idx].Id
				return cloneDeviceRecord(sv.Devices[idx].Record), true, nil
			}
		}

		anch, sealedInner, lookupErr := w.r.db.LookupLoginKey(ctx, loginHash)
		if lookupErr != nil && !fault.Is(lookupErr, fault.NotFound) {
			return applekit.DeviceRecord{}, false, lookupErr
		}
		if lookupErr == nil {
			if rec, ok := w.pickAccountLoginDevice(ctx, st, anch, avOuterKey, sealedInner, sv); ok {
				return rec, true, nil
			}
		}
	}

	w.mu.Lock()
	if w.pendingNew != nil {
		st.source = stageNew
		st.deviceId = w.pendingNew.id
		rec := cloneDeviceRecord(w.pendingNew.record)
		w.mu.Unlock()
		return rec, false, nil
	}
	w.mu.Unlock()

	rec, err := applekit.NewDeviceRecord()
	if err != nil {
		return applekit.DeviceRecord{}, false, err
	}
	st.source = stageNew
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

	onSave := func(rec applekit.DeviceRecord) error {
		return w.saveStagedDevice(st, rec)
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

func mergeStagedDeviceIdms(devices []vault.DeviceEntry, id string, rec applekit.DeviceRecord) bool {
	idx := findDeviceIndex(devices, id)
	if idx < 0 {
		idx = findDeviceIndexByUuid(devices, rec.Uuid)
	}
	if idx < 0 || !applekit.MergeIdmsProvisioning(&devices[idx].Record, rec) {
		return false
	}
	devices[idx].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return true
}

func (w *Workspace) saveStagedDevice(st *loginStage, rec applekit.DeviceRecord) error {
	defer clear(rec.Idms)
	defer clear(rec.Amd)
	switch st.source {
	case stageNew:
		// Keep a GrandSlam-verified stageNew device in memory until commitLogin
		// so failed/typo'd attempts never leave orphan devices or hijack sv.DeviceId,
		// while still avoiding re-provisioning on retry.
		w.mu.Lock()
		w.clearPendingNewLocked()
		w.pendingNew = &pendingNewDevice{
			id:     st.deviceId,
			record: cloneDeviceRecord(rec),
		}
		w.mu.Unlock()
		return nil
	case stageAccount:
		if len(rec.Idms) == 0 || st.store.idmsMatches(rec) {
			return nil
		}
		bgCtx := context.WithoutCancel(w.ctx)
		if w.r.cfg.Public {
			if st.candidateAnch == "" || len(st.candidateInnerKey) != vault.KeySize {
				return nil
			}
			acctLock := w.r.accountLock(st.candidateAnch)
			if err := acctLock.Lock(bgCtx); err != nil {
				return err
			}
			defer acctLock.Unlock()
			av, err := w.openAccountVault(bgCtx, st.candidateAnch, st.candidateInnerKey)
			if err != nil {
				return err
			}
			defer av.Clear()
			if !mergeStagedDeviceIdms(av.Devices, st.deviceId, rec) {
				return nil
			}
			return w.saveAccountVault(bgCtx, st.candidateAnch, st.candidateInnerKey, av)
		}
		sessionKey := w.sessionKey()
		defer clear(sessionKey)
		if len(sessionKey) != vault.KeySize {
			return fault.SessionKeyRequired
		}
		return w.editSessionVault(bgCtx, sessionKey, func(sv *vault.SessionVault) (bool, error) {
			return mergeStagedDeviceIdms(sv.Devices, st.deviceId, rec), nil
		})
	case stageGuest:
		sessionKey := w.sessionKey()
		defer clear(sessionKey)
		if len(sessionKey) != vault.KeySize {
			return fault.SessionKeyRequired
		}
		return w.editSessionVault(context.WithoutCancel(w.ctx), sessionKey, func(sv *vault.SessionVault) (bool, error) {
			if sv.Auth != nil {
				return false, nil
			}
			idx := findDeviceIndex(sv.Devices, st.deviceId)
			if idx < 0 {
				idx = findDeviceIndexByUuid(sv.Devices, rec.Uuid)
			}
			if idx < 0 {
				return false, nil
			}
			sv.Devices[idx].Record = cloneDeviceRecord(rec)
			sv.Devices[idx].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			return true, nil
		})
	default:
		return nil
	}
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
	hbCreds       applekit.HeartbeatCredentials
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

	var handlesFetcher account.LoginHandlesFetcher
	var hbCreds applekit.HeartbeatCredentials
	if source, ok := w.r.cfg.Apple.(account.HeartbeatSource); ok {
		hbCreds = source.HeartbeatCredentials(session)
	}
	if !automatic {
		if source, ok := w.r.cfg.Apple.(account.LoginHandlesSource); ok {
			handlesFetcher = source.TakeLoginHandlesFetcher(session)
		}
	}
	defer func() {
		if handlesFetcher != nil {
			handlesFetcher.Clear()
		}
		hbCreds = applekit.HeartbeatCredentials{}
	}()

	dsid := session.OwnerId()
	acct := session.Account()
	canonEmail := vault.NormalizeLogin(acct.Email)
	data := loginCommitData{
		sessionKey: sessionKey,
		password:   password,
		loginName:  cmp.Or(canonEmail, st.login),
		secrets:    secrets,
		hbCreds:    hbCreds,
	}
	defer func() {
		data.hbCreds = applekit.HeartbeatCredentials{}
	}()
	if !automatic {
		salt, kdfParams := w.r.db.Kdf()
		data.dsidHash, data.dsidOuterKey, err = vault.DeriveLogin(ctx, vault.DomainDsid, dsid, salt, kdfParams)
		if err != nil {
			return err
		}
		defer clear(data.dsidOuterKey)
		// Derive the secondary email envelope before taking any lock so Argon2id never holds dsidLock/acctLock/sessionVaultMu.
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
		if handlesFetcher != nil {
			w.startUserInfoSync(handlesFetcher, st.login, canonEmail)
			handlesFetcher = nil
		}
		if data.hbCreds.Adsid != "" && data.hbCreds.HbToken != "" {
			w.startDeviceNameReport(data.hbCreds)
		}
		label := cmp.Or(data.loginName, acct.Name)
		w.mu.Lock()
		w.drm.autoCheckedDsid = dsid
		w.mu.Unlock()
		w.maybeStartAutoDrmFetch(ctx, dsid, label)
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

func mergeDeviceAt(entries []vault.DeviceEntry, idx int, store *memoryDeviceStore, nowText string) {
	merged, changed := store.mergeInto(entries[idx].Record)
	if changed {
		entries[idx].Record = merged
		entries[idx].UpdatedAt = nowText
	}
}

// mergeStagedDevice merges st's device into devices (deduped by Apple Uuid).
// When the login resolved to a different account than candidateAnch (e.g. reassigned phone),
// leave candidateAnch's device untouched and pick preferredLastId (if present) or a fresh device.
func mergeStagedDevice(devices *[]vault.DeviceEntry, preferredLastId string, allowLatestFallback bool, st *loginStage, actualAnch, nowText string) (string, error) {
	activeDeviceId := st.deviceId
	stagedRec, _ := st.store.Load()
	reassigned := st.source == stageAccount && st.candidateAnch != "" && st.candidateAnch != actualAnch
	if reassigned {
		if preferredLastId != "" && hasDevice(*devices, preferredLastId) {
			return preferredLastId, nil
		}
		if allowLatestFallback && len(*devices) > 0 {
			return (*devices)[latestDeviceIndex(*devices)].Id, nil
		}
		freshRec, err := applekit.NewDeviceRecord()
		if err != nil {
			return "", err
		}
		activeDeviceId = db.NewId()
		*devices = append(*devices, vault.DeviceEntry{
			Id:        activeDeviceId,
			Record:    freshRec,
			UpdatedAt: nowText,
		})
		return activeDeviceId, nil
	}
	idx := findDeviceIndexByUuid(*devices, stagedRec.Uuid)
	if idx < 0 {
		idx = findDeviceIndex(*devices, activeDeviceId)
	}
	if idx >= 0 {
		mergeDeviceAt(*devices, idx, st.store, nowText)
		return (*devices)[idx].Id, nil
	}
	*devices = append(*devices, vault.DeviceEntry{
		Id:        activeDeviceId,
		Record:    cloneDeviceRecord(stagedRec),
		UpdatedAt: nowText,
	})
	return activeDeviceId, nil
}

// mergeLoginDevices merges the staged device into av and transfers all sv.Devices (dedup by Apple Uuid).
func mergeLoginDevices(av *vault.AccountVault, sv *vault.SessionVault, st *loginStage, actualAnch, nowText string) (string, error) {
	activeDeviceId, err := mergeStagedDevice(&av.Devices, av.LastDeviceId, true, st, actualAnch, nowText)
	if err != nil {
		return "", err
	}
	for _, guest := range sv.Devices {
		if idx := findDeviceIndexByUuid(av.Devices, guest.Record.Uuid); idx >= 0 {
			if st.source == stageGuest && guest.Id == st.deviceId {
				// Already merged from stagedRec above.
				activeDeviceId = av.Devices[idx].Id
			}
			continue
		}
		av.Devices = append(av.Devices, guest.Clone())
	}
	av.LastDeviceId = activeDeviceId
	return activeDeviceId, nil
}

// mergeLocalLoginDevice merges the staged device into the shared local sv.Devices pool
// without clearing other devices and records activeDeviceId in av.LastDeviceId.
func mergeLocalLoginDevice(sv *vault.SessionVault, av *vault.AccountVault, st *loginStage, actualAnch, nowText string) (string, error) {
	activeDeviceId, err := mergeStagedDevice(&sv.Devices, av.LastDeviceId, false, st, actualAnch, nowText)
	if err != nil {
		return "", err
	}
	av.LastDeviceId = activeDeviceId
	av.Devices = nil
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
	var activeDeviceId string
	if w.r.cfg.Public {
		activeDeviceId, err = mergeLoginDevices(&av, &sv, st, actualAnch, nowText)
		if err == nil && len(sv.DrmKeys) > 0 {
			if sv.Auth != nil && sv.Auth.AccountAnch == actualAnch {
				mergeDrmKeysInto(&av.DrmKeys, sv.DrmKeys)
			}
			clearDrmEntries(sv.DrmKeys)
			sv.DrmKeys = nil
		}
	} else {
		activeDeviceId, err = mergeLocalLoginDevice(&sv, &av, st, actualAnch, nowText)
	}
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
	initialLogins := mergeLogins(acct.Email, st.login)
	if sv.Auth != nil && sv.Auth.AccountAnch == actualAnch && len(sv.Auth.Logins) > 0 {
		initialLogins = mergeLogins(append([]string{acct.Email, st.login}, sv.Auth.Logins...)...)
	}
	if automatic {
		w.mu.Lock()
		if w.identity != nil {
			ephemeral = w.identity.Ephemeral
		}
		w.mu.Unlock()
	}
	sv.DeviceId = activeDeviceId
	if w.r.cfg.Public {
		sv.Devices = nil
	}
	sv.Auth = &vault.AuthState{
		Password:      data.password,
		PasswordToken: data.secrets.PasswordToken,
		Cookies:       data.secrets.Cookies,
		Parameters:    params,
		Login:         data.loginName,
		Logins:        slices.Clone(initialLogins),
		Name:          acct.Name,
		Dsid:          dsid,
		Adsid:         data.hbCreds.Adsid,
		HbToken:       data.hbCreds.HbToken,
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
		Logins:        slices.Clone(initialLogins),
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
		w.userInfoRunning = false
	}
	if w.identity != nil {
		w.identity.Clear()
	}
	w.identity = newIdentity
	w.login.required, w.login.verification, w.login.err = false, false, ""
	if w.stage == st {
		w.clearLoginStageLocked()
	}
	w.clearPendingNewLocked()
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
			sv.DeviceId = ""
			err := w.endSessionVaultLocked(ctx, sessionKey, sv)
			sv.Clear()
			return err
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
