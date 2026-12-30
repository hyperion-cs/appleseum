package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

const (
	deviceNameSyncTimeout = 15 * time.Second
)

func (w *Workspace) withDeviceVault(ctx context.Context, sessionKey []byte, anch string, innerKey []byte, write bool, fn func([]vault.DeviceEntry) (bool, error)) error {
	if w.r.cfg.Public {
		acctLock := w.r.accountLock(anch)
		if err := acctLock.Lock(ctx); err != nil {
			return err
		}
		defer acctLock.Unlock()
		av, err := w.openAccountVault(ctx, anch, innerKey)
		if err != nil {
			return err
		}
		defer av.Clear()
		changed, err := fn(av.Devices)
		if err != nil || !write || !changed {
			return err
		}
		return w.saveAccountVault(ctx, anch, innerKey, av)
	}
	return w.editSessionVault(ctx, sessionKey, func(sv *vault.SessionVault) (bool, error) {
		changed, err := fn(sv.Devices)
		return write && changed, err
	})
}

func (w *Workspace) loadSyncDeviceEntry(ctx context.Context, sessionKey []byte, anch string, innerKey []byte, deviceId string) (vault.DeviceEntry, error) {
	var found vault.DeviceEntry
	err := w.withDeviceVault(ctx, sessionKey, anch, innerKey, false, func(devices []vault.DeviceEntry) (bool, error) {
		idx := findDeviceIndex(devices, deviceId)
		if idx < 0 {
			return false, fault.NotFound
		}
		found = devices[idx].Clone()
		return false, nil
	})
	return found, err
}

func (w *Workspace) saveDeviceSyncedName(ctx context.Context, sessionKey []byte, anch string, innerKey []byte, deviceId string, expectedUuid [16]byte, syncedName string, onlyIfEmpty bool) (wire.DeviceSummary, bool, error) {
	var summary wire.DeviceSummary
	saved := false
	nowText := time.Now().UTC().Format(time.RFC3339)
	err := w.withDeviceVault(ctx, sessionKey, anch, innerKey, true, func(devices []vault.DeviceEntry) (bool, error) {
		idx := findDeviceIndex(devices, deviceId)
		if idx < 0 || devices[idx].Record.Uuid != expectedUuid || (onlyIfEmpty && devices[idx].Record.SyncedName != "") {
			return false, nil
		}
		devices[idx].Record.SyncedName = syncedName
		devices[idx].UpdatedAt = nowText
		summary = account.DeviceSummary(devices[idx], true, true, true)
		saved = true
		return true, nil
	})
	return summary, saved, err
}

func (w *Workspace) readHeartbeatCreds(ctx context.Context, sessionKey []byte, anch string) (applekit.HeartbeatCredentials, error) {
	var creds applekit.HeartbeatCredentials
	err := w.editSessionVault(ctx, sessionKey, func(sv *vault.SessionVault) (bool, error) {
		if sv.Auth == nil || sv.Auth.AccountAnch != anch || strings.TrimSpace(sv.Auth.Adsid) == "" || strings.TrimSpace(sv.Auth.HbToken) == "" {
			return false, applekit.ErrSessionExpired
		}
		creds = applekit.HeartbeatCredentials{Adsid: sv.Auth.Adsid, HbToken: sv.Auth.HbToken}
		return false, nil
	})
	return creds, err
}

func (w *Workspace) startDeviceNameReport(creds applekit.HeartbeatCredentials) {
	reporter, ok := w.r.cfg.Apple.(account.DeviceNameReporter)
	if !ok || strings.TrimSpace(creds.Adsid) == "" || strings.TrimSpace(creds.HbToken) == "" {
		return
	}
	var gen uint64
	var cancelSync context.CancelFunc
	w.startPostLoginSync(
		"device name sync",
		deviceNameSyncTimeout,
		func(epoch context.Context) context.Context {
			w.cancelDeviceNameSyncLocked()
			var syncCtx context.Context
			syncCtx, cancelSync = context.WithCancel(epoch)
			w.deviceNameCancel = cancelSync
			gen = w.deviceNameGen
			return syncCtx
		},
		func(context.Context) {
			creds = applekit.HeartbeatCredentials{}
			cancelSync()
			w.mu.Lock()
			if w.deviceNameGen == gen {
				w.deviceNameCancel = nil
			}
			w.mu.Unlock()
		},
		func(ctx, syncCtx context.Context, sessionKey []byte, anch, _, deviceId string, innerKey []byte, auth *applekit.Authenticator, deviceRec applekit.DeviceRecord) (string, error) {
			if deviceRec.SyncedName != "" {
				return "status=skipped", nil
			}
			reportedName, intervalMs, err := reporter.ReportDeviceName(ctx, auth, creds, "")
			detail := ""
			if reportedName != "" {
				detail = fmt.Sprintf("name=%q", reportedName)
			}
			if err != nil || syncCtx.Err() != nil {
				return detail, err
			}
			if _, _, saveErr := w.saveDeviceSyncedName(context.WithoutCancel(syncCtx), sessionKey, anch, innerKey, deviceId, deviceRec.Uuid, reportedName, true); saveErr != nil {
				if fault.Is(saveErr, fault.NotFound) {
					return detail, context.Canceled
				}
				w.r.cfg.Report("device_name_save", saveErr)
				return detail, saveErr
			}
			return fmt.Sprintf("status=ok %s interval_ms=%d", detail, intervalMs), nil
		},
	)
}

func (w *Workspace) sendDeviceName(ctx context.Context, reporter account.DeviceNameReporter, rec applekit.DeviceRecord, creds applekit.HeartbeatCredentials, targetName string) (string, error) {
	store := newMemoryDeviceStore(rec, true)
	defer store.Clear()
	w.mu.Lock()
	var rt http.RoundTripper
	if w.transport != nil {
		rt = w.transport.Transport
	}
	w.mu.Unlock()
	auth, err := applekit.NewAuthenticator(applekit.AuthenticatorOptions{Store: store, Transport: rt})
	if err != nil {
		return "", err
	}
	reqCtx, cancel := context.WithTimeout(w.r.cfg.Trace(ctx), deviceNameSyncTimeout)
	defer cancel()
	reportedName, _, err := reporter.ReportDeviceName(reqCtx, auth, creds, targetName)
	return reportedName, err
}

// RenameDevice synchronously updates the active signed-in virtual device's name
// with Apple via GrandSlam postdata and persists SyncedName only on success.
func (w *Workspace) RenameDevice(ctx context.Context, id string, input wire.RenameDeviceRequest) (wire.DeviceSummary, error) {
	var none wire.DeviceSummary
	sessionKey, err := w.requireDeviceAccess()
	if err != nil {
		return none, err
	}
	defer clear(sessionKey)

	name := strings.TrimSpace(input.Name)
	if !applekit.ValidDeviceName(name) {
		return none, fault.InvalidRequest
	}
	if !w.apple.TryLock() {
		return none, fault.Busy
	}
	defer w.apple.Unlock()

	w.mu.Lock()
	w.cancelDeviceNameSyncLocked()
	w.mu.Unlock()

	anch, activeDeviceId, innerKey := w.signedInAccount()
	defer clear(innerKey)
	if anch == "" {
		return none, fault.SignInRequired
	}
	if activeDeviceId != id {
		return none, fault.ActionUnavailable
	}
	if err := w.checkActiveDeviceChangeBusy(ctx, true); err != nil {
		if errors.Is(err, context.Canceled) {
			return none, fault.Canceled
		}
		return none, err
	}

	entry, err := w.loadSyncDeviceEntry(ctx, sessionKey, anch, innerKey, id)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return none, fault.Canceled
		}
		return none, fault.Of(err)
	}
	defer func() {
		clear(entry.Record.Idms)
		clear(entry.Record.Amd)
	}()

	prof := applekit.DeviceProfileOf(entry.Record)
	targetName := cmp.Or(name, prof.DefMachineName)
	if entry.Record.SyncedName == targetName {
		return account.DeviceSummary(entry, true, true, true), nil
	}

	reporter, ok := w.r.cfg.Apple.(account.DeviceNameReporter)
	if !ok {
		return none, fault.ActionUnavailable
	}

	attempt := func(rec applekit.DeviceRecord) (string, error) {
		creds, err := w.readHeartbeatCreds(ctx, sessionKey, anch)
		if err != nil {
			return "", err
		}
		defer func() { creds = applekit.HeartbeatCredentials{} }()
		return w.sendDeviceName(ctx, reporter, rec, creds, targetName)
	}

	reportedName, callErr := attempt(entry.Record)
	if errors.Is(callErr, applekit.ErrSessionExpired) && ctx.Err() == nil {
		if reauthErr := w.trySilentReauth(ctx, callErr); reauthErr != nil {
			if errors.Is(reauthErr, context.Canceled) {
				return none, fault.Canceled
			}
			var loginErr fault.Code
			errors.As(reauthErr, &loginErr)
			w.mu.Lock()
			if !w.login.required {
				w.login.required, w.login.err = true, loginErr
			}
			w.mu.Unlock()
			rawlog.Log("device rename reauth_failed error=%s", rawlog.Error(reauthErr))
			return none, fault.ReauthenticationFailed
		}
		freshEntry, loadErr := w.loadSyncDeviceEntry(ctx, sessionKey, anch, innerKey, id)
		if loadErr != nil {
			callErr = loadErr
		} else {
			clear(entry.Record.Idms)
			clear(entry.Record.Amd)
			entry = freshEntry
			reportedName, callErr = attempt(entry.Record)
		}
		if errors.Is(callErr, applekit.ErrSessionExpired) && ctx.Err() == nil {
			w.mu.Lock()
			w.login.required, w.login.err = true, fault.ReauthenticationFailed
			w.mu.Unlock()
			return none, fault.ReauthenticationFailed
		}
	}
	if callErr != nil {
		if errors.Is(callErr, context.Canceled) {
			return none, fault.Canceled
		}
		rawlog.Log("device rename status=error error=%s", rawlog.Error(callErr))
		return none, fault.DeviceRenameFailed
	}

	finalName := cmp.Or(reportedName, targetName)
	summary, saved, err := w.saveDeviceSyncedName(context.WithoutCancel(ctx), sessionKey, anch, innerKey, id, entry.Record.Uuid, finalName, false)
	if err != nil {
		return none, fault.Of(err)
	}
	if !saved {
		return none, fault.NotFound
	}
	rawlog.Log("device rename status=ok name=%q", finalName)
	return summary, nil
}
