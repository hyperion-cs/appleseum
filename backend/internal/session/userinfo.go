package session

import (
	"context"
	"errors"
	"fmt"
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

func (w *Workspace) startPostLoginSync(
	tag string,
	timeout time.Duration,
	onStart func(context.Context) context.Context,
	onDone func(context.Context),
	run func(ctx, epoch context.Context, sessionKey []byte, anch, dsid, deviceId string, innerKey []byte, auth *applekit.Authenticator, deviceRec applekit.DeviceRecord) (string, error),
) bool {
	w.mu.Lock()
	var innerKey []byte
	if w.identity != nil {
		innerKey = w.innerKeyFor(w.identity.AvInnerKey)
	}
	if w.identity == nil || w.accountCtx == nil || w.accountCtx.Err() != nil || len(innerKey) != vault.KeySize || !w.retainSecrets() {
		w.mu.Unlock()
		clear(innerKey)
		return false
	}
	anch, dsid, deviceId := w.identity.Anch, w.identity.Dsid, w.identity.DeviceId
	epoch, transport := w.accountCtx, w.transport
	syncParent := epoch
	if onStart != nil {
		if ctx := onStart(epoch); ctx != nil {
			syncParent = ctx
		}
	}
	w.mu.Unlock()

	w.wg.Go(func() {
		defer rawlog.Begin(tag)()
		defer w.releaseSecrets()
		defer clear(innerKey)
		if onDone != nil {
			defer onDone(epoch)
		}
		ctx, cancel := context.WithTimeout(w.r.cfg.Trace(syncParent), timeout)
		defer cancel()
		sessionKey := w.sessionKey()
		defer clear(sessionKey)
		var detail string
		var err error
		if len(sessionKey) != vault.KeySize {
			err = context.Canceled
		} else if entry, loadErr := w.loadSyncDeviceEntry(ctx, sessionKey, anch, innerKey, deviceId); loadErr != nil {
			err = loadErr
		} else {
			deviceRec := entry.Record
			defer clear(deviceRec.Idms)
			defer clear(deviceRec.Amd)
			store := newMemoryDeviceStore(deviceRec, true)
			defer store.Clear()
			var rt http.RoundTripper
			if transport != nil {
				rt = transport.Transport
			}
			var auth *applekit.Authenticator
			auth, err = applekit.NewAuthenticator(applekit.AuthenticatorOptions{Store: store, Transport: rt})
			if err == nil {
				detail, err = run(ctx, syncParent, sessionKey, anch, dsid, deviceId, innerKey, auth, deviceRec)
			}
		}
		switch {
		case epoch.Err() != nil || syncParent.Err() != nil || errors.Is(err, context.Canceled):
			rawlog.Log("%s status=canceled", tag)
		case err != nil && detail != "":
			rawlog.Log("%s status=error %s error=%s", tag, detail, rawlog.Error(err))
		case err != nil:
			rawlog.Log("%s status=error error=%s", tag, rawlog.Error(err))
		default:
			rawlog.Log("%s %s", tag, detail)
		}
	})
	return true
}

func (w *Workspace) startUserInfoSync(fetcher account.LoginHandlesFetcher, enteredLogin, canonEmail string) {
	if fetcher == nil {
		return
	}
	started := w.startPostLoginSync(
		"userinfo sync",
		userInfoSyncTimeout,
		func(context.Context) context.Context { w.userInfoRunning = true; return nil },
		func(epoch context.Context) {
			fetcher.Clear()
			w.mu.Lock()
			if w.accountCtx == epoch {
				w.userInfoRunning = false
			}
			w.mu.Unlock()
		},
		func(ctx, epoch context.Context, sessionKey []byte, anch, dsid, _ string, innerKey []byte, auth *applekit.Authenticator, _ applekit.DeviceRecord) (string, error) {
			fetched, err := fetcher.Fetch(ctx, auth)
			if err != nil || epoch.Err() != nil {
				return "", err
			}
			if len(fetched) == 0 {
				return "status=empty", nil
			}
			allLogins := mergeLogins(append(slices.Clone(fetched), canonEmail, enteredLogin)...)
			if len(allLogins) == 0 {
				return "status=empty", nil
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
				return "", err
			}
			for _, norm := range allLogins {
				if err := seal(vault.DomainLogin, norm); err != nil {
					return "", err
				}
			}
			acctLock := w.r.accountLock(anch)
			if err := acctLock.Lock(ctx); err != nil {
				return "", err
			}
			if epoch.Err() != nil {
				acctLock.Unlock()
				return "", context.Canceled
			}
			err = w.r.db.ReplaceAccountLogins(ctx, anch, envelopes)
			acctLock.Unlock()
			if err != nil {
				return "", err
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
					return "", context.Canceled
				}
				w.r.cfg.Report("userinfo_save", saveErr)
				return "", saveErr
			}
			if saved {
				w.mu.Lock()
				if w.accountCtx == epoch && w.identity != nil && w.identity.Anch == anch {
					w.identity.Logins = slices.Clone(allLogins)
				}
				w.mu.Unlock()
			}
			return fmt.Sprintf("status=ok found=%d total=%d", len(fetched), len(allLogins)), nil
		},
	)
	if !started {
		fetcher.Clear()
	}
}
