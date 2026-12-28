package applekit

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hyperion-cs/appleseum/applekit/internal/grandslam"
	"github.com/hyperion-cs/appleseum/applekit/internal/httpx"
)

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

	a.mu.Lock()
	if a.state == nil {
		if err := a.loadState(); err != nil {
			a.mu.Unlock()
			return nil, err
		}
	}
	if !a.isProvisioned() {
		a.mu.Unlock()
		return nil, errors.New("Apple device is not provisioned")
	}
	snapshot, err := a.state.snapshot(a.options, a.now().UTC().Truncate(time.Second))
	if err != nil {
		a.mu.Unlock()
		return nil, err
	}
	var httpClient *http.Client
	if a.transport != nil {
		httpClient = httpx.NoRedirect(&http.Client{Transport: a.transport, Timeout: httpx.DefRequestTimeout})
	} else {
		httpClient = httpx.NoRedirect(httpx.NewClient(nil))
		a.transport = httpClient.Transport
	}
	platform := a.options.platform()
	a.mu.Unlock()

	return (grandslam.Service{
		Http:     httpClient,
		Metadata: grandslam.Metadata{ClientInfo: snapshot.ClientInfo, Language: snapshot.Language},
	}).FetchUserInfo(httpx.WithPlatform(ctx, platform), adsid, hbToken, snapshot.Cpd)
}
