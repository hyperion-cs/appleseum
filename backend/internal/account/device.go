package account

import (
	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/db"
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

var deviceModelNames = func() map[string]string {
	models := applekit.DeviceModels()
	names := make(map[string]string, len(models))
	for _, m := range models {
		names[m.Id] = m.Name
	}
	return names
}()

func deviceModelName(modelId string) string {
	if name, ok := deviceModelNames[modelId]; ok {
		return name
	}
	return modelId
}

func DeviceSummary(row db.DeviceRow, current bool) wire.DeviceSummary {
	prof := applekit.DeviceProfileOf(row.Record)
	return wire.DeviceSummary{
		Id:          row.Id,
		DeviceId:    prof.Id,
		Guid:        prof.Guid,
		MachineName: prof.MachineName,
		ModelName:   deviceModelName(prof.Settings.Model),
		Settings:    DeviceSettings(prof.Settings),
		UpdatedAt:   row.UpdatedAt,
		Current:     current,
	}
}
