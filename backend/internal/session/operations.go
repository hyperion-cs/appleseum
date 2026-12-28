package session

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/catalog"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/wire"
)

const (
	catalogRefreshTimeout = 15 * time.Minute
	versionRequestTimeout = 3 * time.Minute
)

// signedIn returns the account and the context that ends when it leaves.
func (w *Workspace) signedIn() (account.Identity, context.Context, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.identity == nil {
		return account.Identity{}, nil, fault.SignInRequired
	}
	id := *w.identity
	id.AvInnerKey = nil
	return id, w.accountCtx, nil
}

// bound limits a request to a duration and to the account's presence.
func bound(ctx, account context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	stop := context.AfterFunc(account, cancel)
	return ctx, func() { stop(); cancel() }
}

// remote names a failed operation: Apple's failures by what the account needs, anything else as is.
func (w *Workspace) remote(ctx context.Context, err error) error {
	var remote *catalog.RemoteError
	if errors.As(err, &remote) {
		return w.appleFailure(ctx, remote.Err)
	}
	return err
}

func unwrapRemote(err error) error {
	var remote *catalog.RemoteError
	if errors.As(err, &remote) {
		return remote.Err
	}
	return err
}

// RefreshCatalog starts reading the purchase list from Apple; State reports its progress.
func (w *Workspace) RefreshCatalog() error {
	w.mu.Lock()
	switch {
	case w.identity == nil:
		w.mu.Unlock()
		return fault.SignInRequired
	case w.catalog.status == wire.CatalogLoading:
		w.mu.Unlock()
		return fault.Busy
	case !w.retainSecrets():
		w.mu.Unlock()
		return fault.SessionKeyRequired
	}
	owner, epoch, deviceId := w.identity.Anch, w.accountCtx, w.identity.DeviceId
	innerKey := w.innerKeyFor(w.identity.AvInnerKey)
	w.catalog = catalogState{status: wire.CatalogLoading}
	w.mu.Unlock()

	current := func() bool { return w.accountCtx == epoch && epoch.Err() == nil }
	w.wg.Go(func() {
		defer clear(innerKey)
		defer w.releaseSecrets()
		defer rawlog.Begin("catalog refresh")()
		ctx, cancel := context.WithTimeout(w.r.cfg.Trace(epoch), catalogRefreshTimeout)
		defer cancel()
		var code fault.Code
		var rawErr error
		if err := w.apple.Lock(ctx); err == nil {
			if settings, ok := w.deviceSettingsOf(ctx, owner, innerKey, deviceId); ok {
				ctx = applekit.WithDevicePlatform(ctx, settings)
			}
			err = catalog.Refresh(ctx, w.r.db, w.r.library.Icons, w.call, owner, w.Id, func(value float64) {
				w.mu.Lock()
				defer w.mu.Unlock()
				if current() && w.catalog.status == wire.CatalogLoading && value > w.catalog.progress {
					w.catalog.progress = min(value, 99)
				}
			})
			rawErr = unwrapRemote(err)
			var remote *catalog.RemoteError
			isRemote := errors.As(err, &remote)
			if err = w.remote(ctx, err); err != nil {
				if code = fault.Of(err); code == fault.StorageFailed && !isRemote {
					w.r.cfg.Report("catalog_save", err)
				}
			}
			w.apple.Unlock()
		} else {
			rawErr = err
			code = fault.AppleUnavailable
		}
		rawlog.Log("catalog refresh code=%s error=%s", cmp.Or(code, "none"), rawlog.Error(rawErr))
		w.mu.Lock()
		defer w.mu.Unlock()
		if !current() {
			return
		}
		if code == "" {
			w.catalog = catalogState{status: wire.CatalogReady, progress: 100}
		} else {
			w.catalog.status, w.catalog.err = wire.CatalogFailed, code
		}
	})
	return nil
}

// ClearCatalog forgets the saved purchase list.
func (w *Workspace) ClearCatalog(ctx context.Context) error {
	identity, _, err := w.signedIn()
	if err != nil {
		return err
	}
	// A refresh holds this lock while it writes the list.
	if !w.apple.TryLock() {
		return fault.Busy
	}
	defer w.apple.Unlock()
	w.mu.Lock()
	loading := w.catalog.status == wire.CatalogLoading
	w.mu.Unlock()
	if loading {
		return fault.Busy
	}
	if err = w.r.library.Icons.ClearCatalog(ctx, identity.Anch); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.catalog.status != wire.CatalogLoading {
		w.catalog = catalogState{status: catalogIdle}
	}
	return nil
}

// Versions reads a page of an app's versions, reporting percent progress while Apple describes them.
func (w *Workspace) Versions(ctx context.Context, appId int64, input wire.VersionPageRequest, progress func(int)) (wire.VersionPage, error) {
	identity, accountCtx, err := w.signedIn()
	if err != nil {
		return wire.VersionPage{}, err
	}
	ctx, cancel := bound(w.r.cfg.Trace(ctx), accountCtx, versionRequestTimeout)
	defer cancel()
	progress(0)
	if err = w.apple.Lock(ctx); err != nil {
		return wire.VersionPage{}, err
	}
	defer w.apple.Unlock()
	scope := w.Actor().Scope()
	scope.Owner = identity.Anch
	page, err := catalog.Versions(ctx, w.r.db, w.call, scope, appId, input, progress)
	mapped := w.remote(ctx, err)
	if err != nil {
		var remote *catalog.RemoteError
		if errors.As(err, &remote) || fault.Is(mapped, fault.StorageFailed) {
			rawlog.Log("appstore versions code=%s error=%s", fault.Of(mapped), rawlog.Error(unwrapRemote(err)))
		}
	}
	return page, mapped
}

// Queue adds the selected apps to the download queue and starts the worker.
func (w *Workspace) Queue(ctx context.Context, request wire.DownloadRequest) error {
	identity, _, err := w.signedIn()
	if err != nil {
		return err
	}
	scope := w.Actor().Scope()
	scope.Owner = identity.Anch
	if err = w.r.library.Queue(ctx, scope, w.Id, request); err != nil {
		return err
	}
	w.mu.Lock()
	w.wakeWorker()
	w.mu.Unlock()
	return nil
}

// WakeDownloads starts the workspace's App Store download worker.
func (w *Workspace) WakeDownloads() {
	w.mu.Lock()
	w.wakeWorker()
	w.mu.Unlock()
}

// Profile returns the local account summary for the profile screen.
func (w *Workspace) Profile(ctx context.Context) (wire.ProfileSummary, error) {
	identity, accountCtx, err := w.signedIn()
	if err != nil {
		return wire.ProfileSummary{}, err
	}
	var result wire.ProfileSummary
	result.CatalogApps, result.DelistedApps, err = w.r.db.CatalogCounts(ctx, identity.Anch)
	if err != nil {
		return result, err
	}
	// The account may have left or renewed its session while reading counts.
	now, _, gone := w.signedIn()
	if accountCtx.Err() != nil || gone != nil || now.Anch != identity.Anch {
		return result, fault.SignInRequired
	}
	result.SignedInAt = account.SignedInAt(now)
	result.PasswordSaved = w.passwordSaved()
	w.mu.Lock()
	if w.identity != nil && w.identity.Anch == identity.Anch {
		result.Logins = slices.Clone(w.identity.Logins)
		result.LoginsPending = w.userInfoRunning
	}
	w.mu.Unlock()
	if len(result.Logins) == 0 {
		result.Logins = mergeLogins(now.Login)
	}
	if result.Logins == nil {
		result.Logins = []string{}
	}
	result.Drm, err = w.DrmStatus(ctx, identity.Dsid)
	return result, err
}
