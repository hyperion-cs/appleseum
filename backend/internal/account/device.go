package account

import (
	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

func AppleSettings(d wire.DeviceSettings) (applekit.DeviceSettings, error) {
	return (applekit.DeviceSettings{Model: d.Model, OsVersion: d.OsVersion, TimeZone: d.TimeZone}).WithLocale(d.Locale)
}

func DeviceSettings(d applekit.DeviceSettings) wire.DeviceSettings {
	return wire.DeviceSettings{Locale: d.LocaleTag(), TimeZone: d.TimeZone, Model: d.Model, OsVersion: d.OsVersion}
}

func DeviceModels() []wire.DeviceModel {
	models := applekit.DeviceModels()
	out := make([]wire.DeviceModel, len(models))
	for i, m := range models {
		out[i] = wire.DeviceModel{Id: m.Id, Name: m.Name, MinOs: m.MinOs, MaxOs: m.MaxOs}
	}
	return out
}

func MacOsVersions() []wire.MacOsVersion {
	versions := applekit.MacOsVersions()
	out := make([]wire.MacOsVersion, len(versions))
	for i, v := range versions {
		out[i] = wire.MacOsVersion{Version: v.Version}
	}
	return out
}

// DeviceModelLocked reports whether a virtual device's hardware model can no longer be changed
// because Apple state has been provisioned on it or an active Apple session is using it.
func DeviceModelLocked(rec applekit.DeviceRecord, inUse bool) bool {
	return inUse || rec.Provisioned()
}

func deviceProvisioning(prof applekit.DeviceProfile) wire.DeviceProvisioning {
	if prof.IdmsProvisioned && prof.AmdProvisioned {
		return wire.DeviceProvisioningFull
	}
	if prof.IdmsProvisioned || prof.AmdProvisioned {
		return wire.DeviceProvisioningIdms
	}
	return wire.DeviceProvisioningNone
}

func DeviceSummary(entry vault.DeviceEntry, current, inUse, canRename bool) wire.DeviceSummary {
	prof := applekit.DeviceProfileOf(entry.Record)
	return wire.DeviceSummary{
		Id:             entry.Id,
		DeviceId:       prof.Id,
		Guid:           prof.Guid,
		SerialNumber:   prof.SerialNumber,
		MachineName:    prof.MachineName,
		DefMachineName: prof.DefMachineName,
		ModelName:      applekit.DeviceModelName(prof.Settings.Model),
		Settings:       DeviceSettings(prof.Settings),
		UpdatedAt:      entry.UpdatedAt,
		Current:        current,
		ModelLocked:    DeviceModelLocked(entry.Record, inUse),
		CanRename:      canRename,
		Provisioning:   deviceProvisioning(prof),
	}
}
