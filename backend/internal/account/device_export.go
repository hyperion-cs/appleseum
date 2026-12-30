package account

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/fault"
)

const (
	portableDeviceVersion = 1
	maxPortableDevices    = 64
)

type portableDeviceFields struct {
	Uuid           string                  `json:"uuid,omitempty"`
	LocalUser      string                  `json:"localUser,omitempty"`
	Settings       applekit.DeviceSettings `json:"settings"`
	IdmsGeneration int                     `json:"idmsGeneration,omitempty"`
	Idms           []byte                  `json:"idms,omitempty"`
	Routing        string                  `json:"routing,omitempty"`
	Amd            []byte                  `json:"amd,omitempty"`
	Storefront     string                  `json:"storefront,omitempty"`
	SyncedName     string                  `json:"syncedName,omitempty"`
}

type portableDeviceItem struct {
	V int `json:"v,omitempty"`
	portableDeviceFields
}

type portableDeviceEnvelope struct {
	V       int                  `json:"v"`
	Devices []portableDeviceItem `json:"devices,omitempty"`
	portableDeviceFields
}

func toPortableDeviceItem(rec applekit.DeviceRecord, includeVersion bool) (portableDeviceItem, error) {
	if err := applekit.ValidateDeviceRecord(rec); err != nil {
		return portableDeviceItem{}, fault.InvalidDeviceData
	}
	routing := ""
	if rec.Routing != 0 {
		routing = strconv.FormatUint(rec.Routing, 10)
	}
	item := portableDeviceItem{
		portableDeviceFields: portableDeviceFields{
			Uuid:           strings.ToUpper(uuid.UUID(rec.Uuid).String()),
			LocalUser:      rec.LocalUser,
			Settings:       rec.Settings,
			IdmsGeneration: rec.IdmsGeneration,
			Idms:           bytes.Clone(rec.Idms),
			Routing:        routing,
			Amd:            bytes.Clone(rec.Amd),
			Storefront:     rec.Storefront,
			SyncedName:     rec.SyncedName,
		},
	}
	if includeVersion {
		item.V = portableDeviceVersion
	}
	return item, nil
}

func fromPortableDeviceItem(item portableDeviceItem) (applekit.DeviceRecord, error) {
	parsed, err := uuid.Parse(strings.TrimSpace(item.Uuid))
	if err != nil {
		return applekit.DeviceRecord{}, fault.InvalidDeviceData
	}
	var routing uint64
	if trimmed := strings.TrimSpace(item.Routing); trimmed != "" {
		routing, err = strconv.ParseUint(trimmed, 10, 64)
		if err != nil {
			return applekit.DeviceRecord{}, fault.InvalidDeviceData
		}
	}
	rec := applekit.DeviceRecord{
		Uuid:           [16]byte(parsed),
		LocalUser:      strings.TrimSpace(item.LocalUser),
		IdmsGeneration: item.IdmsGeneration,
		Idms:           bytes.Clone(item.Idms),
		Routing:        routing,
		Amd:            bytes.Clone(item.Amd),
		Storefront:     strings.TrimSpace(item.Storefront),
		SyncedName:     strings.TrimSpace(item.SyncedName),
		Settings:       item.Settings,
	}
	if !applekit.ValidDeviceSettings(rec.Settings) {
		normalized := rec.Settings
		normalized.OsVersion = applekit.DefDeviceSettings().OsVersion
		if applekit.ValidDeviceSettings(normalized) {
			rec.Settings = normalized
		}
	}
	if err := applekit.ValidateDeviceRecord(rec); err != nil {
		return applekit.DeviceRecord{}, fault.InvalidDeviceData
	}
	return rec, nil
}

// EncodePortableDevices encodes one device as both a base64 token and formatted JSON,
// or multiple devices as a formatted JSON bundle (with empty token).
func EncodePortableDevices(records []applekit.DeviceRecord) (token string, prettyJson string, err error) {
	if len(records) == 0 || len(records) > maxPortableDevices {
		return "", "", fault.InvalidDeviceData
	}
	if len(records) == 1 {
		item, err := toPortableDeviceItem(records[0], true)
		if err != nil {
			return "", "", err
		}
		compact, err := json.Marshal(item)
		if err != nil {
			return "", "", err
		}
		pretty, err := json.MarshalIndent(item, "", "  ")
		if err != nil {
			return "", "", err
		}
		pretty = append(pretty, '\n')
		return base64.StdEncoding.EncodeToString(compact), string(pretty), nil
	}
	items := make([]portableDeviceItem, len(records))
	seen := make(map[[16]byte]bool, len(records))
	for i, rec := range records {
		if seen[rec.Uuid] {
			return "", "", fault.InvalidDeviceData
		}
		seen[rec.Uuid] = true
		item, err := toPortableDeviceItem(rec, false)
		if err != nil {
			return "", "", err
		}
		items[i] = item
	}
	bundle := struct {
		V       int                  `json:"v"`
		Devices []portableDeviceItem `json:"devices"`
	}{
		V:       portableDeviceVersion,
		Devices: items,
	}
	pretty, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return "", "", err
	}
	pretty = append(pretty, '\n')
	return "", string(pretty), nil
}

// DecodePortableDevices accepts a base64 token or raw JSON containing one device or a device list.
func DecodePortableDevices(input string) ([]applekit.DeviceRecord, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return nil, fault.InvalidDeviceData
	}
	var jsonBytes []byte
	if strings.HasPrefix(trimmed, "{") {
		jsonBytes = []byte(trimmed)
	} else {
		compact := strings.Map(func(r rune) rune {
			if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
				return -1
			}
			return r
		}, trimmed)
		decoded, err := decodeBase64Flexible(compact)
		if err != nil {
			return nil, fault.InvalidDeviceData
		}
		jsonBytes = decoded
	}

	var env portableDeviceEnvelope
	if err := json.Unmarshal(jsonBytes, &env); err != nil {
		return nil, fault.InvalidDeviceData
	}
	if env.V != portableDeviceVersion {
		return nil, fault.InvalidDeviceData
	}
	var rawItems []portableDeviceItem
	switch {
	case len(env.Devices) > 0 && env.Uuid == "":
		if len(env.Devices) > maxPortableDevices {
			return nil, fault.InvalidDeviceData
		}
		rawItems = env.Devices
	case env.Uuid != "" && len(env.Devices) == 0:
		rawItems = []portableDeviceItem{{portableDeviceFields: env.portableDeviceFields}}
	default:
		return nil, fault.InvalidDeviceData
	}
	out := make([]applekit.DeviceRecord, 0, len(rawItems))
	seen := make(map[[16]byte]bool, len(rawItems))
	for _, item := range rawItems {
		rec, err := fromPortableDeviceItem(item)
		if err != nil {
			return nil, err
		}
		if seen[rec.Uuid] {
			return nil, fault.InvalidDeviceData
		}
		seen[rec.Uuid] = true
		out = append(out, rec)
	}
	return out, nil
}
