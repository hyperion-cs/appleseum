package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/account"
	server "appleseum/backend/internal/app"
	"appleseum/backend/internal/db"
	"appleseum/backend/internal/wire"
)

type dynamicCatalogApple struct {
	fakeApple
	mu   sync.Mutex
	apps []applekit.CatalogApp
}

func (d *dynamicCatalogApple) setApps(apps []applekit.CatalogApp) {
	d.mu.Lock()
	d.apps = append([]applekit.CatalogApp(nil), apps...)
	d.mu.Unlock()
}

func (d *dynamicCatalogApple) Catalog(_ context.Context, progress func(float64)) ([]applekit.CatalogApp, error) {
	d.mu.Lock()
	out := append([]applekit.CatalogApp(nil), d.apps...)
	d.mu.Unlock()
	progress(100)
	return out, nil
}

func TestCatalogRefreshClearsDelistedFilterWhenNoDelistedApps(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	client := &dynamicCatalogApple{fakeApple: fakeApple{owner: "listed-only"}}
	client.setApps([]applekit.CatalogApp{
		{Id: 101, Name: "Active One", PurchasedAt: "2026-10-01", Delisted: false},
		{Id: 102, Name: "Active Two", PurchasedAt: "2026-10-02", Delisted: false},
	})
	cfg := server.Config{
		DataDir: dir,
		Apple: &testApple{
			signIn: func(context.Context, string, string, string) (account.Session, error) { return client, nil },
			open:   func(db.Identity) (account.Session, error) { return client, nil },
		},
	}
	app, err := newTestServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{app: app, http: httptest.NewServer(app.Handler()), dist: httptest.NewServer(app.Distribution()), client: &http.Client{Timeout: 5 * time.Second}}
	defer h.close()

	var initial wire.State
	h.request(t, "GET", "/api/state", nil, 200, &initial)
	h.csrf = initial.Csrf
	if !initial.Tables.Catalog.Value.Delisted {
		t.Fatalf("expected initial delisted=true, got %+v", initial.Tables.Catalog)
	}

	h.request(t, "POST", "/api/login", wire.LoginRequest{Email: "listed@example.test", Password: "fixture"}, 200, nil)
	h.refresh(t)

	var afterListed wire.State
	h.request(t, "GET", "/api/state", nil, 200, &afterListed)
	if afterListed.Tables.Catalog.Value.Delisted ||
		afterListed.Tables.Catalog.Value.Sort != "purchasedAt" ||
		afterListed.Tables.Catalog.Value.Direction != wire.Descending ||
		afterListed.Tables.Catalog.Revision <= initial.Tables.Catalog.Revision {
		t.Fatalf("expected delisted cleared and revision bumped, got %+v (was %+v)", afterListed.Tables.Catalog, initial.Tables.Catalog)
	}
	var page wire.CatalogPage
	h.request(t, "GET", "/api/catalog", nil, 200, &page)
	if page.Total != 2 {
		t.Fatalf("expected 2 listed apps, got %d", page.Total)
	}

	// User can still turn the filter back on manually.
	h.request(t, "PUT", "/api/table-settings/catalog", wire.CatalogView{Sort: "purchasedAt", Direction: wire.Descending, Delisted: true}, 200, nil)
	h.refresh(t)
	var afterSecondListed wire.State
	h.request(t, "GET", "/api/state", nil, 200, &afterSecondListed)
	if afterSecondListed.Tables.Catalog.Value.Delisted {
		t.Fatalf("expected refresh with 0 delisted apps to clear filter again, got %+v", afterSecondListed.Tables.Catalog)
	}

	// When at least one delisted app exists, refresh preserves both delisted=true and delisted=false.
	h.request(t, "PUT", "/api/table-settings/catalog", wire.CatalogView{Sort: "purchasedAt", Direction: wire.Descending, Delisted: true}, 200, nil)
	client.setApps([]applekit.CatalogApp{
		{Id: 101, Name: "Active One", PurchasedAt: "2026-10-01", Delisted: false},
		{Id: 103, Name: "Hidden App", PurchasedAt: "2026-10-03", Delisted: true},
	})
	h.refresh(t)
	var afterDelisted wire.State
	h.request(t, "GET", "/api/state", nil, 200, &afterDelisted)
	if !afterDelisted.Tables.Catalog.Value.Delisted {
		t.Fatalf("expected refresh with delisted app to preserve filter=true, got %+v", afterDelisted.Tables.Catalog)
	}
	h.request(t, "PUT", "/api/table-settings/catalog", wire.CatalogView{Sort: "purchasedAt", Direction: wire.Descending, Delisted: false}, 200, nil)
	h.refresh(t)
	h.request(t, "GET", "/api/state", nil, 200, &afterDelisted)
	if afterDelisted.Tables.Catalog.Value.Delisted {
		t.Fatalf("expected refresh with delisted app to preserve filter=false, got %+v", afterDelisted.Tables.Catalog)
	}

	// Empty catalog also clears delisted=true.
	h.request(t, "PUT", "/api/table-settings/catalog", wire.CatalogView{Sort: "purchasedAt", Direction: wire.Descending, Delisted: true}, 200, nil)
	client.setApps(nil)
	h.refresh(t)
	var afterEmpty wire.State
	h.request(t, "GET", "/api/state", nil, 200, &afterEmpty)
	if afterEmpty.Tables.Catalog.Value.Delisted {
		t.Fatalf("expected empty catalog refresh to clear filter, got %+v", afterEmpty.Tables.Catalog)
	}
}

func TestLoginClearsDelistedFilterForCachedCatalogWithNoDelistedApps(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	accountA := &dynamicCatalogApple{fakeApple: fakeApple{owner: "acct-a"}}
	accountA.setApps([]applekit.CatalogApp{
		{Id: 201, Name: "Listed App", PurchasedAt: "2026-10-01", Delisted: false},
	})
	accountB := &dynamicCatalogApple{fakeApple: fakeApple{owner: "acct-b"}}
	pick := func(owner string) account.Session {
		if strings.HasPrefix(owner, "acct-a") {
			return accountA
		}
		return accountB
	}
	app, err := newTestServer(server.Config{
		DataDir: dir,
		Public:  true,
		Apple: &testApple{
			signIn: func(_ context.Context, login, _, _ string) (account.Session, error) { return pick(login), nil },
			open:   func(record db.Identity) (account.Session, error) { return pick(record.Owner), nil },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(app.Handler())
	t.Cleanup(func() { ts.Close(); app.Close() })

	b1 := newBrowser(t, ts)
	b1.login("acct-a@example.test", "pw")
	b1.refreshCatalog()
	if b1.state().Tables.Catalog.Value.Delisted {
		t.Fatal("expected session 1 delisted filter cleared after refresh")
	}

	b2 := newBrowser(t, ts)
	if !b2.state().Tables.Catalog.Value.Delisted {
		t.Fatal("expected fresh session 2 to start with delisted=true")
	}
	b2.login("acct-a@example.test", "pw")
	if b2.state().Tables.Catalog.Value.Delisted {
		t.Fatal("expected login into cached listed-only account to clear delisted filter")
	}

	b3 := newBrowser(t, ts)
	if !b3.state().Tables.Catalog.Value.Delisted {
		t.Fatal("expected fresh session 3 to start with delisted=true")
	}
	b3.login("acct-b@example.test", "pw")
	if !b3.state().Tables.Catalog.Value.Delisted {
		t.Fatal("expected login into account without cached catalog to keep delisted=true")
	}
}
