package applekit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hyperion-cs/appleseum/applekit/internal/configurator"
	"github.com/hyperion-cs/appleseum/applekit/internal/grandslam"
	"github.com/hyperion-cs/appleseum/applekit/internal/httpx"
)

type grandslamContext struct {
	service      grandslam.Service
	snapshot     configurator.DeviceSnapshot
	platform     httpx.Platform
	machineName  string
	serialNumber string
	pushToken    string
	tzOffset     int
}

func (a *Authenticator) grandslamContext() (grandslamContext, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state == nil {
		if err := a.loadState(); err != nil {
			return grandslamContext{}, err
		}
	}
	if !a.isProvisioned() {
		return grandslamContext{}, errors.New("Apple device is not provisioned")
	}
	snapshot, err := a.state.snapshot(a.options, a.now().UTC().Truncate(time.Second))
	if err != nil {
		return grandslamContext{}, err
	}
	var httpClient *http.Client
	if a.transport != nil {
		httpClient = httpx.NoRedirect(&http.Client{Transport: a.transport, Timeout: httpx.DefRequestTimeout})
	} else {
		httpClient = httpx.NoRedirect(httpx.NewClient(nil))
		a.transport = httpClient.Transport
	}
	return grandslamContext{
		service: grandslam.Service{
			Http:     httpClient,
			Metadata: grandslam.Metadata{ClientInfo: snapshot.ClientInfo, Language: snapshot.Language},
		},
		snapshot:     snapshot,
		platform:     a.options.platform(),
		machineName:  a.state.machineName(),
		serialNumber: a.state.serialNumber(),
		pushToken:    a.state.pushToken(),
		tzOffset:     utcOffset(snapshot.TimeZone, snapshot.ClientTime),
	}, nil
}

// UserInfoFetcher fetches an account's sign-in handles once using short-lived
// post-login heartbeat credentials, wiping them on Fetch or Clear.
type UserInfoFetcher struct {
	mu      sync.Mutex
	adsid   string
	hbToken string
}

func newUserInfoFetcher(adsid, hbToken string) *UserInfoFetcher {
	if strings.TrimSpace(adsid) == "" || strings.TrimSpace(hbToken) == "" {
		return nil
	}
	return &UserInfoFetcher{adsid: adsid, hbToken: hbToken}
}

func (f *UserInfoFetcher) Clear() {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.adsid, f.hbToken = "", ""
	f.mu.Unlock()
}

// TakeUserInfoFetcher transfers ownership of the one-shot post-login fetcher out of Client.
func (c *Client) TakeUserInfoFetcher() *UserInfoFetcher {
	if c == nil {
		return nil
	}
	f := c.hb
	c.hb = nil
	return f
}

// Fetch queries GrandSlam fetchUserInfo once on the authenticator's provisioned device.
func (f *UserInfoFetcher) Fetch(ctx context.Context, a *Authenticator) ([]string, error) {
	if f == nil {
		return nil, errors.New("heartbeat credentials required")
	}
	if a == nil {
		f.Clear()
		return nil, errors.New("nil Apple authenticator")
	}
	f.mu.Lock()
	adsid, hbToken := f.adsid, f.hbToken
	f.adsid, f.hbToken = "", ""
	f.mu.Unlock()
	if strings.TrimSpace(adsid) == "" || strings.TrimSpace(hbToken) == "" {
		return nil, errors.New("heartbeat credentials required")
	}
	gc, err := a.grandslamContext()
	if err != nil {
		return nil, err
	}
	return gc.service.FetchUserInfo(httpx.WithPlatform(ctx, gc.platform), adsid, hbToken, gc.snapshot.Cpd)
}

// HeartbeatCredentials holds the GrandSlam identity and heartbeat token needed
// for postdata calls such as reporting or renaming a virtual device.
type HeartbeatCredentials struct {
	Adsid   string
	HbToken string
}

// HeartbeatCredentials returns the heartbeat credentials captured at sign-in.
func (c *Client) HeartbeatCredentials() HeartbeatCredentials {
	if c == nil {
		return HeartbeatCredentials{}
	}
	return c.hbCreds
}

// ReportDeviceName sends the device's machine name (or the supplied override)
// to GrandSlam postdata on the provisioned device and returns the reported name
// and server liveness interval in milliseconds.
func (a *Authenticator) ReportDeviceName(ctx context.Context, creds HeartbeatCredentials, machineName string) (string, int64, error) {
	if strings.TrimSpace(creds.Adsid) == "" || strings.TrimSpace(creds.HbToken) == "" {
		return "", 0, ErrSessionExpired
	}
	if a == nil {
		return "", 0, errors.New("nil Apple authenticator")
	}
	machineName = strings.TrimSpace(machineName)
	if !ValidDeviceName(machineName) {
		return "", 0, errors.New("invalid Apple device name")
	}
	gc, err := a.grandslamContext()
	if err != nil {
		return "", 0, err
	}
	targetName := cmp.Or(machineName, gc.machineName)
	intervalMs, err := gc.service.PostData(httpx.WithPlatform(ctx, gc.platform), creds.Adsid, creds.HbToken, gc.snapshot.Cpd, grandslam.PostDataInput{
		DeviceName:     targetName,
		SerialNumber:   gc.serialNumber,
		Locale:         gc.snapshot.Locale,
		TimeZoneOffset: gc.tzOffset,
		PushToken:      gc.pushToken,
	})
	if errors.Is(err, grandslam.ErrHeartbeatExpired) {
		return targetName, 0, fmt.Errorf("%w: %w", ErrSessionExpired, err)
	}
	if err != nil {
		return targetName, 0, err
	}
	return targetName, intervalMs, nil
}
