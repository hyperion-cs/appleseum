package session

import (
	"context"
	"fmt"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	"appleseum/backend/internal/db"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/wire"
)

func summarizeDevices(rows []db.DeviceRow, currentId string) []wire.DeviceSummary {
	items := make([]wire.DeviceSummary, len(rows))
	for i, row := range rows {
		items[i] = account.DeviceSummary(row, row.Id == currentId)
	}
	return items
}

func (w *Workspace) setActiveDevice(id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.device = w.r.db.Device(id, w.Id)
	return w.renewAuthenticator()
}

// ListDevices returns all virtual devices of this workspace, creating an initial
// default device when the workspace has none yet.
func (w *Workspace) ListDevices(ctx context.Context) (wire.DeviceList, error) {
	w.mu.Lock()
	service := w.service
	w.mu.Unlock()
	if service {
		return wire.DeviceList{}, fault.ActionUnavailable
	}
	rows, currentId, err := w.r.db.ListDevices(ctx, w.Id)
	if err != nil {
		return wire.DeviceList{}, err
	}
	if len(rows) == 0 || currentId == "" {
		if err := w.apple.Lock(ctx); err != nil {
			return wire.DeviceList{}, err
		}
		defer w.apple.Unlock()
		rows, currentId, err = w.r.db.ListDevices(ctx, w.Id)
		if err != nil {
			return wire.DeviceList{}, err
		}
		if len(rows) == 0 {
			rec, err := applekit.NewDeviceRecord()
			if err != nil {
				return wire.DeviceList{}, err
			}
			created, _, err := w.r.db.CreateDevice(ctx, w.Id, rec, true)
			if err != nil {
				return wire.DeviceList{}, err
			}
			if err := w.setActiveDevice(created.Id); err != nil {
				return wire.DeviceList{}, err
			}
			rows = []db.DeviceRow{created}
			currentId = created.Id
		} else if currentId == "" {
			if _, err := w.r.db.ActivateDevice(ctx, w.Id, rows[0].Id, false); err != nil {
				return wire.DeviceList{}, err
			}
			if err := w.setActiveDevice(rows[0].Id); err != nil {
				return wire.DeviceList{}, err
			}
			currentId = rows[0].Id
		}
	}
	return wire.DeviceList{
		Items:      summarizeDevices(rows, currentId),
		Models:     account.DeviceModels(),
		OsVersions: account.MacOsVersions(),
	}, nil
}

// CreateDevice adds a new virtual device to the workspace, activating it only if none is active.
func (w *Workspace) CreateDevice(ctx context.Context) (wire.DeviceSummary, error) {
	w.mu.Lock()
	service := w.service
	w.mu.Unlock()
	if service {
		return wire.DeviceSummary{}, fault.ActionUnavailable
	}
	if !w.apple.TryLock() {
		return wire.DeviceSummary{}, fault.Busy
	}
	defer w.apple.Unlock()

	rec, err := applekit.NewDeviceRecord()
	if err != nil {
		return wire.DeviceSummary{}, err
	}
	row, activated, err := w.r.db.CreateDevice(ctx, w.Id, rec, false)
	if err != nil {
		return wire.DeviceSummary{}, err
	}
	if activated {
		if err := w.setActiveDevice(row.Id); err != nil {
			return wire.DeviceSummary{}, err
		}
	}
	return account.DeviceSummary(row, activated), nil
}

// ImportDevices decodes and saves one or more portable virtual devices in this workspace.
func (w *Workspace) ImportDevices(ctx context.Context, input wire.DeviceImportRequest) (wire.DeviceImportResult, error) {
	w.mu.Lock()
	service := w.service
	w.mu.Unlock()
	if service {
		return wire.DeviceImportResult{}, fault.ActionUnavailable
	}
	records, err := account.DecodePortableDevices(input.Data)
	if err != nil {
		return wire.DeviceImportResult{}, err
	}
	if !w.apple.TryLock() {
		return wire.DeviceImportResult{}, fault.Busy
	}
	defer w.apple.Unlock()

	existing, currentId, err := w.r.db.ListDevices(ctx, w.Id)
	if err != nil {
		return wire.DeviceImportResult{}, err
	}
	overwritesActive := false
	if currentId != "" {
		var activeUuid [16]byte
		for _, row := range existing {
			if row.Id == currentId {
				activeUuid = row.Record.Uuid
				break
			}
		}
		for _, rec := range records {
			if rec.Uuid == activeUuid {
				overwritesActive = true
				break
			}
		}
	}
	if overwritesActive {
		shared := w.r.deviceLock(currentId)
		if !shared.TryLock() {
			return wire.DeviceImportResult{}, fault.Busy
		}
		defer shared.Unlock()
		w.mu.Lock()
		identity := w.identity
		busy := w.login.busy || w.catalog.status == wire.CatalogLoading || (identity != nil && (w.login.verification || w.auth.VerificationPending()))
		w.mu.Unlock()
		running, runErr := w.r.db.SessionTransfersRunning(ctx, w.Id)
		if runErr != nil {
			return wire.DeviceImportResult{}, runErr
		}
		if busy || running {
			return wire.DeviceImportResult{}, fault.Busy
		}
	}

	rows, err := w.r.db.ImportDevices(ctx, w.Id, records)
	if err != nil {
		return wire.DeviceImportResult{}, err
	}
	if overwritesActive {
		w.r.deviceReplaced(currentId)
	} else if currentId == "" && len(rows) > 0 {
		currentId = rows[0].Id
		w.mu.Lock()
		w.manualDevice = true
		w.device = w.r.db.Device(currentId, w.Id)
		err = w.renewAuthenticator()
		w.mu.Unlock()
		if err != nil {
			return wire.DeviceImportResult{}, err
		}
	}
	return wire.DeviceImportResult{Items: summarizeDevices(rows, currentId)}, nil
}

// UpdateDevice updates the settings of one virtual device in the workspace.
// Changing the model replaces the device identity and signs out sessions using it.
func (w *Workspace) UpdateDevice(ctx context.Context, id string, input wire.DeviceSettings) (wire.DeviceSummary, error) {
	var none wire.DeviceSummary
	requested, err := account.AppleSettings(input)
	if err != nil {
		return none, fault.InvalidDeviceSettings
	}
	if !w.apple.TryLock() {
		return none, fault.Busy
	}
	defer w.apple.Unlock()
	if shared := w.r.deviceLock(id); !shared.TryLock() {
		return none, fault.Busy
	} else {
		defer shared.Unlock()
	}

	w.mu.Lock()
	service, identity, activeId := w.service, w.identity, w.device.Id()
	isActive := id == activeId
	busy := w.login.busy || isActive && (w.catalog.status == wire.CatalogLoading || identity != nil && (w.login.verification || w.auth.VerificationPending()))
	w.mu.Unlock()
	switch {
	case service:
		return none, fault.ActionUnavailable
	case busy:
		return none, fault.Busy
	}

	if _, err := w.r.db.ReadSessionDevice(ctx, w.Id, id); err != nil {
		return none, err
	}
	if isActive {
		running, err := w.r.db.SessionTransfersRunning(ctx, w.Id)
		if err != nil {
			return none, err
		}
		if running {
			return none, fault.Busy
		}
	}

	store := w.r.db.Device(id, w.Id)
	auth, err := applekit.NewAuthenticator(applekit.AuthenticatorOptions{Store: store})
	if err != nil {
		return none, err
	}
	current, err := auth.Device()
	if err != nil {
		return none, err
	}
	settings := requested
	// A change of the OS version alone keeps Apple's stored metadata as it is.
	if unchanged := account.DeviceSettings(current.Settings); unchanged.Model == input.Model && unchanged.Locale == input.Locale && unchanged.TimeZone == input.TimeZone {
		settings = current.Settings
		settings.OsVersion = input.OsVersion
	}
	if !applekit.ValidDeviceSettings(settings) {
		return none, fault.InvalidDeviceSettings
	}
	replaces := settings.Model != current.Settings.Model
	if replaces {
		store.ReplacingIdentity(true)
		defer store.ReplacingIdentity(false)
	}
	if _, err = auth.SetDeviceSettings(settings); err != nil {
		rawlog.Log("device change replaces=%t error=%s", replaces, rawlog.Error(err))
		return none, err
	}
	rawlog.Log("device change replaces=%t error=none", replaces)
	if replaces && isActive {
		w.r.deviceReplaced(id)
	} else if isActive {
		w.mu.Lock()
		err = w.renewAuthenticator()
		w.mu.Unlock()
		if err != nil {
			return none, err
		}
	}

	w.mu.Lock()
	if w.identity == nil {
		w.login.required, w.login.verification, w.login.err = false, false, ""
	}
	w.mu.Unlock()

	updated, err := w.r.db.ReadSessionDevice(ctx, w.Id, id)
	if err != nil {
		return none, err
	}
	return account.DeviceSummary(updated, isActive), nil
}

// ActivateDevice switches the workspace's active virtual device, ending any active Apple session.
func (w *Workspace) ActivateDevice(ctx context.Context, id string) (wire.DeviceSummary, error) {
	var none wire.DeviceSummary
	if !w.apple.TryLock() {
		return none, fault.Busy
	}
	defer w.apple.Unlock()

	w.mu.Lock()
	service, identity, activeId := w.service, w.identity, w.device.Id()
	busy := w.login.busy || w.catalog.status == wire.CatalogLoading || (identity != nil && (w.login.verification || w.auth.VerificationPending()))
	w.mu.Unlock()
	switch {
	case service:
		return none, fault.ActionUnavailable
	case busy:
		return none, fault.Busy
	}
	running, err := w.r.db.SessionTransfersRunning(ctx, w.Id)
	if err != nil {
		return none, err
	}
	if running {
		return none, fault.Busy
	}
	if id == activeId {
		row, err := w.r.db.ReadSessionDevice(ctx, w.Id, id)
		if err != nil {
			return none, err
		}
		w.mu.Lock()
		w.manualDevice = true
		w.mu.Unlock()
		return account.DeviceSummary(row, true), nil
	}

	signedIn := identity != nil
	row, err := w.r.db.ActivateDevice(ctx, w.Id, id, signedIn)
	if err != nil {
		return none, err
	}
	w.mu.Lock()
	if signedIn {
		w.accountCancel()
		w.clearAccountStateLocked()
	}
	w.device = w.r.db.Device(id, w.Id)
	w.manualDevice = true
	err = w.renewAuthenticator()
	w.mu.Unlock()
	if err != nil {
		return none, err
	}
	return account.DeviceSummary(row, true), nil
}

// ExportDevices exports one or more virtual devices of this workspace into portable token/JSON form.
func (w *Workspace) ExportDevices(ctx context.Context, ids []string) (wire.DeviceExport, error) {
	w.mu.Lock()
	service := w.service
	w.mu.Unlock()
	if service {
		return wire.DeviceExport{}, fault.ActionUnavailable
	}
	records := make([]applekit.DeviceRecord, len(ids))
	for i, id := range ids {
		row, err := w.r.db.ReadSessionDevice(ctx, w.Id, id)
		if err != nil {
			return wire.DeviceExport{}, err
		}
		records[i] = row.Record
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

// DeleteDevices removes non-active virtual devices from this workspace.
func (w *Workspace) DeleteDevices(ctx context.Context, ids []string) error {
	w.mu.Lock()
	service := w.service
	w.mu.Unlock()
	if service {
		return fault.ActionUnavailable
	}
	if !w.apple.TryLock() {
		return fault.Busy
	}
	defer w.apple.Unlock()
	return w.r.db.DeleteDevices(ctx, w.Id, ids)
}

// deviceReplaced signs the workspace out if it used the device whose identity changed.
func (w *Workspace) deviceReplaced(deviceId string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.device.Id() != deviceId {
		return
	}
	w.accountCancel()
	w.clearAccountStateLocked()
	w.r.cfg.Report("device_reload", w.renewAuthenticator())
}

// UploadContext bounds an upload by the presence of whoever started it:
// the signed-in account, or the workspace for a guest.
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
