package account

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

func syntheticIdmsRecord() []byte {
	out := make([]byte, 0, 4+560)
	out = append(out, "IDM1"...)
	out = binary.BigEndian.AppendUint32(out, 1)
	out = binary.BigEndian.AppendUint32(out, 0x30392033)
	out = binary.BigEndian.AppendUint32(out, 548)
	appendField := func(tag uint32, body []byte) {
		out = binary.BigEndian.AppendUint32(out, tag)
		out = binary.BigEndian.AppendUint32(out, uint32(len(body)))
		out = append(out, body...)
	}
	var accountId [8]byte
	binary.BigEndian.PutUint64(accountId[:], ^uint64(1)) // -2
	appendField(0x34203837, accountId[:])
	appendField(0x20356520, make([]byte, 60))
	appendField(0x63332035, make([]byte, 400))
	appendField(0x320a3030, make([]byte, 32))
	appendField(0x8f72b01c, make([]byte, 8))
	return out
}

func TestEncodeAndDecodePortableDevices(t *testing.T) {
	one, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	one.Routing = 17_106_176
	one.Storefront = "143469"

	token, prettyJson, err := EncodePortableDevices([]applekit.DeviceRecord{one})
	if err != nil {
		t.Fatal(err)
	}
	if token == "" || prettyJson == "" {
		t.Fatalf("expected both token and json, got token=%q json=%q", token, prettyJson)
	}
	for _, payload := range []string{token, prettyJson} {
		decoded, err := DecodePortableDevices(payload)
		if err != nil || len(decoded) != 1 || !reflect.DeepEqual(decoded[0], one) {
			t.Fatalf("roundtrip failed: decoded=%+v err=%v", decoded, err)
		}
	}

	two, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	batchToken, batchJson, err := EncodePortableDevices([]applekit.DeviceRecord{one, two})
	if err != nil {
		t.Fatal(err)
	}
	if batchToken != "" || batchJson == "" {
		t.Fatalf("batch export should return json without token, got token=%q", batchToken)
	}
	decodedBatch, err := DecodePortableDevices(batchJson)
	if err != nil || len(decodedBatch) != 2 || !reflect.DeepEqual(decodedBatch[0], one) || !reflect.DeepEqual(decodedBatch[1], two) {
		t.Fatalf("batch roundtrip failed: %+v err=%v", decodedBatch, err)
	}

	for _, invalid := range []string{"", "not-base64!!!", `{"v":2,"uuid":"bad"}`, `{"v":1}`} {
		if _, err := DecodePortableDevices(invalid); !errors.Is(err, fault.InvalidDeviceData) {
			t.Fatalf("DecodePortableDevices(%q) = %v, want InvalidDeviceData", invalid, err)
		}
	}
}

func TestDecodePortableDevicesNormalizesOsAndRejectsExcludedModels(t *testing.T) {
	base, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	base.IdmsGeneration = 2
	base.Idms = syntheticIdmsRecord()
	base.Routing = 67_437_824
	base.Storefront = "143469"

	for _, tc := range []struct {
		model, osVersion string
	}{
		{"Mac17,8", "27.2"},
		{"Mac15,13", "15.7"},
		{"Mac15,13", "26.6.2"},
	} {
		settings := base.Settings
		settings.Model, settings.OsVersion = tc.model, tc.osVersion
		raw, _ := json.Marshal(map[string]any{
			"v":              1,
			"uuid":           strings.ToUpper(uuid.UUID(base.Uuid).String()),
			"localUser":      base.LocalUser,
			"settings":       settings,
			"idmsGeneration": base.IdmsGeneration,
			"idms":           base.Idms,
			"routing":        "67437824",
			"storefront":     base.Storefront,
		})
		decoded, err := DecodePortableDevices(string(raw))
		if err != nil || len(decoded) != 1 {
			t.Fatalf("DecodePortableDevices(%+v) failed: decoded=%+v err=%v", tc, decoded, err)
		}
		if decoded[0].Settings.Model != tc.model || decoded[0].Settings.OsVersion != "26.5" {
			t.Fatalf("DecodePortableDevices(%+v) did not normalize OS to 26.5: %+v", tc, decoded[0].Settings)
		}
	}

	for _, tc := range []struct {
		model, osVersion string
	}{
		{"Mac18,1", "27.3.1"},
		{"Mac17,7", "26.5"},
		{"MacBookAir9,1", "15.7"},
	} {
		settings := base.Settings
		settings.Model, settings.OsVersion = tc.model, tc.osVersion
		raw, _ := json.Marshal(map[string]any{
			"v":              1,
			"uuid":           strings.ToUpper(uuid.UUID(base.Uuid).String()),
			"localUser":      base.LocalUser,
			"settings":       settings,
			"idmsGeneration": base.IdmsGeneration,
			"idms":           base.Idms,
			"routing":        "67437824",
			"storefront":     base.Storefront,
		})
		if _, err := DecodePortableDevices(string(raw)); !errors.Is(err, fault.InvalidDeviceData) {
			t.Fatalf("expected InvalidDeviceData for excluded model %+v, got %v", tc, err)
		}
	}
}

func TestDeviceSummaryProvisioning(t *testing.T) {
	base, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	if got := DeviceSummary(vault.DeviceEntry{Id: "d1", Record: base}, false, false, false).Provisioning; got != wire.DeviceProvisioningNone {
		t.Fatalf("unprovisioned = %q, want %q", got, wire.DeviceProvisioningNone)
	}

	idmsOnly := base
	idmsOnly.IdmsGeneration = 2
	idmsOnly.Idms = syntheticIdmsRecord()
	if got := DeviceSummary(vault.DeviceEntry{Id: "d2", Record: idmsOnly}, false, false, false).Provisioning; got != wire.DeviceProvisioningIdms {
		t.Fatalf("idms only = %q, want %q", got, wire.DeviceProvisioningIdms)
	}

	full := idmsOnly
	full.Amd = make([]byte, 64)
	if got := DeviceSummary(vault.DeviceEntry{Id: "d3", Record: full}, false, false, false).Provisioning; got != wire.DeviceProvisioningFull {
		t.Fatalf("idms+amd = %q, want %q", got, wire.DeviceProvisioningFull)
	}
}
