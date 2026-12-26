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
		"  User@Example.COM ": "user@example.com",
		"+7 (999) 123-45-67":  "79991234567",
		"8 999 123 45 67":     "79991234567",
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
	av := AccountVault{Devices: []DeviceEntry{{Id: "d1", Record: dev, UpdatedAt: "2026-12-23T00:00:00Z"}}}
	sealedAv, err := SealAccountVault(innerKey, "anch-1", av)
	if err != nil {
		t.Fatal(err)
	}
	openedAv, err := OpenAccountVault(innerKey, "anch-1", sealedAv)
	if err != nil || len(openedAv.Devices) != 1 || openedAv.Devices[0].Id != "d1" || openedAv.Devices[0].Record.Uuid != dev.Uuid {
		t.Fatalf("OpenAccountVault failed: %+v %v", openedAv, err)
	}
	if _, err := OpenAccountVault(innerKey, "anch-2", sealedAv); !errors.Is(err, ErrKey) {
		t.Fatalf("expected ErrKey for wrong accountAnch, got %v", err)
	}

	sessionKey, _ := RandomKey()
	sv := SessionVault{
		DeviceId:     "d1",
		GuestDevices: av.Devices,
		Auth: &AuthState{
			Password:      "secret",
			PasswordToken: "token",
			Login:         "user@example.com",
			Name:          "Test",
			Dsid:          "100",
			AccountAnch:   "anch-1",
			AvInnerKey:    innerKey,
		},
		DrmKeys: []DrmKeyEntry{{
			Dsid:      100,
			UserId:    0x12345678,
			Label:     "user@example.com",
			Source:    wire.DrmSourceAuto,
			Keys:      []DrmKeyModel{{KeyId: 1, ModelKey: [16]byte{1, 2, 3}}},
			UpdatedAt: "2026-12-23T00:00:00Z",
		}},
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
