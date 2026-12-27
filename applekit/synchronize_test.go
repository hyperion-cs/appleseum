package applekit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"net/http"
	"net/url"
	"testing"
	"time"

	"howett.net/plist"

	"github.com/hyperion-cs/appleseum/applekit/internal/applebackemu"
	"github.com/hyperion-cs/appleseum/applekit/internal/grandslam"
	"github.com/hyperion-cs/appleseum/applekit/internal/storekit"
	"github.com/hyperion-cs/appleseum/applekit/internal/testfixture"
)

func TestMidServiceSyncPreservesIdentityRoutingAndResponseCookies(t *testing.T) {
	for _, accepted := range []bool{true, false} {
		t.Run(map[bool]string{true: "accepted", false: "rejected"}[accepted], func(t *testing.T) {
			d := testfixture.Load(t)
			raw := d.Idms.Record
			state := &installation{Uuid: d.Uuid, LocalUser: d.LocalUser, Idms: append([]byte("IDM1"), raw...), Routing: 7}
			at := time.Unix(1_793_613_402, 0).UTC()
			sim := make([]byte, 32)
			binary.BigEndian.PutUint32(sim, 4)
			binary.BigEndian.PutUint32(sim[8:], 1)
			challenge := &grandslam.StatusError{Status: grandslam.Status{Code: -22_421, ServerStatus: 434, DeviceTarget: "native", DeviceData: base64.StdEncoding.EncodeToString(sim)}}
			code, status := 0, 200
			if !accepted {
				code, status = -1, 403
			}
			syncResponse := sdkReply(t, map[string]any{"Response": map[string]any{"Status": map[string]any{"ec": code}, "X-Apple-I-MD-RINFO": 99}})
			syncResponse.StatusCode = status
			syncResponse.Header.Set("Set-Cookie", "sync-stage=complete; Path=/; Secure")
			syncStep := applebackemu.Step{
				Method:   http.MethodPost,
				Url:      "https://gsa.apple.com/grandslam/MidService/syncMachine",
				Response: syncResponse,
				Header: http.Header{
					"User-Agent":              {"akd/1.0 CFNetwork/3860.600.21 Darwin/25.5.0"},
					"X-Mme-Device-Id":         {state.deviceId()},
					"X-Apple-Client-App-Name": {"Apple Configurator"},
					"Content-Type":            {"application/x-www-form-urlencoded"},
				},
			}
			syncStep.Header.Set("X-Apple-I-SRL-NO", state.serialNumber())
			backend := applebackemu.NewTest(t, applebackemu.InMemory, syncStep)
			observer := &sdkActorObserver{next: backend.Client().Transport}
			client := storekit.NewSessionHttpClientWithTransport(observer)
			err := synchronizeIdms(context.Background(), client, state, AuthenticatorOptions{Language: "en-RU"}, challenge, at)
			if (err == nil) != accepted || len(backend.Requests()) != 1 {
				t.Fatal("incorrect sync result", err)
			}
			rawHeaders := backend.Requests()[0].RawHeader
			for _, name := range []string{"X-Apple-I-SRL-NO", "X-Apple-I-MD-LU", "X-MMe-Client-Info"} {
				if len(rawHeaders[name]) != 1 {
					t.Fatalf("missing raw header %q in %+v", name, rawHeaders)
				}
			}
			if _, canonicalized := rawHeaders["X-Apple-I-Srl-No"]; canonicalized {
				t.Fatalf("unexpected canonicalized header X-Apple-I-Srl-No in %+v", rawHeaders)
			}
			observer.checkAuthKit(t, 1)
			var wire struct {
				Request struct {
					Srm     string `plist:"srm"`
					Mid     string `plist:"X-Apple-I-MD-M"`
					Routing uint64 `plist:"X-Apple-I-MD-RINFO"`
				}
			}
			if _, err := plist.Unmarshal(backend.Requests()[0].Body, &wire); err != nil {
				t.Fatal(err)
			}
			srm, err := base64.StdEncoding.DecodeString(wire.Request.Srm)
			if err != nil || len(srm) != 121 || binary.BigEndian.Uint32(srm[80:]) != uint32(at.Unix()) || wire.Request.Routing != 7 {
				t.Fatal("invalid Go Sync request")
			}
			mid, err := base64.StdEncoding.DecodeString(wire.Request.Mid)
			if err != nil || !bytes.Equal(mid, raw[36:96]) {
				t.Fatal("sync changed MID")
			}

			if (accepted && state.Routing != 99) || (!accepted && state.Routing != 7) {
				t.Fatal("incorrect routing commit")
			}
			u, _ := url.Parse("https://gsa.apple.com/grandslam/GsService2")
			cookies := client.Jar.Cookies(u)
			if len(cookies) != 1 || cookies[0].Value != "complete" {
				t.Fatal("sync response cookie was discarded")
			}
		})
	}
}
