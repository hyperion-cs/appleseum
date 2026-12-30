package grandslam

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"howett.net/plist"
)

type postDataRoundTripFunc func(*http.Request) (*http.Response, error)

func (f postDataRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testPostDataService(fn postDataRoundTripFunc) Service {
	return Service{
		Http:     &http.Client{Transport: fn},
		Metadata: Metadata{ClientInfo: "<Mac14,2> <macOS;26.5;25F71> <com.apple.AuthKit/1 (com.apple.akd/1.0)>", Language: "en-us"},
	}
}

func testPostDataCpd() map[string]any {
	return map[string]any{
		"X-Apple-I-MD":          "md-val",
		"X-Apple-I-MD-M":        "mdm-val",
		"X-Apple-I-MD-LU":       "lu-val",
		"X-Apple-I-MD-RINFO":    "84215040",
		"X-Mme-Device-Id":       "98E963B2-D5AC-4681-B655-AD8998719614",
		"X-Apple-I-Client-Time": "2026-12-28T13:58:10Z",
		"X-Apple-I-TimeZone":    "UTC",
		"svct":                  "itunesstore",
		"capp":                  "Apple Configurator",
		"cbid":                  "com.apple.configurator.ui",
	}
}

func TestPostDataRequestAndSuccess(t *testing.T) {
	const (
		adsid   = "001186-10-test-adsid"
		hbToken = "hb-secret-token"
		ptkn    = "BBABE37F7C14D8057E4FBB5583E7C2B76433364B4274DE5CAB7F82F3D697D261"
	)
	var seenReq *http.Request
	var seenBody []byte
	svc := testPostDataService(func(r *http.Request) (*http.Response, error) {
		seenReq = r
		seenBody, _ = io.ReadAll(r.Body)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/x-xml-plist"}},
			Body:       io.NopCloser(strings.NewReader(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>interval</key><dict><key>liveness</key><integer>86400000</integer></dict></dict></plist>`)),
		}, nil
	})

	interval, err := svc.PostData(context.Background(), adsid, hbToken, testPostDataCpd(), PostDataInput{
		DeviceName: "Casseseum", SerialNumber: "LHEQESRDFJ", Locale: "en_US", TimeZoneOffset: 10_800, PushToken: ptkn,
	})
	if err != nil || interval != 86_400_000 {
		t.Fatalf("PostData = (%d, %v), want (86400000, nil)", interval, err)
	}
	if seenReq == nil || seenReq.Method != http.MethodPost || seenReq.URL.String() != postDataEndpoint {
		t.Fatalf("unexpected request: %v", seenReq)
	}
	wantHeaders := map[string]string{
		"X-Apple-HB-Token":          base64.StdEncoding.EncodeToString([]byte(adsid + ":" + hbToken)),
		"X-Apple-I-UrlSwitch-Info":  base64.StdEncoding.EncodeToString([]byte(adsid + ":postData")),
		"X-Apple-I-SRL-NO":          "LHEQESRDFJ",
		"X-Apple-I-Locale":          "en_US",
		"X-Apple-I-TimeZone-Offset": "10800",
	}
	for k, want := range wantHeaders {
		if vals := seenReq.Header[k]; len(vals) == 0 || vals[0] != want {
			t.Fatalf("%s = %v, want %q", k, vals, want)
		}
	}
	for _, forbidden := range []string{
		"X-Apple-Baa-Cert", "X-Apple-Baa-Sig", "X-Apple-Baa-E",
		"X-Apple-AK-Context-Type", "X-Apple-I-Auth-Type",
		"X-Apple-Client-App-Name", "X-Apple-I-Client-Bundle-Id",
	} {
		if len(seenReq.Header[forbidden]) != 0 {
			t.Fatalf("unexpected header %s", forbidden)
		}
	}

	var doc map[string]any
	if _, err := plist.Unmarshal(seenBody, &doc); err != nil {
		t.Fatalf("unmarshal request plist: %v", err)
	}
	if _, ok := doc["Header"].(map[string]any); !ok {
		t.Fatalf("missing capitalized Header dict: %+v", doc)
	}
	reqMap, ok := doc["Request"].(map[string]any)
	if !ok || reqMap["dn"] != "Casseseum" || reqMap["sn"] != "LHEQESRDFJ" || reqMap["ptkn"] != ptkn || reqMap["event"] != "liveness" {
		t.Fatalf("unexpected Request fields: %+v", doc["Request"])
	}
	if _, hasServices := reqMap["services"]; hasServices {
		t.Fatalf("services should be omitted: %+v", reqMap)
	}
}

func TestPostDataErrors(t *testing.T) {
	cases := []struct {
		name      string
		pushToken string
		status    int
		body      string
		check     func(*testing.T, error)
	}{
		{
			name: "requires push token",
			check: func(t *testing.T, err error) {
				if err == nil {
					t.Fatal("expected error for missing push token")
				}
			},
		},
		{
			name:      "empty 200 rejected",
			pushToken: "AA",
			status:    http.StatusOK,
			check: func(t *testing.T, err error) {
				if err == nil {
					t.Fatal("expected error for empty 200 body")
				}
			},
		},
		{
			name:      "401 invalid push token returns status error",
			pushToken: "AA",
			status:    http.StatusUnauthorized,
			body:      `<plist version="1.0"><dict><key>ec</key><integer>-800012</integer><key>em</key><string>Push token is invalid.</string></dict></plist>`,
			check: func(t *testing.T, err error) {
				var statusErr *StatusError
				if !errors.As(err, &statusErr) || statusErr.Code != -800_012 || statusErr.HttpStatus != http.StatusUnauthorized || errors.Is(err, ErrHeartbeatExpired) {
					t.Fatalf("err = %v, want StatusError 401 ec=-800012 without ErrHeartbeatExpired", err)
				}
			},
		},
		{
			name:      "401 without plist returns http error",
			pushToken: "AA",
			status:    http.StatusUnauthorized,
			body:      "unauthorized",
			check: func(t *testing.T, err error) {
				var httpErr *HttpError
				if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusUnauthorized || !errors.Is(err, ErrHeartbeatExpired) {
					t.Fatalf("err = %v, want HttpError 401 wrapped in ErrHeartbeatExpired", err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := testPostDataService(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			_, err := svc.PostData(context.Background(), "adsid", "tok", testPostDataCpd(), PostDataInput{
				DeviceName: "Test", Locale: "en_US", PushToken: tc.pushToken,
			})
			tc.check(t, err)
		})
	}
}
