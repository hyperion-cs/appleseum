package account

import (
	"errors"
	"reflect"
	"testing"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/fault"
)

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
