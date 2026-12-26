package session

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

type oneTimeDrmState struct {
	auth    *applekit.Authenticator
	store   *memoryDeviceStore
	appleId string
	expires time.Time
	timer   *time.Timer
}

func (w *Workspace) oneTimePending() bool {
	return w.oneTime.auth != nil && w.oneTime.auth.VerificationPending() && time.Now().Before(w.oneTime.expires)
}

// Requires w.mu.
func (w *Workspace) cancelOneTimeLocked() {
	w.oneTimeEpoch++
	if w.oneTimeCancel != nil {
		w.oneTimeCancel()
		w.oneTimeCancel = nil
	}
	if w.oneTime.timer != nil {
		w.oneTime.timer.Stop()
		w.oneTime.timer = nil
	}
	if w.oneTime.auth != nil {
		w.oneTime.auth.CancelVerification()
	}
	if w.oneTime.store != nil {
		w.oneTime.store.Clear()
	}
	w.oneTime = oneTimeDrmState{}
}

func pickOneTimePoolDevice(devices []vault.DeviceEntry, preferredId string) (applekit.DeviceRecord, bool) {
	if len(devices) == 0 {
		return applekit.DeviceRecord{}, false
	}
	if preferredId != "" {
		if idx := findDeviceIndex(devices, preferredId); idx >= 0 {
			return cloneDeviceRecord(devices[idx].Record), true
		}
	}
	bestProv := -1
	for i := range devices {
		if !devices[i].Record.Provisioned() {
			continue
		}
		if bestProv < 0 || devices[i].UpdatedAt > devices[bestProv].UpdatedAt ||
			(devices[i].UpdatedAt == devices[bestProv].UpdatedAt && devices[i].Id > devices[bestProv].Id) {
			bestProv = i
		}
	}
	if bestProv >= 0 {
		return cloneDeviceRecord(devices[bestProv].Record), true
	}
	return cloneDeviceRecord(devices[latestDeviceIndex(devices)].Record), true
}

func (w *Workspace) selectOneTimeBaseDevice(ctx context.Context, sessionKey []byte, email string) (applekit.DeviceRecord, bool) {
	sv, hasVault, err := w.openSessionVault(ctx, sessionKey)
	if err != nil || !hasVault {
		return applekit.DeviceRecord{}, false
	}
	defer sv.Clear()

	if !w.r.cfg.Public {
		if len(sv.Devices) == 0 {
			return applekit.DeviceRecord{}, false
		}
		salt, params := w.r.db.Kdf()
		if loginHash, outerKey, kdfErr := vault.DeriveLogin(ctx, vault.DomainLogin, email, salt, params); kdfErr == nil {
			clear(outerKey)
			anch, _, lookupErr := w.r.db.LookupLoginKey(ctx, loginHash)
			clear(loginHash)
			if lookupErr == nil {
				if av, avErr := w.openAccountVault(ctx, anch, w.r.localKey); avErr == nil {
					lastId := av.LastDeviceId
					av.Clear()
					if lastId != "" {
						if idx := findDeviceIndex(sv.Devices, lastId); idx >= 0 {
							return cloneDeviceRecord(sv.Devices[idx].Record), true
						}
					}
				}
			}
		}
		return pickOneTimePoolDevice(sv.Devices, sv.DeviceId)
	}

	if sv.Auth == nil {
		return applekit.DeviceRecord{}, false
	}
	innerKey := w.innerKeyFor(sv.Auth.AvInnerKey)
	defer clear(innerKey)
	av, avErr := w.openAccountVault(ctx, sv.Auth.AccountAnch, innerKey)
	if avErr != nil {
		return applekit.DeviceRecord{}, false
	}
	defer av.Clear()
	return pickOneTimePoolDevice(av.Devices, sv.DeviceId)
}

// OneTimeDrmLogin authenticates an Apple ID on an isolated in-memory device store
// strictly to extract and save its FairPlay DRM keys into the keyring.
func (w *Workspace) OneTimeDrmLogin(ctx context.Context, input wire.OneTimeDrmLoginRequest) (wire.DrmKeySummary, error) {
	sessionKey := w.sessionKey()
	defer clear(sessionKey)
	if len(sessionKey) != vault.KeySize {
		return wire.DrmKeySummary{}, fault.SessionKeyRequired
	}
	fetcher, ok := w.r.cfg.Apple.(account.FairPlayFetcher)
	if !ok {
		return wire.DrmKeySummary{}, fault.DrmUnavailable
	}
	email := vault.NormalizeLogin(input.Email)
	if email == "" || input.Password == "" {
		return wire.DrmKeySummary{}, fault.InvalidCredentials
	}
	if !w.r.cfg.AllowLogin(email) {
		return wire.DrmKeySummary{}, fault.RateLimited
	}
	if err := w.oneTimeLock.Lock(ctx); err != nil {
		return wire.DrmKeySummary{}, err
	}
	defer w.oneTimeLock.Unlock()

	var auth *applekit.Authenticator
	var store *memoryDeviceStore
	var attemptEpoch uint64
	w.mu.Lock()
	if input.Code != "" {
		if w.oneTime.auth == nil || w.oneTime.appleId != email || !time.Now().Before(w.oneTime.expires) {
			w.cancelOneTimeLocked()
			w.mu.Unlock()
			return wire.DrmKeySummary{}, fault.VerificationExpired
		}
		auth = w.oneTime.auth
		store = w.oneTime.store
		w.oneTimeEpoch++
		attemptEpoch = w.oneTimeEpoch
		w.mu.Unlock()
	} else {
		w.cancelOneTimeLocked()
		attemptEpoch = w.oneTimeEpoch
		w.mu.Unlock()

		baseRec, hasBase := w.selectOneTimeBaseDevice(ctx, sessionKey, email)
		if !hasBase {
			var genErr error
			baseRec, genErr = applekit.NewDeviceRecord()
			if genErr != nil {
				return wire.DrmKeySummary{}, genErr
			}
		}
		store = newMemoryDeviceStore(baseRec, false)
		var err error
		auth, err = applekit.NewAuthenticator(applekit.AuthenticatorOptions{Store: store})
		if err != nil {
			store.Clear()
			return wire.DrmKeySummary{}, err
		}
		if _, err := auth.Device(); err != nil {
			store.Clear()
			return wire.DrmKeySummary{}, err
		}
	}

	defer rawlog.Begin("drm one-time login")()
	authCtx, cancel := context.WithTimeout(w.r.cfg.Trace(ctx), signInTimeout)
	defer cancel()
	defer context.AfterFunc(w.ctx, cancel)()

	w.mu.Lock()
	if w.oneTimeEpoch != attemptEpoch || w.ctx.Err() != nil {
		w.mu.Unlock()
		store.Clear()
		return wire.DrmKeySummary{}, context.Canceled
	}
	w.oneTimeCancel = cancel
	w.mu.Unlock()

	keepForTwoFactor := false
	defer func() {
		w.mu.Lock()
		if w.oneTimeEpoch == attemptEpoch {
			w.oneTimeCancel = nil
		}
		w.mu.Unlock()
		if !keepForTwoFactor && store != nil {
			store.Clear()
		}
	}()

	client, err := w.r.cfg.Apple.SignIn(authCtx, auth, email, input.Password, input.Code)
	if err != nil {
		code := account.LoginFailure(err)
		rawlog.Log("drm one-time login sign_in code=%s error=%s", code, rawlog.Error(err))
		if code == fault.TwoFactorRequired || code == fault.VerificationCodeUnavailable || code == fault.VerificationCodeLimit {
			w.mu.Lock()
			if w.oneTimeEpoch != attemptEpoch || w.ctx.Err() != nil {
				w.mu.Unlock()
				return wire.DrmKeySummary{}, context.Canceled
			}
			if w.oneTime.timer != nil {
				w.oneTime.timer.Stop()
			}
			keepForTwoFactor = true
			challengeEpoch := attemptEpoch
			timer := time.AfterFunc(oneTimeChallengeTtl, func() {
				w.mu.Lock()
				if w.oneTimeEpoch == challengeEpoch {
					w.cancelOneTimeLocked()
				}
				w.mu.Unlock()
			})
			w.oneTime = oneTimeDrmState{
				auth:    auth,
				store:   store,
				appleId: email,
				expires: time.Now().Add(oneTimeChallengeTtl),
				timer:   timer,
			}
			w.mu.Unlock()
			if code == fault.VerificationCodeUnavailable || code == fault.VerificationCodeLimit {
				var diagnostic *applekit.LoginError
				if errors.As(err, &diagnostic) {
					return wire.DrmKeySummary{}, &LoginFailed{Code: code, Detail: diagnostic.Error()}
				}
			}
			return wire.DrmKeySummary{}, code
		}
		if input.Code != "" && errors.Is(err, applekit.ErrVerificationCodeRejected) {
			w.mu.Lock()
			keepForTwoFactor = w.oneTimeEpoch == attemptEpoch && w.oneTime.auth == auth && time.Now().Before(w.oneTime.expires)
			w.mu.Unlock()
		} else {
			w.mu.Lock()
			if w.oneTime.auth == auth {
				w.cancelOneTimeLocked()
			}
			w.mu.Unlock()
		}
		var diagnostic *applekit.LoginError
		if errors.As(err, &diagnostic) {
			return wire.DrmKeySummary{}, &LoginFailed{Code: code, Detail: diagnostic.Error()}
		}
		return wire.DrmKeySummary{}, code
	}
	defer account.Release(client)

	w.mu.Lock()
	if w.oneTime.auth == auth {
		if w.oneTime.timer != nil {
			w.oneTime.timer.Stop()
		}
		w.oneTime = oneTimeDrmState{}
	}
	if w.oneTimeEpoch != attemptEpoch || w.ctx.Err() != nil {
		w.mu.Unlock()
		return wire.DrmKeySummary{}, context.Canceled
	}
	w.mu.Unlock()

	fetched, err := fetcher.FetchFairPlayKeys(authCtx, auth, client)
	defer fetched.Clear()
	if err != nil {
		_, code := classifyDrmFetchFailure(err)
		rawlog.Log("drm one-time login fetch code=%s error=%s", code, rawlog.Error(err))
		return wire.DrmKeySummary{}, code
	}

	ident := client.Account()
	dsidStr := client.OwnerId()
	if dsidStr == "" {
		dsidStr = strconv.FormatUint(fetched.Dsid, 10)
	}
	label := cmp.Or(ident.Email, ident.Name, email)
	summary, code := w.storeFetchedDrmKeys(w.ctx, sessionKey, dsidStr, label, wire.DrmSourceOneTime, fetched)
	if code != "" {
		rawlog.Log("drm one-time login store code=%s", code)
		return wire.DrmKeySummary{}, code
	}
	rawlog.Log("drm one-time login ready keys=%d", len(summary.KeyIds))
	return summary, nil
}
