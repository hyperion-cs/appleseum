package storekit

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/hyperion-cs/appleseum/applekit/internal/applebackemu"
	"github.com/hyperion-cs/appleseum/applekit/internal/httpx"
)

func TestDownloadKeepsConfiguratorProfileWithAccountsParent(t *testing.T) {
	account := downloadAccount()
	dispatch := dispatchStep(t, account, fixtureDispatchUrl, 1, "synthetic-kbsync", "", downloadReply(t, map[string]any{}))
	asset := applebackemu.DownloadAsset(fixtureAssetUrl, applebackemu.Response{Body: []byte("synthetic archive bytes")})
	s, backend := downloadBackend(t, applebackemu.InMemory, account, fixtureDispatchUrl, dispatch, asset)
	profiles := observeDownloadProfiles(s)
	ctx := httpx.WithProfile(context.Background(), httpx.Accounts)
	if _, _, err := s.volumeStoreDownload(ctx, 1, "synthetic-kbsync", "", false); err != nil {
		t.Fatal(err)
	}
	if err := s.fetchToFile(ctx, fixtureAssetUrl, filepath.Join(t.TempDir(), "archive"), "", nil); err != nil {
		t.Fatal(err)
	}
	if len(backend.Requests()) != 2 {
		t.Fatal("download profile test did not cover both exchanges")
	}
	profiles.check(t, 2)
}

func TestDownloadAssetUsesSessionPlatformUserAgent(t *testing.T) {
	account := downloadAccount()
	platform := httpx.Platform{Model: "Mac16,13", Version: "27.2", Build: "26B123"}
	wantAgent := platform.UserAgent(httpx.Configurator)
	asset := applebackemu.DownloadAsset(fixtureAssetUrl, applebackemu.Response{Body: []byte("synthetic archive bytes")})
	asset.Header.Set("User-Agent", wantAgent)
	s, backend := downloadBackend(t, applebackemu.InMemory, account, fixtureDispatchUrl, asset)
	s.metadata.Platform = platform
	profiles := observeDownloadProfiles(s)
	if err := s.fetchToFile(context.Background(), fixtureAssetUrl, filepath.Join(t.TempDir(), "archive"), "", nil); err != nil {
		t.Fatal(err)
	}
	if len(backend.Requests()) != 1 || len(profiles.agents) != 1 || profiles.agents[0] != wantAgent {
		t.Fatalf("asset download used agents %v, want [%q]", profiles.agents, wantAgent)
	}
}

func TestCatalogLookupUsesSessionPlatformUserAgent(t *testing.T) {
	const history = `{"purchases":[{"orderId":"o1","lineItems":[{"adamId":"100","kind":"iOS App","nameForDisplay":"Demo","purchaseDate":"15 Mar 2026 14:16"}]}]}`
	const lookupJson = `{"results":[{"trackId":100,"kind":"software","fileSizeBytes":"123"}]}`
	platform := httpx.Platform{Model: "Mac15,13", Version: "26.6.2", Build: "25G83", Darwin: "25.6.0", CfNetwork: "3860.700.1", WebKit: "1624.5.1.11.3"}
	wantAgent := platform.UserAgent(httpx.Configurator)
	settings := settingsStep(t, 2_026)
	historyStep := historyStep(t, 2_026, "", history)
	for _, step := range []*applebackemu.Step{&settings, &historyStep} {
		step.Header.Set("User-Agent", platform.UserAgent(httpx.MacAppStore))
		step.Header.Set("X-Mme-Client-Info", platform.ClientInfo("com.apple.AppStore/3.0 (com.apple.AppStore/3.0)"))
	}
	s, _ := catalogBackend(t, applebackemu.InMemory,
		settings,
		historyStep,
		lookupStep(t, "kz", []int64{100}, lookupJson),
	)
	s.metadata.Platform = platform
	base := s.Client.Transport
	var lookupAgent string
	s.Client.Transport = profileRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Hostname() == "itunes.apple.com" {
			lookupAgent = httpx.UserAgentFor(req.Context())
		}
		return base.RoundTrip(req)
	})
	if _, err := s.CatalogWithOptions(context.Background(), CatalogOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if lookupAgent != wantAgent {
		t.Fatalf("lookup User-Agent = %q, want %q", lookupAgent, wantAgent)
	}
}

type profileRoundTripFunc func(*http.Request) (*http.Response, error)

func (f profileRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
