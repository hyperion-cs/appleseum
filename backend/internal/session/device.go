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
	return (signedIn && id == currentId) || w.r.deviceInUse(anch, id, "")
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

func (w *Workspace) updateAccountDevice(ctx context.Context, anch string, innerKey []byte, id string, isActive bool, apply func(*vault.DeviceEntry, bool) error) (wire.DeviceSummary, bool, error) {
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
	inUse := isActive || w.r.deviceInUse(anch, id, "")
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
	if !w.r.cfg.Public {
		var settings applekit.DeviceSettings
		found := false
		_, _, err := w.viewSessionVault(ctx, func(sv *vault.SessionVault) error {
			if idx := findDeviceIndex(sv.GuestDevices, deviceId); idx >= 0 {
				settings = sv.GuestDevices[idx].Record.Settings
				found = true
			}
			return nil
		})
		if err != nil {
			return applekit.DeviceSettings{}, false
		}
		return settings, found
	}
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
	out := make([]vault.DeviceEntry, len(sv.GuestDevices))
	for i, d := range sv.GuestDevices {
		out[i] = d.Clone()
	}
	if sv.Auth != nil {
		anch = sv.Auth.AccountAnch
	}
	return out, anch, nil
}

// ListDevices returns virtual devices visible to the workspace without auto-creating one.
// In public mode, returns GuestDevices (signed out) or accountVault.Devices (signed in).
// In local mode, returns the unified local device pool stored in sessionVault.GuestDevices.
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
	return w.deviceListResponse(combined, sv.DeviceId, sv.Auth != nil, anch), nil
}

// CreateDevice adds a new virtual device with a random model to accountVault (public signed in)
// or sessionVault.GuestDevices (local or public signed out), activating it only when signed out with an empty pool.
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

	if w.r.cfg.Public && anch != "" {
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
		wasEmpty := len(sv.GuestDevices) == 0
		sv.GuestDevices = append(sv.GuestDevices, entry)
		if sv.Auth == nil && wasEmpty {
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

	if w.r.cfg.Public && anch != "" {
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
		defer clearDeviceEntries(out)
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
		sv.ClearAuth(true)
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

	activeBusyErr := w.checkActiveDeviceChangeBusy(ctx, true)
	if anch == "" && activeBusyErr != nil {
		return wire.DeviceImportResult{}, activeBusyErr
	}

	w.sessionVaultMu.Lock()
	defer w.sessionVaultMu.Unlock()
	sv, _, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		return wire.DeviceImportResult{}, err
	}
	defer sv.Clear()
	endSession := false
	wasEmpty := len(sv.GuestDevices) == 0
	out, err := mergeImportedDevices(&sv.GuestDevices, records, nowText, func(existing vault.DeviceEntry) error {
		if sv.Auth == nil || existing.Id != sv.DeviceId {
			return nil
		}
		if activeBusyErr != nil {
			return activeBusyErr
		}
		endSession = true
		return nil
	})
	if err != nil {
		return wire.DeviceImportResult{}, err
	}
	defer clearDeviceEntries(out)
	if endSession {
		curId := sv.DeviceId
		curAnch := sv.Auth.AccountAnch
		sv.ClearAuth(false)
		if err := w.endSessionVaultLocked(ctx, sessionKey, sv); err != nil {
			return wire.DeviceImportResult{}, err
		}
		return wire.DeviceImportResult{Items: w.summarizeDevices(out, curId, false, curAnch)}, nil
	}
	if sv.Auth == nil && wasEmpty && len(out) > 0 {
		sv.DeviceId = out[0].Id
	}
	if err := w.saveSessionVault(ctx, sessionKey, sv); err != nil {
		return wire.DeviceImportResult{}, err
	}
	curAnch := ""
	if sv.Auth != nil {
		curAnch = sv.Auth.AccountAnch
	}
	return wire.DeviceImportResult{Items: w.summarizeDevices(out, sv.DeviceId, sv.Auth != nil, curAnch)}, nil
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

	if !w.r.cfg.Public || isGuest {
		var summary wire.DeviceSummary
		err := w.editSessionVault(ctx, sessionKey, func(sv *vault.SessionVault) (bool, error) {
			idx := findDeviceIndex(sv.GuestDevices, id)
			if idx < 0 {
				return false, fault.NotFound
			}
			inUse := sv.Auth != nil && id == sv.DeviceId
			if err := applySettings(&sv.GuestDevices[idx], inUse); err != nil {
				rawlog.Log("device change error=%s", rawlog.Error(err))
				return false, err
			}
			summary = account.DeviceSummary(sv.GuestDevices[idx], id == sv.DeviceId, inUse)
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
	if signedInAnch != "" {
		summary, found, err := w.updateAccountDevice(ctx, signedInAnch, signedInKey, id, isActive, applySettings)
		if err != nil || found {
			return summary, err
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

	var target vault.DeviceEntry
	defer func() {
		clear(target.Record.Idms)
		clear(target.Record.Amd)
	}()

	var signedInAnch string
	if w.r.cfg.Public {
		var signedInKey []byte
		signedInAnch, _, signedInKey = w.signedInAccount()
		defer clear(signedInKey)
		peek, _, err := w.openSessionVault(ctx, sessionKey)
		if err != nil {
			return none, err
		}
		found := false
		if idx := findDeviceIndex(peek.GuestDevices, id); idx >= 0 {
			target = peek.GuestDevices[idx].Clone()
			found = true
		}
		peek.Clear()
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
		if !found {
			return none, fault.NotFound
		}
	}

	w.sessionVaultMu.Lock()
	defer w.sessionVaultMu.Unlock()
	sv, _, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		return none, err
	}
	defer sv.Clear()
	if !w.r.cfg.Public {
		idx := findDeviceIndex(sv.GuestDevices, id)
		if idx < 0 {
			return none, fault.NotFound
		}
		target = sv.GuestDevices[idx].Clone()
	}
	if id == sv.DeviceId {
		anch := ""
		if sv.Auth != nil {
			anch = sv.Auth.AccountAnch
		}
		inUse := sv.Auth != nil || w.r.deviceInUse(anch, id, "")
		return account.DeviceSummary(target, true, inUse), nil
	}

	signedIn := sv.Auth != nil
	sv.DeviceId = id
	if signedIn {
		sv.ClearAuth(w.r.cfg.Public)
		if err := w.endSessionVaultLocked(ctx, sessionKey, sv); err != nil {
			return none, err
		}
	} else {
		if err := w.saveSessionVault(ctx, sessionKey, sv); err != nil {
			return none, err
		}
	}
	inUse := w.r.deviceInUse(signedInAnch, id, w.Id)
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
// When signed out (in both local and public modes), even the currently selected device may be deleted.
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
	if idSet[av.LastDeviceId] {
		av.LastDeviceId = ""
	}
	return w.saveAccountVault(ctx, anch, innerKey, av)
}

// deleteLocalDevices removes devices from sessionVault.GuestDevices and clears matching LastDeviceId references
// across all local accounts atomically. Callers must hold w.apple, which serializes all local AccountVault updates.
func (w *Workspace) deleteLocalDevices(ctx context.Context, sessionKey []byte, idSet map[string]bool) error {
	w.sessionVaultMu.Lock()
	defer w.sessionVaultMu.Unlock()
	sv, _, err := w.openSessionVault(ctx, sessionKey)
	if err != nil {
		return err
	}
	defer sv.Clear()
	if sv.Auth != nil && idSet[sv.DeviceId] {
		return fault.DeviceInUse
	}
	kept, deleted := filterDevices(sv.GuestDevices, idSet)
	if deleted != len(idSet) {
		return fault.NotFound
	}
	sv.GuestDevices = kept
	if sv.Auth == nil && idSet[sv.DeviceId] {
		sv.DeviceId = ""
	}
	sealedSv, err := vault.SealSessionVault(sessionKey, w.Id, sv)
	if err != nil {
		return err
	}

	accounts, err := w.r.db.ListAccounts(ctx)
	if err != nil {
		return err
	}
	var dirtyRows []db.AccountRow
	for _, row := range accounts {
		if len(row.Vault) == 0 {
			continue
		}
		av, openErr := vault.OpenAccountVault(w.r.localKey, row.Anch, row.Vault)
		if openErr != nil {
			return openErr
		}
		if !idSet[av.LastDeviceId] {
			av.Clear()
			continue
		}
		av.LastDeviceId = ""
		sealedAv, sealErr := vault.SealAccountVault(w.r.localKey, row.Anch, av)
		av.Clear()
		if sealErr != nil {
			return sealErr
		}
		dirtyRows = append(dirtyRows, db.AccountRow{Anch: row.Anch, Vault: sealedAv})
	}
	return w.r.db.CommitLocalVaults(ctx, dirtyRows, sealedSv)
}
