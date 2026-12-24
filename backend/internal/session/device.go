package session

import (
	"cmp"
	"context"
	"fmt"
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

func hasDevice(devices []vault.DeviceEntry, id string) bool {
	return id != "" && findDeviceIndex(devices, id) >= 0
}

func findDeviceIndex(devices []vault.DeviceEntry, id string) int {
	for i := range devices {
		if devices[i].Id == id {
			return i
		}
	}
	return -1
}

func findDeviceIndexByUuid(devices []vault.DeviceEntry, uuid [16]byte) int {
	for i := range devices {
		if devices[i].Record.Uuid == uuid {
			return i
		}
	}
	return -1
}

func latestDeviceIndex(devices []vault.DeviceEntry) int {
	best := 0
	for i := 1; i < len(devices); i++ {
		if devices[i].UpdatedAt > devices[best].UpdatedAt ||
			(devices[i].UpdatedAt == devices[best].UpdatedAt && devices[i].Id > devices[best].Id) {
			best = i
		}
	}
	return best
}

func sortDevices(items []vault.DeviceEntry, currentId string) {
	slices.SortFunc(items, func(a, b vault.DeviceEntry) int {
		aCur := a.Id == currentId
		bCur := b.Id == currentId
		if aCur != bCur {
			if aCur {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(b.UpdatedAt, a.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(b.Id, a.Id)
	})
}

func (w *Workspace) deviceInUseNow(anch, id, currentId string, signedIn bool) bool {
	return (signedIn && id == currentId) || (anch != "" && w.r.deviceInUse(anch, id, ""))
}

func (w *Workspace) summarizeDevices(entries []vault.DeviceEntry, currentId string, signedIn bool, anch string) []wire.DeviceSummary {
	sorted := make([]vault.DeviceEntry, len(entries))
	copy(sorted, entries)
	sortDevices(sorted, currentId)
	items := make([]wire.DeviceSummary, len(sorted))
	for i, entry := range sorted {
		items[i] = account.DeviceSummary(entry, entry.Id == currentId, w.deviceInUseNow(anch, entry.Id, currentId, signedIn))
	}
	return items
}

func filterDevices(devices []vault.DeviceEntry, idSet map[string]bool) ([]vault.DeviceEntry, int) {
	kept := make([]vault.DeviceEntry, 0, len(devices))
	removed := 0
	for _, entry := range devices {
		if idSet[entry.Id] {
			removed++
			continue
		}
		kept = append(kept, entry)
	}
	return kept, removed
}

func clearDeviceEntries(entries []vault.DeviceEntry) {
	for i := range entries {
		clear(entries[i].Record.Idms)
		clear(entries[i].Record.Amd)
	}
}

func (w *Workspace) forEachLocalAccount(ctx context.Context, fn func(anch string, av vault.AccountVault) (bool, error)) error {
	if w.r.cfg.Public {
		return nil
	}
	accounts, err := w.r.db.ListAccounts(ctx)
	if err != nil {
		return err
	}
	for _, row := range accounts {
		if len(row.Vault) == 0 {
			continue
		}
		av, err := vault.OpenAccountVault(w.r.localKey, row.Anch, row.Vault)
		if err != nil {
			return err
		}
		stop, err := fn(row.Anch, av)
		av.Clear()
		if err != nil || stop {
			return err
		}
	}
	return nil
}

func (w *Workspace) signedInAccount() (anch, deviceId string, innerKey []byte) {
	w.mu.Lock()
	if w.identity != nil {
		anch = w.identity.Anch
		deviceId = w.identity.DeviceId
		innerKey = w.innerKeyFor(w.identity.AvInnerKey)
	}
	w.mu.Unlock()
	return anch, deviceId, innerKey
}

func (w *Workspace) updateAccountDevice(ctx context.Context, anch string, innerKey []byte, id string, isActive, signedIn bool, apply func(*vault.DeviceEntry, bool) error) (wire.DeviceSummary, bool, error) {
	var none wire.DeviceSummary
	acctLock := w.r.accountLock(anch)
	if err := acctLock.Lock(ctx); err != nil {
		return none, false, err
	}
	defer acctLock.Unlock()
	av, err := w.openAccountVault(ctx, anch, innerKey)
	if err != nil {
		return none, false, err
	}
	defer av.Clear()
	idx := findDeviceIndex(av.Devices, id)
	if idx < 0 {
		return none, false, nil
	}
	inUse := (isActive && signedIn) || w.r.deviceInUse(anch, id, "")
	if err := apply(&av.Devices[idx], inUse); err != nil {
		rawlog.Log("device change error=%s", rawlog.Error(err))
		return none, true, err
	}
	if err := w.saveAccountVault(ctx, anch, innerKey, av); err != nil {
		return none, true, err
	}
	rawlog.Log("device change error=none")
	return account.DeviceSummary(av.Devices[idx], isActive, inUse), true, nil
}

func (w *Workspace) findLocalDevice(ctx context.Context, id string) (vault.DeviceEntry, string, bool, error) {
	var found vault.DeviceEntry
	var owner string
	ok := false
	err := w.forEachLocalAccount(ctx, func(anch string, av vault.AccountVault) (bool, error) {
		if idx := findDeviceIndex(av.Devices, id); idx >= 0 {
			found = av.Devices[idx].Clone()
			owner = anch
			ok = true
			return true, nil
		}
		return false, nil
	})
	return found, owner, ok, err
}

func (w *Workspace) loadAllLocalAccountDevices(ctx context.Context) ([]vault.DeviceEntry, error) {
	var out []vault.DeviceEntry
	err := w.forEachLocalAccount(ctx, func(_ string, av vault.AccountVault) (bool, error) {
		for _, d := range av.Devices {
			out = append(out, d.Clone())
		}
		return false, nil
	})
	return out, err
}

func (w *Workspace) checkActiveDeviceChangeBusy(ctx context.Context, active bool) error {
	w.mu.Lock()
	busy := w.login.busy || (active && (w.catalog.status == wire.CatalogLoading || w.stagePending() || (w.identity != nil && w.login.verification)))
	w.mu.Unlock()
	if busy {
		return fault.Busy
	}
	if active {
		running, err := w.r.db.SessionTransfersRunning(ctx, w.Id)
		if err != nil {
			return err
		}
		if running {
			return fault.Busy
		}
	}
	return nil
}

func (w *Workspace) deviceListResponse(items []vault.DeviceEntry, currentId string, signedIn bool, anch string) wire.DeviceList {
	return wire.DeviceList{
		Items:      w.summarizeDevices(items, currentId, signedIn, anch),
		Models:     account.DeviceModels(),
		OsVersions: account.MacOsVersions(),
	}
}

func mergeImportedDevices(devices *[]vault.DeviceEntry, records []applekit.DeviceRecord, nowText string, onOverwrite func(vault.DeviceEntry) error) ([]vault.DeviceEntry, error) {
	var out []vault.DeviceEntry
	for _, rec := range records {
		if idx := findDeviceIndexByUuid(*devices, rec.Uuid); idx >= 0 {
			if onOverwrite != nil {
				if err := onOverwrite((*devices)[idx]); err != nil {
					return nil, err
				}
			}
			(*devices)[idx].Record = cloneDeviceRecord(rec)
			(*devices)[idx].UpdatedAt = nowText
			out = append(out, (*devices)[idx].Clone())
		} else {
			entry := vault.DeviceEntry{Id: db.NewId(), Record: cloneDeviceRecord(rec), UpdatedAt: nowText}
			*devices = append(*devices, entry)
			out = append(out, entry.Clone())
		}
	}
	return out, nil
}

func (w *Workspace) requireDeviceAccess() ([]byte, error) {
	w.mu.Lock()
	service := w.service
	w.mu.Unlock()
	if service {
		return nil, fault.ActionUnavailable
	}
	sessionKey := w.sessionKey()
	if len(sessionKey) != vault.KeySize {
		clear(sessionKey)
		return nil, fault.SessionKeyRequired
	}
	return sessionKey, nil
}

func (w *Workspace) deviceSettingsOf(ctx context.Context, anch string, innerKey []byte, deviceId string) (applekit.DeviceSettings, bool) {
	av, err := w.openAccountVault(ctx, anch, innerKey)
	if err != nil {
		return applekit.DeviceSettings{}, false
	}
	defer av.Clear()
	idx := findDeviceIndex(av.Devices, deviceId)
	if idx < 0 {
		return applekit.DeviceSettings{}, false
	}
	return av.Devices[idx].Record.Settings, true
}

func (w *Workspace) visibleDevices(ctx context.Context, sv vault.SessionVault) (items []vault.DeviceEntry, anch string, err error) {
	if w.r.cfg.Public {
		if sv.Auth == nil {
			out := make([]vault.DeviceEntry, len(sv.GuestDevices))
			for i, d := range sv.GuestDevices {
				out[i] = d.Clone()
			}
			return out, "", nil
		}
		innerKey := w.innerKeyFor(sv.Auth.AvInnerKey)
		defer clear(innerKey)
		av, avErr := w.openAccountVault(ctx, sv.Auth.AccountAnch, innerKey)
		if avErr != nil {
			return nil, "", avErr
		}
		defer av.Clear()
		out := make([]vault.DeviceEntry, len(av.Devices))
		for i, d := range av.Devices {
			out[i] = d.Clone()
		}
		return out, sv.Auth.AccountAnch, nil
	}
	allLocal, err := w.loadAllLocalAccountDevices(ctx)
	if err != nil {
		return nil, "", err
	}
	out := make([]vault.DeviceEntry, 0, len(sv.GuestDevices)+len(allLocal))
	for _, d := range sv.GuestDevices {
		out = append(out, d.Clone())
	}
	out = append(out, allLocal...)
	if sv.Auth != nil {
		anch = sv.Auth.AccountAnch
	}
	return out, anch, nil
}

// ListDevices returns virtual devices visible to the workspace.
// In public mode before login, returns GuestDevices (initially empty, no auto-creation).
// In local mode, returns GuestDevices plus all local account devices, creating an initial device if none exist.
func (w *Workspace) ListDevices(ctx context.Context) (wire.DeviceList, error) {
	sessionKey, err := w.requireDeviceAccess()
	if err != nil {
		return wire.DeviceList{}, err
	}
	defer clear(sessionKey)

	sv, _, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		return wire.DeviceList{}, err
	}
	defer sv.Clear()

	combined, anch, err := w.visibleDevices(ctx, sv)
	if err != nil {
		return wire.DeviceList{}, err
	}
	defer clearDeviceEntries(combined)
	if w.r.cfg.Public || len(combined) > 0 || sv.Auth != nil {
		return w.deviceListResponse(combined, sv.DeviceId, sv.Auth != nil, anch), nil
	}

	if err := w.apple.Lock(ctx); err != nil {
		return wire.DeviceList{}, err
	}
	defer w.apple.Unlock()
	// Re-check under w.apple so concurrent first requests share the same initial device.
	allLocal, err := w.loadAllLocalAccountDevices(ctx)
	if err != nil {
		return wire.DeviceList{}, err
	}
	defer clearDeviceEntries(allLocal)
	var items []vault.DeviceEntry
	var deviceId string
	if err := w.editSessionVault(ctx, sessionKey, func(freshSv *vault.SessionVault) (bool, error) {
		if len(allLocal) > 0 || len(freshSv.GuestDevices) > 0 {
			items = make([]vault.DeviceEntry, 0, len(freshSv.GuestDevices)+len(allLocal))
			for _, d := range freshSv.GuestDevices {
				items = append(items, d.Clone())
			}
			for _, d := range allLocal {
				items = append(items, d.Clone())
			}
			deviceId = freshSv.DeviceId
			return false, nil
		}
		rec, recErr := applekit.NewDeviceRecord()
		if recErr != nil {
			return false, recErr
		}
		entry := vault.DeviceEntry{
			Id:        db.NewId(),
			Record:    rec,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		}
		freshSv.GuestDevices = append(freshSv.GuestDevices, entry)
		freshSv.DeviceId = entry.Id
		items = []vault.DeviceEntry{entry}
		deviceId = entry.Id
		return true, nil
	}); err != nil {
		return wire.DeviceList{}, err
	}
	return w.deviceListResponse(items, deviceId, false, ""), nil
}

// CreateDevice adds a new virtual device with a random model to accountVault (signed in)
// or sessionVault.GuestDevices (signed out), activating it only when none is active.
func (w *Workspace) CreateDevice(ctx context.Context) (wire.DeviceSummary, error) {
	sessionKey, err := w.requireDeviceAccess()
	if err != nil {
		return wire.DeviceSummary{}, err
	}
	defer clear(sessionKey)
	if !w.apple.TryLock() {
		return wire.DeviceSummary{}, fault.Busy
	}
	defer w.apple.Unlock()

	rec, err := applekit.NewDeviceRecord()
	if err != nil {
		return wire.DeviceSummary{}, err
	}
	entry := vault.DeviceEntry{
		Id:        db.NewId(),
		Record:    rec,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}

	anch, _, innerKey := w.signedInAccount()
	defer clear(innerKey)

	if anch != "" {
		acctLock := w.r.accountLock(anch)
		if err := acctLock.Lock(ctx); err != nil {
			return wire.DeviceSummary{}, err
		}
		defer acctLock.Unlock()
		av, err := w.openAccountVault(ctx, anch, innerKey)
		if err != nil {
			return wire.DeviceSummary{}, err
		}
		defer av.Clear()
		av.Devices = append(av.Devices, entry)
		if err := w.saveAccountVault(ctx, anch, innerKey, av); err != nil {
			return wire.DeviceSummary{}, err
		}
		return account.DeviceSummary(entry, false, false), nil
	}

	activated := false
	if err := w.editSessionVault(ctx, sessionKey, func(sv *vault.SessionVault) (bool, error) {
		sv.GuestDevices = append(sv.GuestDevices, entry)
		if sv.DeviceId == "" || (w.r.cfg.Public && !hasDevice(sv.GuestDevices, sv.DeviceId)) {
			sv.DeviceId = entry.Id
			activated = true
		}
		return true, nil
	}); err != nil {
		return wire.DeviceSummary{}, err
	}
	return account.DeviceSummary(entry, activated, false), nil
}

// ImportDevices decodes and saves one or more portable virtual devices.
func (w *Workspace) ImportDevices(ctx context.Context, input wire.DeviceImportRequest) (wire.DeviceImportResult, error) {
	sessionKey, err := w.requireDeviceAccess()
	if err != nil {
		return wire.DeviceImportResult{}, err
	}
	defer clear(sessionKey)

	records, err := account.DecodePortableDevices(input.Data)
	if err != nil {
		return wire.DeviceImportResult{}, err
	}
	if !w.apple.TryLock() {
		return wire.DeviceImportResult{}, fault.Busy
	}
	defer w.apple.Unlock()

	if err := w.checkActiveDeviceChangeBusy(ctx, false); err != nil {
		return wire.DeviceImportResult{}, err
	}

	nowText := time.Now().UTC().Format(time.RFC3339)

	anch, activeId, innerKey := w.signedInAccount()
	defer clear(innerKey)

	if anch != "" {
		acctLock := w.r.accountLock(anch)
		if err := acctLock.Lock(ctx); err != nil {
			return wire.DeviceImportResult{}, err
		}
		defer acctLock.Unlock()
		av, err := w.openAccountVault(ctx, anch, innerKey)
		if err != nil {
			return wire.DeviceImportResult{}, err
		}
		defer av.Clear()
		endSession := false
		out, err := mergeImportedDevices(&av.Devices, records, nowText, func(existing vault.DeviceEntry) error {
			if existing.Id != activeId {
				return nil
			}
			if err := w.checkActiveDeviceChangeBusy(ctx, true); err != nil {
				return err
			}
			if w.r.deviceInUse(anch, existing.Id, w.Id) {
				return fault.Busy
			}
			endSession = true
			return nil
		})
		if err != nil {
			return wire.DeviceImportResult{}, err
		}
		if !endSession {
			if err := w.saveAccountVault(ctx, anch, innerKey, av); err != nil {
				return wire.DeviceImportResult{}, err
			}
			return wire.DeviceImportResult{Items: w.summarizeDevices(out, activeId, true, anch)}, nil
		}
		sealedAv, err := vault.SealAccountVault(innerKey, anch, av)
		if err != nil {
			return wire.DeviceImportResult{}, err
		}
		w.sessionVaultMu.Lock()
		defer w.sessionVaultMu.Unlock()
		sv, _, err := w.openSessionVault(ctx, sessionKey)
		if err != nil {
			return wire.DeviceImportResult{}, err
		}
		defer sv.Clear()
		if sv.Auth == nil || sv.Auth.AccountAnch != anch {
			return wire.DeviceImportResult{}, fault.SignInRequired
		}
		sv.ClearAuth(w.r.cfg.Public)
		sealedSv, err := vault.SealSessionVault(sessionKey, w.Id, sv)
		if err != nil {
			return wire.DeviceImportResult{}, err
		}
		if err := w.r.db.CommitAppleSave(ctx, anch, sealedAv, w.Id, sealedSv, true); err != nil {
			return wire.DeviceImportResult{}, err
		}
		w.mu.Lock()
		w.accountCancel()
		w.clearAccountStateLocked()
		w.mu.Unlock()
		return wire.DeviceImportResult{Items: w.summarizeDevices(out, activeId, false, anch)}, nil
	}

	if err := w.checkActiveDeviceChangeBusy(ctx, true); err != nil {
		return wire.DeviceImportResult{}, err
	}
	var out []vault.DeviceEntry
	var deviceId string
	if err := w.editSessionVault(ctx, sessionKey, func(sv *vault.SessionVault) (bool, error) {
		var mergeErr error
		out, mergeErr = mergeImportedDevices(&sv.GuestDevices, records, nowText, nil)
		if mergeErr != nil {
			return false, mergeErr
		}
		if (sv.DeviceId == "" || (w.r.cfg.Public && !hasDevice(sv.GuestDevices, sv.DeviceId))) && len(out) > 0 {
			sv.DeviceId = out[0].Id
		}
		deviceId = sv.DeviceId
		return true, nil
	}); err != nil {
		return wire.DeviceImportResult{}, err
	}
	return wire.DeviceImportResult{Items: w.summarizeDevices(out, deviceId, false, "")}, nil
}

// UpdateDevice updates the settings of a virtual device.
// Hardware Model can only be changed while the device is unlocked (not provisioned or in use).
func (w *Workspace) UpdateDevice(ctx context.Context, id string, input wire.DeviceSettings) (wire.DeviceSummary, error) {
	var none wire.DeviceSummary
	sessionKey, err := w.requireDeviceAccess()
	if err != nil {
		return none, err
	}
	defer clear(sessionKey)
	requested, err := account.AppleSettings(input)
	if err != nil {
		return none, fault.InvalidDeviceSettings
	}
	if !w.apple.TryLock() {
		return none, fault.Busy
	}
	defer w.apple.Unlock()

	sv, _, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		return none, err
	}
	isActive := id == sv.DeviceId
	isGuest := findDeviceIndex(sv.GuestDevices, id) >= 0
	sv.Clear()

	if err := w.checkActiveDeviceChangeBusy(ctx, isActive); err != nil {
		return none, err
	}

	applySettings := func(entry *vault.DeviceEntry, inUse bool) error {
		if requested.Model != entry.Record.Settings.Model && account.DeviceModelLocked(entry.Record, inUse) {
			return fault.InvalidDeviceSettings
		}
		settings := requested
		if unchanged := account.DeviceSettings(entry.Record.Settings); unchanged.Locale == input.Locale && unchanged.TimeZone == input.TimeZone {
			settings = entry.Record.Settings
			settings.Model = requested.Model
			settings.OsVersion = input.OsVersion
		}
		if !applekit.ValidDeviceSettings(settings) {
			return fault.InvalidDeviceSettings
		}
		entry.Record.Settings = settings
		entry.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		return nil
	}

	if isGuest {
		var summary wire.DeviceSummary
		err := w.editSessionVault(ctx, sessionKey, func(sv *vault.SessionVault) (bool, error) {
			idx := findDeviceIndex(sv.GuestDevices, id)
			if idx < 0 {
				return false, fault.NotFound
			}
			if err := applySettings(&sv.GuestDevices[idx], false); err != nil {
				rawlog.Log("device change error=%s", rawlog.Error(err))
				return false, err
			}
			summary = account.DeviceSummary(sv.GuestDevices[idx], isActive, false)
			return true, nil
		})
		if err != nil {
			return none, err
		}
		rawlog.Log("device change error=none")
		return summary, nil
	}

	signedInAnch, _, signedInKey := w.signedInAccount()
	defer clear(signedInKey)
	signedIn := signedInAnch != ""
	if signedIn {
		summary, found, err := w.updateAccountDevice(ctx, signedInAnch, signedInKey, id, isActive, true, applySettings)
		if err != nil || found {
			return summary, err
		}
	}

	// Local mode: allow updating devices across local accounts.
	if !w.r.cfg.Public {
		_, owner, found, err := w.findLocalDevice(ctx, id)
		if err != nil {
			return none, err
		}
		if found {
			summary, updated, err := w.updateAccountDevice(ctx, owner, w.r.localKey, id, isActive, signedIn && owner == signedInAnch, applySettings)
			if err != nil || updated {
				return summary, err
			}
		}
	}

	return none, fault.NotFound
}

// ActivateDevice switches the workspace's selected virtual device, ending any active Apple session.
// In public mode, the browser session remains open so immediate re-login uses the selected device.
func (w *Workspace) ActivateDevice(ctx context.Context, id string) (wire.DeviceSummary, error) {
	var none wire.DeviceSummary
	sessionKey, err := w.requireDeviceAccess()
	if err != nil {
		return none, err
	}
	defer clear(sessionKey)
	if !w.apple.TryLock() {
		return none, fault.Busy
	}
	defer w.apple.Unlock()

	if err := w.checkActiveDeviceChangeBusy(ctx, true); err != nil {
		return none, err
	}

	peek, _, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		return none, err
	}
	var target vault.DeviceEntry
	found := false
	if idx := findDeviceIndex(peek.GuestDevices, id); idx >= 0 {
		target = peek.GuestDevices[idx].Clone()
		found = true
	}
	peek.Clear()

	signedInAnch, _, signedInKey := w.signedInAccount()
	defer clear(signedInKey)
	if !found && signedInAnch != "" {
		acctLock := w.r.accountLock(signedInAnch)
		if err := acctLock.Lock(ctx); err != nil {
			return none, err
		}
		defer acctLock.Unlock()
		av, avErr := w.openAccountVault(ctx, signedInAnch, signedInKey)
		if avErr != nil {
			return none, avErr
		}
		if idx := findDeviceIndex(av.Devices, id); idx >= 0 {
			target = av.Devices[idx].Clone()
			found = true
		}
		av.Clear()
	}
	if !found && !w.r.cfg.Public {
		entry, _, ok, lErr := w.findLocalDevice(ctx, id)
		if lErr != nil {
			return none, lErr
		}
		if ok {
			target = entry
			found = true
		}
	}
	if !found {
		return none, fault.NotFound
	}

	w.sessionVaultMu.Lock()
	defer w.sessionVaultMu.Unlock()
	sv, _, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		return none, err
	}
	defer sv.Clear()
	if id == sv.DeviceId {
		anch := ""
		if sv.Auth != nil {
			anch = sv.Auth.AccountAnch
		}
		inUse := sv.Auth != nil || (anch != "" && w.r.deviceInUse(anch, id, ""))
		return account.DeviceSummary(target, true, inUse), nil
	}

	signedIn := sv.Auth != nil
	sv.DeviceId = id
	if signedIn {
		sv.ClearAuth(w.r.cfg.Public)
		sealedSv, err := vault.SealSessionVault(sessionKey, w.Id, sv)
		if err != nil {
			return none, err
		}
		if err := w.r.db.UpdateSessionVaultAndCancel(ctx, w.Id, sealedSv); err != nil {
			return none, err
		}
		w.mu.Lock()
		w.accountCancel()
		w.clearAccountStateLocked()
		w.mu.Unlock()
	} else {
		if err := w.saveSessionVault(ctx, sessionKey, sv); err != nil {
			return none, err
		}
	}
	inUse := signedInAnch != "" && w.r.deviceInUse(signedInAnch, id, w.Id)
	return account.DeviceSummary(target, true, inUse), nil
}

// ExportDevices exports one or more visible virtual devices into portable token/JSON form.
func (w *Workspace) ExportDevices(ctx context.Context, ids []string) (wire.DeviceExport, error) {
	sessionKey, err := w.requireDeviceAccess()
	if err != nil {
		return wire.DeviceExport{}, err
	}
	defer clear(sessionKey)

	sv, _, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		return wire.DeviceExport{}, err
	}
	defer sv.Clear()

	items, _, err := w.visibleDevices(ctx, sv)
	if err != nil {
		return wire.DeviceExport{}, err
	}
	defer clearDeviceEntries(items)

	visible := make(map[string]applekit.DeviceRecord, len(items))
	for _, entry := range items {
		visible[entry.Id] = entry.Record
	}

	records := make([]applekit.DeviceRecord, len(ids))
	for i, id := range ids {
		rec, ok := visible[id]
		if !ok {
			return wire.DeviceExport{}, fault.NotFound
		}
		records[i] = rec
	}
	token, prettyJson, err := account.EncodePortableDevices(records)
	if err != nil {
		return wire.DeviceExport{}, err
	}
	filename := fmt.Sprintf("appleseum-devices-%d.json", len(records))
	if len(records) == 1 {
		filename = fmt.Sprintf("appleseum-device-%s.json", applekit.DeviceProfileOf(records[0]).Guid)
	}
	return wire.DeviceExport{
		Token:    token,
		Json:     prettyJson,
		Filename: filename,
		Count:    len(records),
	}, nil
}

// DeleteDevices removes virtual devices.
// When signed out in public mode, even the currently selected guest device may be deleted.
func (w *Workspace) DeleteDevices(ctx context.Context, ids []string) error {
	sessionKey, err := w.requireDeviceAccess()
	if err != nil {
		return err
	}
	defer clear(sessionKey)
	if !w.apple.TryLock() {
		return fault.Busy
	}
	defer w.apple.Unlock()

	w.mu.Lock()
	busy := w.login.busy || w.stagePending()
	w.mu.Unlock()
	if busy {
		return fault.Busy
	}
	anch, activeId, innerKey := w.signedInAccount()
	defer clear(innerKey)

	idSet := make(map[string]bool, len(ids))
	for _, id := range ids {
		idSet[id] = true
	}

	if anch == "" && w.r.cfg.Public {
		return w.editSessionVault(ctx, sessionKey, func(sv *vault.SessionVault) (bool, error) {
			kept, deleted := filterDevices(sv.GuestDevices, idSet)
			if deleted != len(idSet) {
				return false, fault.NotFound
			}
			sv.GuestDevices = kept
			if idSet[sv.DeviceId] {
				if len(kept) > 0 {
					sv.DeviceId = kept[0].Id
				} else {
					sv.DeviceId = ""
				}
			}
			return true, nil
		})
	}

	if w.r.cfg.Public {
		return w.deletePublicAccountDevices(ctx, anch, activeId, innerKey, idSet)
	}
	return w.deleteLocalDevices(ctx, sessionKey, idSet)
}

func (w *Workspace) deletePublicAccountDevices(ctx context.Context, anch, activeId string, innerKey []byte, idSet map[string]bool) error {
	acctLock := w.r.accountLock(anch)
	if err := acctLock.Lock(ctx); err != nil {
		return err
	}
	defer acctLock.Unlock()
	if idSet[activeId] {
		return fault.DeviceInUse
	}
	for id := range idSet {
		if w.r.deviceInUse(anch, id, w.Id) {
			return fault.DeviceInUse
		}
	}
	av, err := w.openAccountVault(ctx, anch, innerKey)
	if err != nil {
		return err
	}
	defer av.Clear()
	kept, deleted := filterDevices(av.Devices, idSet)
	if deleted != len(idSet) {
		return fault.NotFound
	}
	av.Devices = kept
	return w.saveAccountVault(ctx, anch, innerKey, av)
}

// deleteLocalDevices removes devices across GuestDevices and all local accounts.
func (w *Workspace) deleteLocalDevices(ctx context.Context, sessionKey []byte, idSet map[string]bool) error {
	sv, _, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		return err
	}
	localActiveId := sv.DeviceId
	_, guestDeleted := filterDevices(sv.GuestDevices, idSet)
	sv.Clear()
	if idSet[localActiveId] {
		return fault.DeviceInUse
	}
	deleted := guestDeleted
	var dirtyAnchs []string
	if err := w.forEachLocalAccount(ctx, func(rowAnch string, av vault.AccountVault) (bool, error) {
		_, removed := filterDevices(av.Devices, idSet)
		if removed > 0 {
			deleted += removed
			dirtyAnchs = append(dirtyAnchs, rowAnch)
		}
		return false, nil
	}); err != nil {
		return err
	}
	if deleted != len(idSet) {
		return fault.NotFound
	}
	slices.Sort(dirtyAnchs)
	for _, rowAnch := range dirtyAnchs {
		acctLock := w.r.accountLock(rowAnch)
		if err := acctLock.Lock(ctx); err != nil {
			return err
		}
		av, openErr := w.openAccountVault(ctx, rowAnch, w.r.localKey)
		if openErr != nil {
			acctLock.Unlock()
			return openErr
		}
		kept, _ := filterDevices(av.Devices, idSet)
		av.Devices = kept
		saveErr := w.saveAccountVault(ctx, rowAnch, w.r.localKey, av)
		av.Clear()
		acctLock.Unlock()
		if saveErr != nil {
			return saveErr
		}
	}
	if guestDeleted > 0 {
		return w.editSessionVault(ctx, sessionKey, func(sv *vault.SessionVault) (bool, error) {
			sv.GuestDevices, _ = filterDevices(sv.GuestDevices, idSet)
			return true, nil
		})
	}
	return nil
}
