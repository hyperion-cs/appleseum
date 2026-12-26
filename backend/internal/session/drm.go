package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"
	"github.com/hyperion-cs/appleseum/applekit/ipa"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/library"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

const (
	drmFetchTimeout     = 2 * time.Minute
	oneTimeChallengeTtl = 5 * time.Minute
)

type drmState struct {
	running         bool
	dsid            string
	done            chan struct{}
	autoCheckedDsid string
	lastStatus      wire.DrmKeyStatus
	lastError       fault.Code
}

func fairPlayKeys(entries []vault.DrmKeyModel) ([]applekit.FairPlayKey, func()) {
	keys := make([]applekit.FairPlayKey, len(entries))
	for i, k := range entries {
		keys[i] = applekit.FairPlayKey{KeyId: k.KeyId, ModelKey: k.ModelKey}
	}
	return keys, func() {
		for i := range keys {
			keys[i].Clear()
		}
	}
}

func findDrmIndex(entries []vault.DrmKeyEntry, dsid uint64) int {
	for i := range entries {
		if entries[i].Dsid == dsid {
			return i
		}
	}
	return -1
}

func drmSecretFromEntry(e vault.DrmKeyEntry) account.DrmKeySecret {
	return account.DrmKeySecret{Dsid: e.Dsid, User: e.UserId, Keys: slices.Clone(e.Keys)}
}

func clearDrmEntries(entries []vault.DrmKeyEntry) {
	for i := range entries {
		entries[i].Clear()
	}
}

func mergeDrmKeyEntry(existing, incoming vault.DrmKeyEntry, preferIncoming bool) vault.DrmKeyEntry {
	hasCur := len(existing.Keys) > 0
	hasIn := len(incoming.Keys) > 0
	switch {
	case hasCur && hasIn:
		curSecret := drmSecretFromEntry(existing)
		inSecret := drmSecretFromEntry(incoming)
		merged := account.MergeDrmKeySecrets(curSecret, inSecret)
		curSecret.Clear()
		inSecret.Clear()
		defer merged.Clear()
		source, updatedAt, label := existing.Source, existing.UpdatedAt, cmp.Or(existing.Label, incoming.Label)
		if preferIncoming || incoming.UpdatedAt >= existing.UpdatedAt {
			source = incoming.Source
			updatedAt = incoming.UpdatedAt
			label = cmp.Or(incoming.Label, existing.Label)
		}
		return vault.DrmKeyEntry{
			Dsid:      merged.Dsid,
			UserId:    merged.User,
			Label:     label,
			Source:    source,
			Keys:      slices.Clone(merged.Keys),
			UpdatedAt: updatedAt,
		}
	case hasIn:
		out := incoming.Clone()
		out.Label = cmp.Or(out.Label, existing.Label)
		return out
	default:
		out := existing.Clone()
		out.Label = cmp.Or(out.Label, incoming.Label)
		return out
	}
}

func upsertDrmKeyEntry(dst *[]vault.DrmKeyEntry, in vault.DrmKeyEntry, preferIncoming bool) vault.DrmKeyEntry {
	idx := findDrmIndex(*dst, in.Dsid)
	if idx < 0 {
		out := in.Clone()
		*dst = append(*dst, out)
		return out
	}
	merged := mergeDrmKeyEntry((*dst)[idx], in, preferIncoming)
	(*dst)[idx].Clear()
	(*dst)[idx] = merged
	return merged
}

func mergeDrmKeysInto(dst *[]vault.DrmKeyEntry, src []vault.DrmKeyEntry) {
	for _, in := range src {
		upsertDrmKeyEntry(dst, in, false)
	}
}

func (w *Workspace) drmWriteAllowed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ctx.Err() == nil && (!w.r.cfg.Public || (w.identity != nil && !w.service))
}

func (w *Workspace) viewDrmKeys(ctx context.Context, fn func([]vault.DrmKeyEntry) error) (hasKey, hasVault bool, err error) {
	if !w.r.cfg.Public {
		return w.viewSessionVault(ctx, func(sv *vault.SessionVault) error {
			return fn(sv.DrmKeys)
		})
	}
	sessionKey := w.sessionKey()
	defer clear(sessionKey)
	if len(sessionKey) != vault.KeySize {
		return false, false, nil
	}
	anch, _, innerKey := w.signedInAccount()
	defer clear(innerKey)
	if anch == "" || len(innerKey) != vault.KeySize {
		return true, false, nil
	}
	av, err := w.openAccountVault(ctx, anch, innerKey)
	if fault.Is(err, fault.NotFound) {
		return true, false, nil
	}
	if err != nil {
		return true, true, err
	}
	defer av.Clear()
	return true, true, fn(av.DrmKeys)
}

func (w *Workspace) editDrmKeys(ctx context.Context, sessionKey []byte, fn func(*[]vault.DrmKeyEntry) (bool, error)) error {
	if !w.r.cfg.Public {
		return w.editSessionVault(ctx, sessionKey, func(sv *vault.SessionVault) (bool, error) {
			if !w.drmWriteAllowed() {
				return false, context.Canceled
			}
			return fn(&sv.DrmKeys)
		})
	}
	if len(sessionKey) != vault.KeySize {
		return vault.ErrKey
	}
	anch, _, innerKey := w.signedInAccount()
	defer clear(innerKey)
	if anch == "" || len(innerKey) != vault.KeySize {
		return context.Canceled
	}
	acctLock := w.r.accountLock(anch)
	if err := acctLock.Lock(ctx); err != nil {
		return err
	}
	defer acctLock.Unlock()
	w.mu.Lock()
	allowed := w.ctx.Err() == nil && w.identity != nil && !w.service && w.identity.Anch == anch
	w.mu.Unlock()
	if !allowed {
		return context.Canceled
	}
	av, err := w.openAccountVault(ctx, anch, innerKey)
	if err != nil {
		return err
	}
	defer av.Clear()
	save, err := fn(&av.DrmKeys)
	if err != nil || !save {
		return err
	}
	return w.saveAccountVault(ctx, anch, innerKey, av)
}

// WaitDrm waits for any in-flight FairPlay DRM key acquisition for this workspace.
func (w *Workspace) WaitDrm(ctx context.Context) error {
	w.mu.Lock()
	done := w.drm.done
	running := w.drm.running
	w.mu.Unlock()
	if !running || done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *Workspace) drmEntryState(ctx context.Context, dsidStr string) (exists, ready bool, err error) {
	dsid, err := strconv.ParseUint(dsidStr, 10, 64)
	if err != nil || dsid == 0 {
		return false, false, nil
	}
	_, _, err = w.viewDrmKeys(ctx, func(drmKeys []vault.DrmKeyEntry) error {
		if idx := findDrmIndex(drmKeys, dsid); idx >= 0 {
			exists = true
			ready = len(drmKeys[idx].Keys) > 0
		}
		return nil
	})
	if err != nil {
		return false, false, err
	}
	return exists, ready, nil
}

func (w *Workspace) startDrmFetch(dsid, label string, force bool) bool {
	fetcher, ok := w.r.cfg.Apple.(account.FairPlayFetcher)
	if !ok {
		return false
	}
	if !force {
		if _, ready, err := w.drmEntryState(w.ctx, dsid); err == nil && ready {
			return false
		}
	}
	w.mu.Lock()
	if w.identity == nil || w.identity.Dsid != dsid || w.accountCtx.Err() != nil || w.drm.running {
		w.mu.Unlock()
		return false
	}
	if !w.retainSecrets() {
		w.mu.Unlock()
		return false
	}
	done := make(chan struct{})
	w.drm = drmState{
		running:         true,
		dsid:            dsid,
		done:            done,
		autoCheckedDsid: dsid,
		lastStatus:      wire.DrmPending,
	}
	epoch := w.accountCtx
	w.mu.Unlock()

	w.wg.Go(func() {
		defer rawlog.Begin("drm fetch")()
		defer w.releaseSecrets()
		setResult := func(status wire.DrmKeyStatus, code fault.Code) {
			w.mu.Lock()
			if w.drm.dsid == dsid && w.drm.done == done {
				w.drm.lastStatus = status
				w.drm.lastError = code
			}
			w.mu.Unlock()
		}
		defer func() {
			w.mu.Lock()
			if w.drm.dsid == dsid && w.drm.done == done {
				w.drm.running = false
				w.drm.done = nil
			}
			close(done)
			w.mu.Unlock()
		}()

		if !force {
			if _, ready, err := w.drmEntryState(epoch, dsid); err == nil && ready {
				setResult(wire.DrmReady, "")
				return
			}
		}

		ctx, cancel := context.WithTimeout(w.r.cfg.Trace(epoch), drmFetchTimeout)
		defer cancel()
		if err := w.apple.Lock(ctx); err != nil {
			rawlog.Log("drm fetch lock error=%s", rawlog.Error(err))
			setResult(wire.DrmFailed, fault.DrmUnavailable)
			return
		}
		defer w.apple.Unlock()

		var fetched applekit.FairPlayAccountKeys
		err := w.callWithAuth(ctx, func(auth *applekit.Authenticator, s account.Session) error {
			var fetchErr error
			fetched, fetchErr = fetcher.FetchFairPlayKeys(ctx, auth, s)
			return fetchErr
		})
		defer fetched.Clear()
		if err != nil {
			status, code := classifyDrmFetchFailure(err)
			rawlog.Log("drm fetch failed status=%s code=%s error=%s", status, code, rawlog.Error(err))
			setResult(status, code)
			return
		}

		sessionKey := w.sessionKey()
		defer clear(sessionKey)
		if len(sessionKey) != vault.KeySize {
			rawlog.Log("drm fetch failed code=%s", fault.SessionKeyRequired)
			setResult(wire.DrmFailed, fault.SessionKeyRequired)
			return
		}

		if _, code := w.storeFetchedDrmKeys(epoch, sessionKey, dsid, label, wire.DrmSourceAuto, fetched); code != "" {
			rawlog.Log("drm fetch store failed code=%s", code)
			setResult(wire.DrmFailed, code)
		} else {
			setResult(wire.DrmReady, "")
			rawlog.Log("drm fetch ready keys=%d", len(fetched.Keys))
		}
	})
	return true
}

func (w *Workspace) maybeStartAutoDrmFetch(ctx context.Context, dsid, label string) {
	if _, ok := w.r.cfg.Apple.(account.FairPlayFetcher); !ok {
		return
	}
	hasEntry, _, err := w.drmEntryState(ctx, dsid)
	if err != nil {
		w.mu.Lock()
		if w.drm.autoCheckedDsid == dsid {
			w.drm.autoCheckedDsid = ""
		}
		w.mu.Unlock()
		return
	}
	if hasEntry {
		return
	}
	w.startDrmFetch(dsid, label, false)
}

func (w *Workspace) saveDrmKeySecret(ctx context.Context, sessionKey []byte, dsidStr, label string, source wire.DrmKeySource, base account.DrmKeySecret) (wire.DrmKeySummary, error) {
	if ctx.Err() != nil {
		return wire.DrmKeySummary{}, ctx.Err()
	}
	var summary wire.DrmKeySummary
	err := w.editDrmKeys(ctx, sessionKey, func(drmKeys *[]vault.DrmKeyEntry) (bool, error) {
		dsidUint := base.Dsid
		if dsidUint == 0 {
			dsidUint, _ = strconv.ParseUint(dsidStr, 10, 64)
		}
		nowText := time.Now().UTC().Format(time.RFC3339)
		in := vault.DrmKeyEntry{
			Dsid:      dsidUint,
			UserId:    base.User,
			Label:     label,
			Source:    source,
			Keys:      slices.Clone(base.Keys),
			UpdatedAt: nowText,
		}
		defer in.Clear()
		entry := upsertDrmKeyEntry(drmKeys, in, true)
		actor := w.Actor()
		summary = wire.DrmKeySummary{
			Dsid:      dsidStr,
			Label:     entry.Label,
			UserHex:   account.DrmUserHex(entry.UserId),
			KeyIds:    entry.KeyIds(),
			Source:    entry.Source,
			Current:   actor.SignedIn && dsidStr == actor.Dsid,
			UpdatedAt: entry.UpdatedAt,
		}
		return true, nil
	})
	if errors.Is(err, vault.ErrKey) {
		return wire.DrmKeySummary{}, fault.SessionKeyRequired
	}
	if err != nil {
		return wire.DrmKeySummary{}, err
	}
	return summary, nil
}

func (w *Workspace) storeFetchedDrmKeys(ctx context.Context, sessionKey []byte, dsidStr, label string, source wire.DrmKeySource, fetched applekit.FairPlayAccountKeys) (wire.DrmKeySummary, fault.Code) {
	entries := make([]account.DrmKeyModel, len(fetched.Keys))
	for i, k := range fetched.Keys {
		entries[i] = account.DrmKeyModel{KeyId: k.KeyId, ModelKey: k.ModelKey}
	}
	base := account.DrmKeySecret{Dsid: fetched.Dsid, User: fetched.User, Keys: entries}
	defer base.Clear()
	summary, err := w.saveDrmKeySecret(ctx, sessionKey, dsidStr, label, source, base)
	if err != nil {
		var code fault.Code
		if errors.As(err, &code) {
			return wire.DrmKeySummary{}, code
		}
		return wire.DrmKeySummary{}, fault.StorageFailed
	}
	return summary, ""
}

func classifyDrmFetchFailure(err error) (wire.DrmKeyStatus, fault.Code) {
	if errors.Is(err, applekit.ErrMachineAuthorizationLimit) {
		return wire.DrmLimitReached, fault.DrmSlotLimit
	}
	if errors.Is(err, applekit.ErrAccountDrmKeysAbsent) {
		return wire.DrmFailed, fault.DrmNoAccountKeys
	}
	var code fault.Code
	if errors.As(err, &code) {
		return wire.DrmFailed, code
	}
	return wire.DrmFailed, fault.DrmUnavailable
}

// DrmStatus reads the current account's FairPlay DRM key readiness.
func (w *Workspace) DrmStatus(ctx context.Context, dsidStr string) (wire.DrmAccountStatus, error) {
	out := wire.DrmAccountStatus{Status: wire.DrmAbsent, KeyIds: []int64{}}
	dsid, err := strconv.ParseUint(dsidStr, 10, 64)
	if err != nil || dsid == 0 {
		return out, nil
	}
	_, _, err = w.viewDrmKeys(ctx, func(drmKeys []vault.DrmKeyEntry) error {
		if idx := findDrmIndex(drmKeys, dsid); idx >= 0 && len(drmKeys[idx].Keys) > 0 {
			entry := drmKeys[idx]
			out.Status = wire.DrmReady
			out.UserHex = account.DrmUserHex(entry.UserId)
			out.KeyIds = entry.KeyIds()
			out.UpdatedAt = entry.UpdatedAt
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	w.mu.Lock()
	if w.drm.dsid == dsidStr {
		if w.drm.running {
			out.Status = wire.DrmPending
			out.Error = ""
		} else if out.Status != wire.DrmReady && w.drm.lastStatus != "" && w.drm.lastStatus != wire.DrmReady {
			out.Status = w.drm.lastStatus
			out.Error = w.drm.lastError
		}
	}
	w.mu.Unlock()
	return out, nil
}

// RetryDrmKey re-triggers FairPlay DRM key acquisition for the currently signed-in account.
func (w *Workspace) RetryDrmKey(ctx context.Context) error {
	identity, _, err := w.signedIn()
	if err != nil {
		return err
	}
	if !w.Unlocked() {
		return fault.SessionKeyRequired
	}
	w.mu.Lock()
	running := w.drm.running
	w.mu.Unlock()
	if running {
		return fault.Busy
	}
	if !w.startDrmFetch(identity.Dsid, cmp.Or(identity.Login, identity.Name), true) {
		return fault.DrmUnavailable
	}
	return nil
}

func (w *Workspace) refreshDownloadDrmKeys(ctx context.Context, dsidStr string, missingKeyId uint32) (account.DrmKeySecret, bool) {
	if w.WaitDrm(ctx) != nil {
		return account.DrmKeySecret{}, false
	}
	loadSecret := func() (account.DrmKeySecret, bool) {
		secret, ok := w.openDrmSecret(ctx, dsidStr, false)
		if !ok {
			return account.DrmKeySecret{}, false
		}
		for _, k := range secret.Keys {
			if k.KeyId == missingKeyId {
				return secret, true
			}
		}
		secret.Clear()
		return account.DrmKeySecret{}, false
	}
	if secret, ok := loadSecret(); ok {
		return secret, true
	}
	w.mu.Lock()
	var label string
	valid := w.identity != nil && w.identity.Dsid == dsidStr && w.accountCtx.Err() == nil
	if valid {
		label = cmp.Or(w.identity.Login, w.identity.Name)
	}
	w.mu.Unlock()
	if !valid {
		return account.DrmKeySecret{}, false
	}
	w.startDrmFetch(dsidStr, label, true)
	if w.WaitDrm(ctx) != nil {
		return account.DrmKeySecret{}, false
	}
	return loadSecret()
}

func summarizeDrmKeys(drmKeys []vault.DrmKeyEntry, actor Actor) []wire.DrmKeySummary {
	items := make([]wire.DrmKeySummary, 0, len(drmKeys))
	for _, entry := range drmKeys {
		if len(entry.Keys) == 0 {
			continue
		}
		dsidStr := strconv.FormatUint(entry.Dsid, 10)
		items = append(items, wire.DrmKeySummary{
			Dsid:      dsidStr,
			Label:     entry.Label,
			UserHex:   account.DrmUserHex(entry.UserId),
			KeyIds:    entry.KeyIds(),
			Source:    entry.Source,
			Current:   actor.SignedIn && dsidStr == actor.Dsid,
			UpdatedAt: entry.UpdatedAt,
		})
	}
	slices.SortFunc(items, func(a, b wire.DrmKeySummary) int {
		if c := cmp.Compare(b.UpdatedAt, a.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.Dsid, b.Dsid)
	})
	return items
}

// ListDrmKeys returns metadata summaries of all ready DRM keys visible to the workspace.
func (w *Workspace) ListDrmKeys(ctx context.Context) (wire.DrmKeyList, error) {
	items := []wire.DrmKeySummary{}
	_, _, err := w.viewDrmKeys(ctx, func(drmKeys []vault.DrmKeyEntry) error {
		items = summarizeDrmKeys(drmKeys, w.Actor())
		return nil
	})
	if err != nil {
		return wire.DrmKeyList{}, err
	}
	return wire.DrmKeyList{Items: items}, nil
}

// ImportDrmKey validates, seals, and stores a portable FairPlay DRM key.
func (w *Workspace) ImportDrmKey(ctx context.Context, input wire.DrmKeyImportRequest) (wire.DrmKeySummary, error) {
	sessionKey := w.sessionKey()
	defer clear(sessionKey)
	if len(sessionKey) != vault.KeySize {
		rawlog.Log("drm key import error=%s", rawlog.Error(fault.SessionKeyRequired))
		return wire.DrmKeySummary{}, fault.SessionKeyRequired
	}
	incoming, payloadLabel, err := account.DecodePortableDrmKey(input.Data)
	if err != nil {
		rawlog.Log("drm key import error=%s", rawlog.Error(err))
		return wire.DrmKeySummary{}, err
	}
	defer incoming.Clear()

	dsidStr := strconv.FormatUint(incoming.Dsid, 10)
	label := cmp.Or(input.Label, payloadLabel)
	summary, err := w.saveDrmKeySecret(ctx, sessionKey, dsidStr, label, wire.DrmSourceImported, incoming)
	rawlog.Log("drm key import keys=%d error=%s", len(summary.KeyIds), rawlog.Error(err))
	return summary, err
}

// ExportDrmKey formats one DRM keyring entry into portable token and JSON payloads.
func (w *Workspace) ExportDrmKey(ctx context.Context, dsidStr string) (wire.DrmKeyExport, error) {
	var secret account.DrmKeySecret
	var label string
	hasKey, hasVault, err := w.viewDrmKeys(ctx, func(drmKeys []vault.DrmKeyEntry) error {
		dsid, parseErr := strconv.ParseUint(dsidStr, 10, 64)
		if parseErr != nil || dsid == 0 {
			return fault.NotFound
		}
		idx := findDrmIndex(drmKeys, dsid)
		if idx < 0 || len(drmKeys[idx].Keys) == 0 {
			return fault.NotFound
		}
		entry := drmKeys[idx]
		secret = drmSecretFromEntry(entry)
		label = entry.Label
		return nil
	})
	if !hasKey {
		rawlog.Log("drm key export error=%s", rawlog.Error(fault.SessionKeyRequired))
		return wire.DrmKeyExport{}, fault.SessionKeyRequired
	}
	if err != nil {
		if errors.Is(err, vault.ErrKey) {
			err = fault.SessionKeyRequired
		}
		rawlog.Log("drm key export error=%s", rawlog.Error(err))
		return wire.DrmKeyExport{}, err
	}
	if !hasVault {
		return wire.DrmKeyExport{}, fault.NotFound
	}
	defer secret.Clear()
	token, prettyJson, err := account.EncodePortableDrmKey(secret, label)
	if err != nil {
		rawlog.Log("drm key export error=%s", rawlog.Error(err))
		return wire.DrmKeyExport{}, err
	}
	rawlog.Log("drm key export error=none")
	return wire.DrmKeyExport{
		Token:    token,
		Json:     prettyJson,
		Filename: fmt.Sprintf("appleseum-drm-key-%s.json", dsidStr),
	}, nil
}

// DeleteDrmKey removes one account's DRM key from the keyring.
// For the currently signed-in account, keeps an empty-Keys tombstone to prevent auto-fetch.
func (w *Workspace) DeleteDrmKey(ctx context.Context, dsidStr string) error {
	sessionKey := w.sessionKey()
	defer clear(sessionKey)
	if len(sessionKey) != vault.KeySize {
		return fault.SessionKeyRequired
	}
	dsid, err := strconv.ParseUint(dsidStr, 10, 64)
	if err != nil || dsid == 0 {
		return fault.NotFound
	}
	err = w.editDrmKeys(ctx, sessionKey, func(drmKeys *[]vault.DrmKeyEntry) (bool, error) {
		idx := findDrmIndex(*drmKeys, dsid)
		if idx < 0 {
			return false, fault.NotFound
		}
		actor := w.Actor()
		if actor.SignedIn && actor.Dsid == dsidStr {
			if len((*drmKeys)[idx].Keys) == 0 {
				return false, fault.NotFound
			}
			dsidVal, label, source := (*drmKeys)[idx].Dsid, (*drmKeys)[idx].Label, (*drmKeys)[idx].Source
			(*drmKeys)[idx].Clear()
			(*drmKeys)[idx].Dsid = dsidVal
			(*drmKeys)[idx].Label = label
			(*drmKeys)[idx].Source = source
			w.mu.Lock()
			w.drm.autoCheckedDsid = dsidStr
			if w.drm.dsid == dsidStr || (w.identity != nil && w.identity.Dsid == dsidStr) {
				w.drm.lastStatus = ""
				w.drm.lastError = ""
			}
			w.mu.Unlock()
		} else {
			(*drmKeys)[idx].Clear()
			*drmKeys = slices.Delete(*drmKeys, idx, idx+1)
		}
		return true, nil
	})
	rawlog.Log("drm key delete error=%s", rawlog.Error(err))
	return err
}

// ResolveTargetDrmKey picks the newest FairPlay synthesis key for targetDsid.
func (w *Workspace) ResolveTargetDrmKey(ctx context.Context, targetDsid string) (target ipa.TargetKey, err error) {
	defer func() {
		if err != nil {
			rawlog.Log("drm target key error=%s", rawlog.Error(err))
		}
	}()
	hasKey, hasVault, err := w.viewDrmKeys(ctx, func(drmKeys []vault.DrmKeyEntry) error {
		var ready []vault.DrmKeyEntry
		for _, entry := range drmKeys {
			if len(entry.Keys) > 0 {
				ready = append(ready, entry)
			}
		}
		if len(ready) == 0 {
			return fault.DrmKeyMissing
		}
		var chosen vault.DrmKeyEntry
		if targetDsid != "" {
			want, parseErr := strconv.ParseUint(targetDsid, 10, 64)
			if parseErr != nil {
				return fault.NotFound
			}
			idx := findDrmIndex(ready, want)
			if idx < 0 {
				return fault.NotFound
			}
			chosen = ready[idx]
		} else if len(ready) == 1 {
			chosen = ready[0]
		} else if actor := w.Actor(); actor.SignedIn {
			want, _ := strconv.ParseUint(actor.Dsid, 10, 64)
			idx := findDrmIndex(ready, want)
			if idx < 0 {
				return fault.InvalidRequest
			}
			chosen = ready[idx]
		} else {
			return fault.InvalidRequest
		}

		fpKeys, clearKeys := fairPlayKeys(chosen.Keys)
		best, ok := applekit.SelectSynthesizeKey(fpKeys)
		clearKeys()
		if !ok {
			return fault.DrmKeyMissing
		}
		target = ipa.TargetKey{
			Dsid:     chosen.Dsid,
			User:     chosen.UserId,
			KeyId:    best.KeyId,
			Label:    chosen.Label,
			ModelKey: best.ModelKey,
		}
		return nil
	})
	if !hasKey {
		return ipa.TargetKey{}, fault.SessionKeyRequired
	}
	if err != nil {
		if errors.Is(err, vault.ErrKey) {
			return ipa.TargetKey{}, fault.SessionKeyRequired
		}
		return ipa.TargetKey{}, err
	}
	if !hasVault {
		return ipa.TargetKey{}, fault.DrmKeyMissing
	}
	return target, nil
}

// DrmDetailsAuth builds a short-lived FairPlay keyring lookup for inspecting package details.
func (w *Workspace) DrmDetailsAuth(ctx context.Context) (library.DetailsAuth, error) {
	auth, _, _, err := w.DrmPreflight(ctx, false)
	return auth, err
}

// DrmPreflight opens the DRM keyring once to build FairPlay inspection auth, optional key summaries,
// and the current account's 8-hex FairPlay user selector.
func (w *Workspace) DrmPreflight(ctx context.Context, includeKeys bool) (library.DetailsAuth, []wire.DrmKeySummary, string, error) {
	actor := w.Actor()
	var entries []vault.DrmKeyEntry
	var summaries []wire.DrmKeySummary
	hasCurrent := false
	hasAny := false
	var currentDsid uint64
	if actor.SignedIn {
		currentDsid, _ = strconv.ParseUint(actor.Dsid, 10, 64)
	}
	var currentUser uint32
	hasSessionKey, _, err := w.viewDrmKeys(ctx, func(drmKeys []vault.DrmKeyEntry) error {
		if includeKeys {
			summaries = summarizeDrmKeys(drmKeys, actor)
		}
		for _, e := range drmKeys {
			if currentDsid != 0 && e.Dsid == currentDsid && e.UserId != 0 {
				currentUser = e.UserId
			}
			if len(e.Keys) == 0 {
				continue
			}
			hasAny = true
			if currentDsid != 0 && e.Dsid == currentDsid {
				hasCurrent = true
			}
			entries = append(entries, e.Clone())
		}
		return nil
	})
	if err != nil && !errors.Is(err, vault.ErrKey) {
		return library.DetailsAuth{}, nil, "", err
	}
	var currentUserHex string
	if actor.SignedIn && currentDsid != 0 {
		if currentUser != 0 {
			currentUserHex = account.DrmUserHex(currentUser)
		} else {
			currentUserHex = account.DrmUserHex(uint32(currentDsid))
		}
	}
	w.mu.Lock()
	var currentLabel string
	if w.identity != nil && actor.SignedIn && w.identity.Anch == actor.Owner {
		currentLabel = cmp.Or(w.identity.Login, w.identity.Name)
	}
	w.mu.Unlock()

	var mu sync.Mutex
	auth := library.DetailsAuth{
		SessionUnlocked:      hasSessionKey,
		CurrentAccountHasKey: hasCurrent,
		HasAnyReadyKey:       hasAny,
		LookupErr:            func() error { return nil },
		LookupUser: func(user uint32) (string, bool, bool) {
			if user == 0 {
				return "", false, false
			}
			current := currentUserHex != "" && account.DrmUserHex(user) == currentUserHex
			var label string
			if current {
				label = currentLabel
			}
			matched := false
			for _, e := range entries {
				if e.UserId != user {
					continue
				}
				matched = true
				if currentDsid != 0 && e.Dsid == currentDsid && e.Label != "" {
					label = e.Label
					break
				}
				if label == "" && e.Label != "" {
					label = e.Label
				}
			}
			return label, current, matched
		},
	}
	if hasSessionKey {
		auth.LookupKey = func(user, keyId uint32) ([16]byte, bool) {
			var empty [16]byte
			if user == 0 {
				return empty, false
			}
			mu.Lock()
			defer mu.Unlock()
			for _, e := range entries {
				if e.UserId != user {
					continue
				}
				for _, k := range e.Keys {
					if k.KeyId == keyId {
						return k.ModelKey, true
					}
				}
			}
			return empty, false
		}
		auth.Clear = func() {
			mu.Lock()
			for i := range entries {
				entries[i].Clear()
			}
			entries = nil
			mu.Unlock()
		}
	}
	return auth, summaries, currentUserHex, nil
}
