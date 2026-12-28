package session

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/db"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/vault"
)

const (
	userInfoSyncTimeout = 15 * time.Second
)

// mergeLogins normalizes, deduplicates, and returns emails before other handles.
func mergeLogins(values ...string) []string {
	seen := make(map[string]struct{}, len(values))
	var emails, others []string
	for _, raw := range values {
		norm := vault.NormalizeLogin(raw)
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		if strings.Contains(norm, "@") {
			emails = append(emails, norm)
		} else {
			others = append(others, norm)
		}
	}
	return append(emails, others...)
}

func (w *Workspace) loadSyncDeviceRecord(ctx context.Context, sessionKey []byte, anch string, innerKey []byte, deviceId string) (applekit.DeviceRecord, error) {
	if w.r.cfg.Public {
		acctLock := w.r.accountLock(anch)
		if err := acctLock.Lock(ctx); err != nil {
			return applekit.DeviceRecord{}, err
		}
		defer acctLock.Unlock()
		av, err := w.openAccountVault(ctx, anch, innerKey)
		if err != nil {
			return applekit.DeviceRecord{}, err
		}
		defer av.Clear()
		if idx := findDeviceIndex(av.Devices, deviceId); idx >= 0 {
			return cloneDeviceRecord(av.Devices[idx].Record), nil
		}
		return applekit.DeviceRecord{}, errors.New("device not found")
	}
	w.sessionVaultMu.Lock()
	defer w.sessionVaultMu.Unlock()
	sv, hasVault, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		return applekit.DeviceRecord{}, err
	}
	if !hasVault {
		return applekit.DeviceRecord{}, errors.New("device not found")
	}
	defer sv.Clear()
	if idx := findDeviceIndex(sv.Devices, deviceId); idx >= 0 {
		return cloneDeviceRecord(sv.Devices[idx].Record), nil
	}
	return applekit.DeviceRecord{}, errors.New("device not found")
}

func (w *Workspace) startUserInfoSync(fetcher account.LoginHandlesFetcher, enteredLogin, canonEmail string) {
	if fetcher == nil {
		return
	}
	w.mu.Lock()
	var innerKey []byte
	if w.identity != nil {
		innerKey = w.innerKeyFor(w.identity.AvInnerKey)
	}
	if w.identity == nil || w.accountCtx == nil || w.accountCtx.Err() != nil || len(innerKey) != vault.KeySize || !w.retainSecrets() {
		w.mu.Unlock()
		clear(innerKey)
		fetcher.Clear()
		return
	}
	anch, dsid, deviceId := w.identity.Anch, w.identity.Dsid, w.identity.DeviceId
	epoch, transport := w.accountCtx, w.transport
	w.userInfoRunning = true
	w.mu.Unlock()

	w.wg.Go(func() {
		defer rawlog.Begin("userinfo sync")()
		defer w.releaseSecrets()
		defer fetcher.Clear()
		defer clear(innerKey)
		defer func() {
			w.mu.Lock()
			if w.accountCtx == epoch {
				w.userInfoRunning = false
			}
			w.mu.Unlock()
		}()

		found, total, err := w.runUserInfoSync(epoch, fetcher, anch, dsid, deviceId, innerKey, transport, enteredLogin, canonEmail)
		switch {
		case epoch.Err() != nil || errors.Is(err, context.Canceled):
			rawlog.Log("userinfo sync status=canceled")
		case err != nil:
			rawlog.Log("userinfo sync status=error error=%s", rawlog.Error(err))
		case found == 0:
			rawlog.Log("userinfo sync status=empty")
		default:
			rawlog.Log("userinfo sync status=ok found=%d total=%d", found, total)
		}
	})
}

func (w *Workspace) runUserInfoSync(epoch context.Context, fetcher account.LoginHandlesFetcher, anch, dsid, deviceId string, innerKey []byte, transport *http.Client, enteredLogin, canonEmail string) (found, total int, err error) {
	ctx, cancel := context.WithTimeout(w.r.cfg.Trace(epoch), userInfoSyncTimeout)
	defer cancel()
	sessionKey := w.sessionKey()
	defer clear(sessionKey)
	if len(sessionKey) != vault.KeySize {
		return 0, 0, context.Canceled
	}
	deviceRec, err := w.loadSyncDeviceRecord(ctx, sessionKey, anch, innerKey, deviceId)
	if err != nil {
		return 0, 0, err
	}
	defer clear(deviceRec.Idms)
	defer clear(deviceRec.Amd)
	store := newMemoryDeviceStore(deviceRec, true)
	defer store.Clear()
	var rt http.RoundTripper
	if transport != nil {
		rt = transport.Transport
	}
	auth, err := applekit.NewAuthenticator(applekit.AuthenticatorOptions{Store: store, Transport: rt})
	if err != nil {
		return 0, 0, err
	}
	fetched, err := fetcher.Fetch(ctx, auth)
	if err != nil || epoch.Err() != nil || len(fetched) == 0 {
		return 0, 0, err
	}
	allLogins := mergeLogins(append(slices.Clone(fetched), canonEmail, enteredLogin)...)
	if len(allLogins) == 0 {
		return 0, 0, nil
	}

	salt, kdfParams := w.r.db.Kdf()
	envelopes := make([]db.LoginEnvelope, 0, len(allLogins)+1)
	seal := func(domain vault.LoginDomain, value string) error {
		hash, outerKey, err := vault.DeriveLogin(ctx, domain, value, salt, kdfParams)
		if err != nil {
			return err
		}
		defer clear(outerKey)
		sealedInner, err := vault.SealInnerKey(outerKey, anch, innerKey)
		if err != nil {
			return err
		}
		envelopes = append(envelopes, db.LoginEnvelope{Hash: hash, Anch: anch, SealedAvInnerKey: sealedInner})
		return nil
	}
	if err := seal(vault.DomainDsid, dsid); err != nil {
		return 0, 0, err
	}
	for _, norm := range allLogins {
		if err := seal(vault.DomainLogin, norm); err != nil {
			return 0, 0, err
		}
	}

	acctLock := w.r.accountLock(anch)
	if err := acctLock.Lock(ctx); err != nil {
		return 0, 0, err
	}
	if epoch.Err() != nil {
		acctLock.Unlock()
		return 0, 0, context.Canceled
	}
	err = w.r.db.ReplaceAccountLogins(ctx, anch, envelopes)
	acctLock.Unlock()
	if err != nil {
		return 0, 0, err
	}

	saved := false
	saveErr := w.editSessionVault(context.WithoutCancel(epoch), sessionKey, func(sv *vault.SessionVault) (bool, error) {
		w.mu.Lock()
		same := w.accountCtx == epoch && epoch.Err() == nil
		w.mu.Unlock()
		if !same || sv.Auth == nil || sv.Auth.AccountAnch != anch {
			return false, nil
		}
		sv.Auth.Logins = slices.Clone(allLogins)
		saved = true
		return true, nil
	})
	if saveErr != nil {
		if fault.Is(saveErr, fault.NotFound) {
			return 0, 0, context.Canceled
		}
		w.r.cfg.Report("userinfo_save", saveErr)
		return 0, 0, saveErr
	}
	if saved {
		w.mu.Lock()
		if w.accountCtx == epoch && w.identity != nil && w.identity.Anch == anch {
			w.identity.Logins = slices.Clone(allLogins)
		}
		w.mu.Unlock()
	}
	return len(fetched), len(allLogins), nil
}
