package vault

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/wire"
)

func TestDeriveLoginAndDomainSeparation(t *testing.T) {
	salt, err := RandomSalt()
	if err != nil {
		t.Fatal(err)
	}
	params := DefKdfParams(false)
	h1, k1, err := DeriveLogin(context.Background(), DomainLogin, "79991234567", salt, params)
	if err != nil {
		t.Fatal(err)
	}
	if len(h1) != KeySize || len(k1) != KeySize {
		t.Fatalf("unexpected lengths: hash=%d key=%d", len(h1), len(k1))
	}
	if bytes.Equal(h1, k1) {
		t.Fatal("loginHash and avOuterKey must differ")
	}
	h2, k2, err := DeriveLogin(context.Background(), DomainLogin, "79991234567", salt, params)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(h1, h2) || !bytes.Equal(k1, k2) {
		t.Fatal("DeriveLogin must be deterministic")
	}
	hd, kd, err := DeriveLogin(context.Background(), DomainDsid, "79991234567", salt, params)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(h1, hd) || bytes.Equal(k1, kd) {
		t.Fatal("login and dsid domains must produce distinct outputs")
	}
	otherSalt, err := RandomSalt()
	if err != nil {
		t.Fatal(err)
	}
	hs, _, err := DeriveLogin(context.Background(), DomainLogin, "79991234567", otherSalt, params)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(h1, hs) {
		t.Fatal("different salts must produce distinct hashes")
	}
}

func TestNormalizeLogin(t *testing.T) {
	cases := map[string]string{
		"  User@Example.COM ":          "user@example.com",
		"+7 (999) 123-45-67":           "79991234567",
		"8 999 123 45 67":              "79991234567",
		"\u202a+7 (901) 754-32-67\u202c": "79017543267",
		"\u200eUser@Example.com\u200f": "user@example.com",
	}
	for in, want := range cases {
		if got := NormalizeLogin(in); got != want {
			t.Fatalf("NormalizeLogin(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInnerKeyAndVaultRoundtrips(t *testing.T) {
	outerKey, err := RandomKey()
	if err != nil {
		t.Fatal(err)
	}
	innerKey, err := RandomKey()
	if err != nil {
		t.Fatal(err)
	}
	sealedInner, err := SealInnerKey(outerKey, "anch-1", innerKey)
	if err != nil {
		t.Fatal(err)
	}
	openedInner, err := OpenInnerKey(outerKey, "anch-1", sealedInner)
	if err != nil || !bytes.Equal(openedInner, innerKey) {
		t.Fatalf("OpenInnerKey failed: %v", err)
	}
	if _, err := OpenInnerKey(outerKey, "anch-2", sealedInner); !errors.Is(err, ErrKey) {
		t.Fatalf("expected ErrKey for wrong accountAnch, got %v", err)
	}
	wrongKey, _ := RandomKey()
	if _, err := OpenInnerKey(wrongKey, "anch-1", sealedInner); !errors.Is(err, ErrKey) {
		t.Fatalf("expected ErrKey for wrong key, got %v", err)
	}

	dev, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	drmEntry := DrmKeyEntry{
		Dsid:      100,
		UserId:    0x12345678,
		Label:     "user@example.com",
		Source:    wire.DrmSourceAuto,
		Keys:      []DrmKeyModel{{KeyId: 1, ModelKey: [16]byte{1, 2, 3}}},
		UpdatedAt: "2026-12-23T00:00:00Z",
	}
	av := AccountVault{
		Devices: []DeviceEntry{{Id: "d1", Record: dev, UpdatedAt: "2026-12-23T00:00:00Z"}},
		DrmKeys: []DrmKeyEntry{drmEntry.Clone()},
	}
	sealedAv, err := SealAccountVault(innerKey, "anch-1", av)
	if err != nil {
		t.Fatal(err)
	}
	openedAv, err := OpenAccountVault(innerKey, "anch-1", sealedAv)
	if err != nil || len(openedAv.Devices) != 1 || openedAv.Devices[0].Id != "d1" || openedAv.Devices[0].Record.Uuid != dev.Uuid || len(openedAv.DrmKeys) != 1 || openedAv.DrmKeys[0].Dsid != 100 {
		t.Fatalf("OpenAccountVault failed: %+v %v", openedAv, err)
	}
	clonedModel := openedAv.DrmKeys[0].Clone()
	openedAv.Clear()
	if openedAv.DrmKeys != nil || clonedModel.Keys[0].ModelKey != ([16]byte{1, 2, 3}) {
		t.Fatalf("AccountVault.Clear or DrmKeyEntry.Clone behaved unexpectedly: cleared=%+v clone=%+v", openedAv, clonedModel)
	}
	if _, err := OpenAccountVault(innerKey, "anch-2", sealedAv); !errors.Is(err, ErrKey) {
		t.Fatalf("expected ErrKey for wrong accountAnch, got %v", err)
	}

	sessionKey, _ := RandomKey()
	sv := SessionVault{
		DeviceId: "d1",
		Devices:  av.Devices,
		Auth: &AuthState{
			Password:      "secret",
			PasswordToken: "token",
			Login:         "user@example.com",
			Name:          "Test",
			Dsid:          "100",
			AccountAnch:   "anch-1",
			AvInnerKey:    innerKey,
		},
		DrmKeys: []DrmKeyEntry{drmEntry},
	}
	sealedSv, err := SealSessionVault(sessionKey, "sess-1", sv)
	if err != nil {
		t.Fatal(err)
	}
	openedSv, err := OpenSessionVault(sessionKey, "sess-1", sealedSv)
	if err != nil || openedSv.Auth == nil || openedSv.Auth.Login != "user@example.com" || len(openedSv.DrmKeys) != 1 {
		t.Fatalf("OpenSessionVault failed: %+v %v", openedSv, err)
	}
	if _, err := OpenSessionVault(sessionKey, "sess-2", sealedSv); !errors.Is(err, ErrKey) {
		t.Fatalf("expected ErrKey for wrong sessionId, got %v", err)
	}
}

func TestPublicKdfSemaphoreRespectsContext(t *testing.T) {
	salt, _ := RandomSalt()
	params := KdfParams{Mode: PublicKdfMode, Time: 1, Memory: 64, Threads: 1}
	// Occupy all semaphore slots.
	for range PublicKdfMaxConcurrency {
		publicKdfSem <- struct{}{}
	}
	defer func() {
		for range PublicKdfMaxConcurrency {
			<-publicKdfSem
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var ran atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _, err := DeriveLogin(ctx, DomainLogin, "a@b.test", salt, params)
		if !errors.Is(err, context.Canceled) {
			ran.Store(true)
		}
	}()
	wg.Wait()
	if ran.Load() {
		t.Fatal("expected DeriveLogin to fail with context.Canceled when semaphore is full")
	}
}

func TestOpenLegacyAccountVaultWithoutLastDeviceId(t *testing.T) {
	innerKey, err := RandomKey()
	if err != nil {
		t.Fatal(err)
	}
	dev, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a v1.3.1 AccountVault blob encoded before LastDeviceId existed.
	type legacyAccountVault struct {
		Devices []DeviceEntry
	}
	sealedLegacy, err := sealGob(innerKey, accountAadPrefix+"anch-legacy", legacyAccountVault{
		Devices: []DeviceEntry{{Id: "d-legacy", Record: dev, UpdatedAt: "2026-12-23T00:00:00Z"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := OpenAccountVault(innerKey, "anch-legacy", sealedLegacy)
	if err != nil {
		t.Fatalf("OpenAccountVault failed on legacy v1.3.1 blob: %v", err)
	}
	if opened.LastDeviceId != "" || len(opened.Devices) != 1 || opened.Devices[0].Id != "d-legacy" || opened.Devices[0].Record.Uuid != dev.Uuid {
		t.Fatalf("unexpected decoded legacy AccountVault: %+v", opened)
	}
}

func TestOpenLegacyAccountVaultWithoutDrmKeys(t *testing.T) {
	innerKey, err := RandomKey()
	if err != nil {
		t.Fatal(err)
	}
	dev, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	type legacyAccountVault struct {
		Devices      []DeviceEntry
		LastDeviceId string
	}
	sealedLegacy, err := sealGob(innerKey, accountAadPrefix+"anch-v131", legacyAccountVault{
		Devices:      []DeviceEntry{{Id: "d-131", Record: dev, UpdatedAt: "2026-12-23T00:00:00Z"}},
		LastDeviceId: "d-131",
	})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := OpenAccountVault(innerKey, "anch-v131", sealedLegacy)
	if err != nil {
		t.Fatalf("OpenAccountVault failed on legacy blob without DrmKeys: %v", err)
	}
	if len(opened.DrmKeys) != 0 || opened.LastDeviceId != "d-131" || len(opened.Devices) != 1 {
		t.Fatalf("unexpected decoded AccountVault: %+v", opened)
	}
}

func TestOpenLegacySessionVaultWithGuestDevices(t *testing.T) {
	sessionKey, err := RandomKey()
	if err != nil {
		t.Fatal(err)
	}
	dev, err := applekit.NewDeviceRecord()
	if err != nil {
		t.Fatal(err)
	}
	type legacySessionVault struct {
		DeviceId     string
		GuestDevices []DeviceEntry
		Auth         *AuthState
		DrmKeys      []DrmKeyEntry
	}
	sealedLegacy, err := sealGob(sessionKey, sessionAadPrefix+"sess-legacy", legacySessionVault{
		DeviceId:     "d-old",
		GuestDevices: []DeviceEntry{{Id: "d-old", Record: dev, UpdatedAt: "2026-12-23T00:00:00Z"}},
		DrmKeys: []DrmKeyEntry{{
			Dsid:      200,
			UserId:    0x87654321,
			Label:     "legacy@example.test",
			Source:    wire.DrmSourceImported,
			Keys:      []DrmKeyModel{{KeyId: 7, ModelKey: [16]byte{7, 8, 9}}},
			UpdatedAt: "2026-12-23T00:00:00Z",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := OpenSessionVault(sessionKey, "sess-legacy", sealedLegacy)
	if err != nil {
		t.Fatalf("OpenSessionVault failed on legacy GuestDevices blob: %v", err)
	}
	if opened.DeviceId != "d-old" || len(opened.Devices) != 1 || opened.Devices[0].Id != "d-old" || opened.Devices[0].Record.Uuid != dev.Uuid || len(opened.DrmKeys) != 1 || opened.DrmKeys[0].Dsid != 200 {
		t.Fatalf("unexpected decoded legacy SessionVault: %+v", opened)
	}
	resealed, err := SealSessionVault(sessionKey, "sess-legacy", opened)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSessionVault(sessionKey, "sess-legacy", resealed)
	if err != nil {
		t.Fatalf("OpenSessionVault failed after reseal: %v", err)
	}
	if reopened.DeviceId != "d-old" || len(reopened.Devices) != 1 || reopened.Devices[0].Record.Uuid != dev.Uuid || len(reopened.DrmKeys) != 1 {
		t.Fatalf("unexpected reopened SessionVault: %+v", reopened)
	}
}
