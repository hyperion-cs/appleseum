package grandslam

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hyperion-cs/appleseum/applekit/internal/httpx"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func testUserInfoCpd() map[string]any {
	cpd := testCpd()
	cpd["X-Apple-Locale"] = "en_US"
	cpd["X-Apple-I-TimeZone"] = "UTC"
	return cpd
}

func TestFetchUserInfoParsesHandlesAndExcludesNonLoginContacts(t *testing.T) {
	const body = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
	<key>ec</key><integer>0</integer>
	<key>accountName</key><string>alice@example.test</string>
	<key>primaryEmail</key><string>alice@example.test</string>
	<key>forwardTo</key><string>relay@example.test</string>
	<key>reachableEmails</key><array><string>alias@example.test</string><string> </string></array>
	<key>accountAliases</key><array><string>second@example.test</string></array>
	<key>loginHandles</key><array><string>79017543267</string></array>
	<key>additionalInfo</key><dict>
		<key>phoneNumbers</key><array><dict>
			<key>phoneNumber</key><string>8 (999) 111-22-33</string>
			<key>type</key><string>2fa</string>
		</dict></array>
	</dict>
</dict></plist>`
	var gotReq *http.Request
	svc := Service{
		Http: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				gotReq = req
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/x-xml-plist;charset=UTF-8"}},
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			}),
		},
		Metadata: Metadata{
			ClientInfo: "<MacBookPro18,1> <macOS;26.5;25F71> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
			Language:   "en-US",
		},
	}

	got, err := svc.FetchUserInfo(context.Background(), "001186-10-synth", "hb-secret", testUserInfoCpd())
	if err != nil {
		t.Fatalf("FetchUserInfo failed: %v", err)
	}
	if gotReq == nil || gotReq.Method != http.MethodGet || gotReq.URL.String() != fetchUserInfoEndpoint {
		t.Fatalf("unexpected request: %+v", gotReq)
	}
	wantHb := base64.StdEncoding.EncodeToString([]byte("001186-10-synth:hb-secret"))
	if got := httpx.GetHeader(gotReq.Header, "X-Apple-HB-Token"); got != wantHb {
		t.Fatalf("X-Apple-HB-Token = %q, want %q", got, wantHb)
	}
	wantSwitch := base64.StdEncoding.EncodeToString([]byte("001186-10-synth:fetchUserInfo"))
	if got := httpx.GetHeader(gotReq.Header, "X-Apple-I-UrlSwitch-Info"); got != wantSwitch {
		t.Fatalf("X-Apple-I-UrlSwitch-Info = %q, want %q", got, wantSwitch)
	}
	if got := httpx.GetHeader(gotReq.Header, "X-Apple-Identity-Token"); got != "" {
		t.Fatalf("unexpected X-Apple-Identity-Token header: %q", got)
	}
	if got := httpx.GetHeader(gotReq.Header, "Content-Type"); got != "" {
		t.Fatalf("unexpected Content-Type header on GET: %q", got)
	}

	wantLogins := []string{"alice@example.test", "alias@example.test", "second@example.test", "79017543267"}
	if !slices.Equal(got, wantLogins) {
		t.Fatalf("FetchUserInfo() = %v, want %v", got, wantLogins)
	}
}

func TestFetchUserInfoErrors(t *testing.T) {
	makeSvc := func(status int, body string) Service {
		return Service{
			Http: &http.Client{
				Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: status,
						Header:     http.Header{"Content-Type": {"text/x-xml-plist;charset=UTF-8"}},
						Body:       io.NopCloser(strings.NewReader(body)),
					}, nil
				}),
			},
			Metadata: Metadata{
				ClientInfo: "<MacBookPro18,1> <macOS;26.5;25F71> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
				Language:   "en-US",
			},
		}
	}

	tests := []struct {
		name     string
		status   int
		body     string
		wantCode int64
	}{
		{
			name:     "401 with ec -80016",
			status:   http.StatusUnauthorized,
			body:     `<plist version="1.0"><dict><key>ec</key><integer>-80016</integer><key>em</key><string>ADSID is invalid.</string></dict></plist>`,
			wantCode: -80_016,
		},
		{
			name:     "200 with ec -22406",
			status:   http.StatusOK,
			body:     `<plist version="1.0"><dict><key>ec</key><integer>-22406</integer></dict></plist>`,
			wantCode: -22_406,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := makeSvc(tc.status, tc.body).FetchUserInfo(context.Background(), "001186-10-synth", "hb-secret", testUserInfoCpd())
			var statusErr *StatusError
			if !errors.As(err, &statusErr) || statusErr.Code != tc.wantCode {
				t.Fatalf("err = %v, want StatusError{Code: %d}", err, tc.wantCode)
			}
		})
	}

	svc := makeSvc(http.StatusOK, `<plist version="1.0"><dict><key>ec</key><integer>0</integer></dict></plist>`)
	if _, err := svc.FetchUserInfo(context.Background(), "bad:adsid", "hb", testUserInfoCpd()); err == nil {
		t.Fatal("expected error for adsid containing colon")
	}
	if _, err := svc.FetchUserInfo(context.Background(), "001186-10-synth", "", testUserInfoCpd()); err == nil {
		t.Fatal("expected error for empty heartbeat token")
	}
	if _, err := (Service{}).FetchUserInfo(context.Background(), "001186-10-synth", "hb", testUserInfoCpd()); err == nil {
		t.Fatal("expected error for nil HTTP client")
	}
}
