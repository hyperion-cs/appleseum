package session

import (
	"context"

	"appleseum/backend/internal/db"
	"appleseum/backend/internal/vault"
)

// migrateLocalDevicePool moves any legacy per-account devices (from v1.3.1 / 9122070)
// into the single local SessionVault.GuestDevices pool and records each account's LastDeviceId.
func (r *Registry) migrateLocalDevicePool(ctx context.Context) error {
	if r.cfg.Public || len(r.localKey) != vault.KeySize {
		return nil
	}
	accounts, err := r.db.ListAccounts(ctx)
	if err != nil {
		return err
	}
	type openedAccount struct {
		anch string
		av   vault.AccountVault
	}
	var opened []openedAccount
	defer func() {
		for i := range opened {
			opened[i].av.Clear()
		}
	}()
	for _, row := range accounts {
		if len(row.Vault) == 0 {
			continue
		}
		av, openErr := vault.OpenAccountVault(r.localKey, row.Anch, row.Vault)
		if openErr != nil {
			return openErr
		}
		if len(av.Devices) == 0 {
			av.Clear()
			continue
		}
		opened = append(opened, openedAccount{anch: row.Anch, av: av})
	}
	if len(opened) == 0 {
		return nil
	}

	rawSv, err := r.db.ReadSessionVault(ctx, db.LocalSessionId)
	if err != nil {
		return err
	}
	var sv vault.SessionVault
	if len(rawSv) > 0 {
		sv, err = vault.OpenSessionVault(r.localKey, db.LocalSessionId, rawSv)
		if err != nil {
			return err
		}
	}
	defer sv.Clear()

	preGuestIds := make(map[string]bool, len(sv.GuestDevices))
	for _, d := range sv.GuestDevices {
		preGuestIds[d.Id] = true
	}

	remap := make(map[string]string)
	resolveRemap := func(id string) string {
		for seen := 0; seen < len(remap)+1; seen++ {
			next, ok := remap[id]
			if !ok || next == id {
				return id
			}
			id = next
		}
		return id
	}
	mergeIntoPool := func(entry vault.DeviceEntry) {
		cloned := entry.Clone()
		dup := findDeviceIndexByUuid(sv.GuestDevices, cloned.Record.Uuid)
		if dup < 0 {
			sv.GuestDevices = append(sv.GuestDevices, cloned)
			return
		}
		cur := sv.GuestDevices[dup]
		entryHasState := len(cloned.Record.Idms) > 0 || len(cloned.Record.Amd) > 0
		curHasState := len(cur.Record.Idms) > 0 || len(cur.Record.Amd) > 0
		if cloned.UpdatedAt > cur.UpdatedAt || (cloned.UpdatedAt == cur.UpdatedAt && entryHasState && !curHasState) {
			clear(cur.Record.Idms)
			clear(cur.Record.Amd)
			sv.GuestDevices[dup] = cloned
			remap[cur.Id] = cloned.Id
		} else {
			clear(cloned.Record.Idms)
			clear(cloned.Record.Amd)
			remap[cloned.Id] = cur.Id
		}
	}

	for i := range opened {
		for _, dev := range opened[i].av.Devices {
			mergeIntoPool(dev)
		}
	}

	dirtyAccounts := make([]db.AccountRow, 0, len(opened))
	for i := range opened {
		latestId := resolveRemap(opened[i].av.Devices[latestDeviceIndex(opened[i].av.Devices)].Id)
		mappedLast := resolveRemap(opened[i].av.LastDeviceId)
		if opened[i].av.LastDeviceId == "" || !hasDevice(sv.GuestDevices, mappedLast) {
			if sv.Auth != nil && sv.Auth.AccountAnch == opened[i].anch && sv.DeviceId != "" {
				if mappedActive := resolveRemap(sv.DeviceId); hasDevice(sv.GuestDevices, mappedActive) {
					opened[i].av.LastDeviceId = mappedActive
				} else {
					opened[i].av.LastDeviceId = latestId
				}
			} else {
				opened[i].av.LastDeviceId = latestId
			}
		} else {
			opened[i].av.LastDeviceId = mappedLast
		}
		clearDeviceEntries(opened[i].av.Devices)
		opened[i].av.Devices = nil
		sealedAv, sealErr := vault.SealAccountVault(r.localKey, opened[i].anch, opened[i].av)
		if sealErr != nil {
			return sealErr
		}
		dirtyAccounts = append(dirtyAccounts, db.AccountRow{Anch: opened[i].anch, Vault: sealedAv})
	}

	wasGuest := preGuestIds[sv.DeviceId]
	if sv.DeviceId != "" {
		sv.DeviceId = resolveRemap(sv.DeviceId)
	}
	if sv.Auth == nil && sv.DeviceId != "" && !wasGuest {
		sv.DeviceId = ""
	}
	sealedSv, err := vault.SealSessionVault(r.localKey, db.LocalSessionId, sv)
	if err != nil {
		return err
	}
	return r.db.CommitLocalVaults(ctx, dirtyAccounts, sealedSv)
}
