package session

import (
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/db"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/hosting"
	"appleseum/backend/internal/library"
	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

const (
	catalogIdle = wire.CatalogIdle
)

// Workspace is the server side of one browser session: its Apple account,
// pending sign-in stage, catalog refresh state, DRM fetch state, and download worker.
type Workspace struct {
	r      *Registry
	Id     string
	csrf   string
	ctx    context.Context
	cancel context.CancelFunc
	// Admitted requests and background work; release waits for both.
	wg sync.WaitGroup
	// One Apple operation at a time: sign-in, refresh, versions, download licensing, device changes.
	// Strict lock order: apple (or oneTimeLock) -> dsidLock -> accountLock -> sessionVaultMu -> mu.
	apple          lock
	oneTimeLock    lock
	sessionVaultMu sync.Mutex
	wake           chan struct{}
	Exports        library.Exports

	mu               sync.Mutex
	service          bool
	identity         *account.Identity
	accountCtx       context.Context
	accountCancel    context.CancelFunc
	login            loginState
	stage            *loginStage
	pendingNew       *pendingNewDevice
	catalog          catalogState
	drm              drmState
	userInfoRunning  bool
	deviceNameCancel context.CancelFunc
	deviceNameGen    uint64
	oneTime          oneTimeDrmState
	oneTimeEpoch     uint64
	oneTimeCancel    context.CancelFunc
	// key holds sessionKey (or local.key) while requests or background work lease it.
	key          []byte
	leases       int
	vaultChecked bool
	workerLease  bool
	transport    *http.Client
	requests     int
	lastRequest  time.Time
}

type pendingNewDevice struct {
	id     string
	record applekit.DeviceRecord
}

type loginState struct {
	busy, required, verification bool
	err                          fault.Code
	retryAfter                   time.Time
}

type catalogState struct {
	status   wire.CatalogStatus
	progress float64
	err      fault.Code
}

// Actor is who makes a request, read once when the request starts.
// Owner is the opaque accountAnch (used for SQL ownership/scoping).
type Actor struct {
	Owner     string
	Dsid      string
	Login     string
	SignedIn  bool
	Service   bool
	Public    bool
	Shared    bool
	Ephemeral bool
}

func (w *Workspace) Csrf() string { return w.csrf }

func (w *Workspace) Actor() Actor {
	w.mu.Lock()
	defer w.mu.Unlock()
	actor := Actor{Service: w.service, Public: w.r.cfg.Public, Shared: w.r.cfg.SharedLibrary}
	if w.identity != nil {
		actor.Owner = w.identity.Anch
		actor.Dsid = w.identity.Dsid
		actor.Login = w.identity.Login
		actor.SignedIn = true
		actor.Ephemeral = w.identity.Ephemeral
	}
	return actor
}

func (a Actor) Scope() db.Scope {
	return db.Scope{Owner: a.Owner, Public: a.Public, Service: a.Service, SharedLibrary: a.Shared}
}

func (a Actor) Library() bool { return !a.Public || a.SignedIn || a.Service }

func (a Actor) HostingOwner() hosting.Owner {
	switch {
	case !a.Public:
		return hosting.Owner{Id: db.LocalOwnerId}
	case a.Service:
		return hosting.Owner{Id: db.ServiceOwnerId, Name: ServiceLogin}
	case !a.SignedIn:
		return hosting.Owner{}
	}
	return hosting.Owner{Id: db.AccountOwner(a.Owner), Name: a.Login}
}

func (a Actor) HostingScope() db.Scope {
	scope := a.Scope()
	scope.Owner = a.HostingOwner().Id
	return scope
}

func (w *Workspace) begin() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ctx.Err() != nil {
		return false
	}
	w.wg.Add(1)
	w.requests++
	w.lastRequest = time.Now()
	return true
}

func (w *Workspace) Finish() {
	w.mu.Lock()
	w.requests--
	w.lastRequest = time.Now()
	w.mu.Unlock()
	w.wg.Done()
}

func (w *Workspace) Context() context.Context { return w.ctx }

func (w *Workspace) busy() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.requests > 0 || w.login.busy || w.catalog.status == wire.CatalogLoading || w.drm.running || w.workerLease
}

func (w *Workspace) evictIfIdle(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	stagePending := w.stage != nil && w.stage.auth != nil && w.stage.auth.VerificationPending()
	idle := !w.service && w.requests == 0 && w.leases == 0 && !w.login.busy && !w.lastRequest.IsZero() &&
		now.Sub(w.lastRequest) >= workspaceIdleTimeout && !stagePending && !w.oneTimePending()
	if idle && w.r.remove(w) {
		w.cancel()
		w.accountCancel()
		return true
	}
	return false
}

func (w *Workspace) stop() {
	w.cancel()
	w.mu.Lock()
	w.accountCancel()
	w.mu.Unlock()
}

func (w *Workspace) release() {
	w.wg.Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.identity != nil {
		w.identity.Clear()
		w.identity = nil
	}
	w.forgetSecrets()
	if w.transport != nil {
		w.transport.CloseIdleConnections()
	}
	w.clearLoginStageLocked()
	w.clearPendingNewLocked()
	w.cancelDeviceNameSyncLocked()
	w.cancelOneTimeLocked()
}

// Requires mu.
func (w *Workspace) cancelDeviceNameSyncLocked() {
	if w.deviceNameCancel != nil {
		w.deviceNameCancel()
		w.deviceNameCancel = nil
	}
	w.deviceNameGen++
}

// Requires mu.
func (w *Workspace) clearPendingNewLocked() {
	if w.pendingNew != nil {
		clear(w.pendingNew.record.Idms)
		clear(w.pendingNew.record.Amd)
		w.pendingNew = nil
	}
}

// Requires mu.
func (w *Workspace) clearAccountStateLocked() {
	if w.identity != nil {
		w.identity.Clear()
		w.identity = nil
	}
	w.login = loginState{busy: w.login.busy}
	w.catalog = catalogState{status: catalogIdle}
	w.drm.running = false
	w.drm.dsid = ""
	w.drm.done = nil
	w.drm.autoCheckedDsid = ""
	w.drm.lastStatus = ""
	w.drm.lastError = ""
	w.userInfoRunning = false
	w.clearLoginStageLocked()
	w.clearPendingNewLocked()
	w.cancelDeviceNameSyncLocked()
	w.cancelOneTimeLocked()
}

// innerKeyFor returns avInnerKey for an account: stored in identity for public mode, local.key in local mode.
func (w *Workspace) innerKeyFor(authKey []byte) []byte {
	if !w.r.cfg.Public {
		return append([]byte(nil), w.r.localKey...)
	}
	return append([]byte(nil), authKey...)
}

func (w *Workspace) openSessionVault(ctx context.Context, key []byte) (vault.SessionVault, bool, error) {
	raw, err := w.r.db.ReadSessionVault(ctx, w.Id)
	if err != nil {
		return vault.SessionVault{}, false, err
	}
	if len(raw) == 0 {
		return vault.SessionVault{}, false, nil
	}
	sv, err := vault.OpenSessionVault(key, w.Id, raw)
	if err != nil {
		return vault.SessionVault{}, true, err
	}
	return sv, true, nil
}

func (w *Workspace) saveSessionVault(ctx context.Context, key []byte, sv vault.SessionVault) error {
	sealed, err := vault.SealSessionVault(key, w.Id, sv)
	if err != nil {
		return err
	}
	return w.r.db.WriteSessionVault(ctx, w.Id, sealed)
}

// Requires sessionVaultMu.
func (w *Workspace) endSessionVaultLocked(ctx context.Context, sessionKey []byte, sv vault.SessionVault) error {
	sealedSv, err := vault.SealSessionVault(sessionKey, w.Id, sv)
	if err != nil {
		return err
	}
	if err := w.r.db.UpdateSessionVaultAndCancel(ctx, w.Id, sealedSv); err != nil {
		return err
	}
	w.mu.Lock()
	w.accountCancel()
	w.clearAccountStateLocked()
	w.mu.Unlock()
	return nil
}

func (w *Workspace) editSessionVault(ctx context.Context, key []byte, fn func(*vault.SessionVault) (save bool, err error)) error {
	w.sessionVaultMu.Lock()
	defer w.sessionVaultMu.Unlock()
	sv, _, err := w.openSessionVault(ctx, key)
	if err != nil {
		return err
	}
	defer sv.Clear()
	save, err := fn(&sv)
	if err != nil || !save {
		return err
	}
	return w.saveSessionVault(ctx, key, sv)
}

// viewSessionVault opens sessionVault with the workspace's current key, runs fn,
// and clears both key and vault before returning.
// Returns (false, false, nil) when no session key is loaded, and (true, false, nil) when no vault exists yet.
func (w *Workspace) viewSessionVault(ctx context.Context, fn func(*vault.SessionVault) error) (hasKey, hasVault bool, err error) {
	sessionKey := w.sessionKey()
	defer clear(sessionKey)
	if len(sessionKey) != vault.KeySize {
		return false, false, nil
	}
	sv, exists, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		return true, exists, err
	}
	if !exists {
		return true, false, nil
	}
	defer sv.Clear()
	return true, true, fn(&sv)
}

func (w *Workspace) UploadContext(ctx context.Context) (context.Context, context.CancelFunc) {
	w.mu.Lock()
	present := w.ctx
	if w.identity != nil {
		present = w.accountCtx
	}
	w.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(present, cancel)
	return ctx, func() { stop(); cancel() }
}

func (w *Workspace) openAccountVault(ctx context.Context, anch string, innerKey []byte) (vault.AccountVault, error) {
	raw, err := w.r.db.ReadAccountVault(ctx, anch)
	if err != nil {
		return vault.AccountVault{}, err
	}
	if len(raw) == 0 {
		return vault.AccountVault{}, nil
	}
	return vault.OpenAccountVault(innerKey, anch, raw)
}

func (w *Workspace) saveAccountVault(ctx context.Context, anch string, innerKey []byte, av vault.AccountVault) error {
	sealed, err := vault.SealAccountVault(innerKey, anch, av)
	if err != nil {
		return err
	}
	return w.r.db.WriteAccountVault(ctx, anch, sealed)
}

func (w *Workspace) claimAutoDrmLocked() (dsid, label string) {
	if w.identity == nil || w.login.required || w.drm.running || w.drm.autoCheckedDsid == w.identity.Dsid {
		return "", ""
	}
	w.drm.autoCheckedDsid = w.identity.Dsid
	return w.identity.Dsid, cmp.Or(w.identity.Login, w.identity.Name)
}

func (w *Workspace) migratePublicSessionDrmKeys(ctx context.Context, sessionKey []byte, anch string, innerKey []byte) error {
	if !w.r.cfg.Public || anch == "" || len(innerKey) != vault.KeySize || len(sessionKey) != vault.KeySize {
		return nil
	}
	acctLock := w.r.accountLock(anch)
	if err := acctLock.Lock(ctx); err != nil {
		return err
	}
	defer acctLock.Unlock()
	w.sessionVaultMu.Lock()
	defer w.sessionVaultMu.Unlock()

	sv, hasVault, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		return err
	}
	if !hasVault {
		return nil
	}
	defer sv.Clear()
	if sv.Auth == nil || sv.Auth.AccountAnch != anch || len(sv.DrmKeys) == 0 {
		return nil
	}
	av, err := w.openAccountVault(ctx, anch, innerKey)
	if err != nil {
		return err
	}
	defer av.Clear()
	mergeDrmKeysInto(&av.DrmKeys, sv.DrmKeys)
	clearDrmEntries(sv.DrmKeys)
	sv.DrmKeys = nil
	sealedAv, err := vault.SealAccountVault(innerKey, anch, av)
	if err != nil {
		return err
	}
	sealedSv, err := vault.SealSessionVault(sessionKey, w.Id, sv)
	if err != nil {
		return err
	}
	return w.r.db.CommitAppleSave(ctx, anch, sealedAv, w.Id, sealedSv, false)
}

// Acquire unlocks the saved sessionVault for one request.
// It returns locked=true when a vault exists but key is missing or does not decrypt it.
func (w *Workspace) Acquire(ctx context.Context, key []byte) (release func(), locked bool, err error) {
	if !w.r.cfg.Public {
		key = w.r.localKey
	}
	w.mu.Lock()
	service := w.service
	leased := w.leases > 0
	vaultChecked := w.vaultChecked
	var leasedKey []byte
	if leased {
		leasedKey = w.key
	}
	w.mu.Unlock()
	if service {
		return func() {}, false, nil
	}
	if len(key) == 0 {
		hasVault, err := w.r.db.HasSessionVault(ctx, w.Id)
		if err != nil {
			return nil, false, err
		}
		if hasVault {
			return nil, true, nil
		}
		return func() {}, false, nil
	}
	if len(key) != vault.KeySize {
		return nil, true, nil
	}
	if leased && subtle.ConstantTimeCompare(key, leasedKey) != 1 {
		return nil, true, nil
	}

	var queued bool
	if !leased {
		queued, err = w.r.db.Queued(ctx, w.Id)
		if err != nil {
			return nil, false, err
		}
	}

	var hydrated *account.Identity
	var migrateAnch string
	var migrateInnerKey []byte
	defer func() { clear(migrateInnerKey) }()
	needVault := !leased || !vaultChecked
	if needVault {
		w.sessionVaultMu.Lock()
		sv, hasVault, openErr := w.openSessionVault(ctx, key)
		if openErr != nil {
			w.sessionVaultMu.Unlock()
			if errors.Is(openErr, vault.ErrKey) {
				return nil, true, nil
			}
			return nil, false, openErr
		}
		if hasVault && sv.Auth != nil {
			var innerKey []byte
			var deviceExists bool
			var avErr error
			if !w.r.cfg.Public {
				deviceExists = hasDevice(sv.Devices, sv.DeviceId)
				if deviceExists {
					innerKey = append([]byte(nil), w.r.localKey...)
				}
			} else {
				innerKey = w.innerKeyFor(sv.Auth.AvInnerKey)
				var av vault.AccountVault
				av, avErr = w.openAccountVault(ctx, sv.Auth.AccountAnch, innerKey)
				deviceExists = avErr == nil && hasDevice(av.Devices, sv.DeviceId)
				av.Clear()
			}
			if !deviceExists && (avErr == nil || fault.Is(avErr, fault.NotFound)) {
				clear(innerKey)
				sv.ClearAuth(w.r.cfg.Public)
				if !w.r.cfg.Public {
					sv.DeviceId = ""
				}
				saveErr := w.saveSessionVault(ctx, key, sv)
				sv.Clear()
				if saveErr != nil {
					w.sessionVaultMu.Unlock()
					return nil, false, saveErr
				}
			} else if avErr != nil {
				clear(innerKey)
				sv.Clear()
				w.sessionVaultMu.Unlock()
				return nil, false, avErr
			} else {
				if w.r.cfg.Public && len(sv.DrmKeys) > 0 {
					migrateAnch = sv.Auth.AccountAnch
					migrateInnerKey = append([]byte(nil), innerKey...)
				}
				hydrated = &account.Identity{
					Anch:          sv.Auth.AccountAnch,
					Dsid:          sv.Auth.Dsid,
					Login:         sv.Auth.Login,
					Logins:        mergeLogins(append([]string{sv.Auth.Login}, sv.Auth.Logins...)...),
					Name:          sv.Auth.Name,
					Parameters:    sv.Auth.Parameters,
					DeviceId:      sv.DeviceId,
					PasswordSaved: sv.Auth.Password != "",
					Ephemeral:     sv.Auth.Ephemeral,
					AvInnerKey:    innerKey,
				}
			}
		}
		sv.Clear()
	}

	w.mu.Lock()
	if w.leases > 0 && subtle.ConstantTimeCompare(key, w.key) != 1 {
		w.mu.Unlock()
		if needVault {
			w.sessionVaultMu.Unlock()
		}
		if hydrated != nil {
			hydrated.Clear()
		}
		return nil, true, nil
	}
	if w.leases == 0 {
		w.key = append([]byte(nil), key...)
	}
	if hydrated != nil {
		if w.identity == nil {
			w.identity = hydrated
		} else {
			hydrated.Clear()
		}
	}
	if needVault && migrateAnch == "" {
		w.vaultChecked = true
	}
	w.leases++
	var autoDsid, autoLabel string
	if w.identity != nil && !w.login.required {
		if queued {
			w.wakeWorker()
		}
		if migrateAnch == "" {
			autoDsid, autoLabel = w.claimAutoDrmLocked()
		}
	}
	w.mu.Unlock()
	if needVault {
		w.sessionVaultMu.Unlock()
	}
	if migrateAnch != "" {
		if migErr := w.migratePublicSessionDrmKeys(ctx, key, migrateAnch, migrateInnerKey); migErr != nil {
			w.releaseSecrets()
			return nil, false, migErr
		}
		w.mu.Lock()
		w.vaultChecked = true
		autoDsid, autoLabel = w.claimAutoDrmLocked()
		w.mu.Unlock()
	}
	if autoDsid != "" {
		w.maybeStartAutoDrmFetch(ctx, autoDsid, autoLabel)
	}
	return w.releaseSecrets, false, nil
}

func (w *Workspace) Unlocked() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.key) == vault.KeySize
}

// Requires mu.
func (w *Workspace) retainSecrets() bool {
	if w.leases == 0 {
		return false
	}
	w.leases++
	return true
}

func (w *Workspace) releaseSecrets() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.releaseSecretsLocked()
}

// Requires mu.
func (w *Workspace) releaseSecretsLocked() {
	if w.leases--; w.leases == 0 {
		w.forgetSecrets()
	}
}

// Requires mu.
func (w *Workspace) forgetSecrets() {
	clear(w.key)
	w.key = nil
	w.vaultChecked = false
}

func (w *Workspace) sessionKey() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.key...)
}

func (w *Workspace) State(ctx context.Context, locked bool) (wire.State, error) {
	cfg := w.r.cfg
	actor := Actor{Public: cfg.Public, Shared: cfg.SharedLibrary}
	var accountSummary *wire.Account
	w.mu.Lock()
	actor.Service = w.service
	state := wire.State{
		Csrf:          w.csrf,
		SessionLocked: locked,
		Mode:          wire.Mode{Public: cfg.Public, ReverseProxy: cfg.Public || cfg.ReverseProxy, SharedLibrary: cfg.SharedLibrary, Service: w.service, Admin: cfg.Admin && !w.service, StoreAdmin: cfg.StoreAdmin && !cfg.Public && !cfg.ReverseProxy, Debug: cfg.Debug, Ish: cfg.Ish},
		Auth:          wire.Auth{State: wire.AuthReady},
		Catalog:       wire.Catalog{Status: catalogIdle},
	}
	if !locked {
		state.Auth = wire.Auth{State: w.login.state(), Busy: w.login.busy || w.stagePending(), Error: w.login.err}
		state.Catalog = wire.Catalog{Status: w.catalog.status, Progress: w.catalog.progress, Error: w.catalog.err}
		if w.identity != nil {
			actor.Owner = w.identity.Anch
			actor.Dsid = w.identity.Dsid
			actor.Login = w.identity.Login
			actor.SignedIn = true
			summary := AccountSummary(*w.identity)
			accountSummary = &summary
		}
	}
	w.mu.Unlock()
	var err error
	if state.Tables, err = w.r.db.Tables(ctx, w.Id); err != nil {
		return state, err
	}
	if state.Preferences, err = w.r.db.Preferences(ctx, w.Id); err != nil {
		return state, err
	}
	state.StorageError = w.r.library.StorageError()
	if locked {
		return state, nil
	}
	if accountSummary != nil {
		state.Account = accountSummary
		if state.Catalog.Cached, err = w.r.db.HasCatalog(ctx, actor.Owner); err != nil {
			return state, err
		}
	}
	if actor.Library() {
		if state.DownloadsActive, err = w.r.db.HasActiveDownloads(ctx, actor.Scope()); err != nil {
			return state, err
		}
	}
	state.HostingCount, err = w.r.db.HostingCount(ctx, actor.HostingScope())
	return state, err
}

func (l loginState) state() wire.AuthState {
	switch {
	case l.verification:
		return wire.AuthCode
	case l.required:
		return wire.AuthPassword
	}
	return wire.AuthReady
}

func AccountSummary(identity account.Identity) wire.Account {
	return wire.Account{
		Email:      identity.Login,
		Name:       identity.Name,
		Id:         identity.Dsid,
		Country:    applekit.CountryFromStorefront(identity.Parameters.Storefront),
		Storefront: identity.Parameters.Storefront,
		SignedInAt: account.SignedInAt(identity),
	}
}
