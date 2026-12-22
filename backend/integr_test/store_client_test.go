package integration_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit/ipa"
	"howett.net/plist"

	"appleseum/backend/internal/account"
	server "appleseum/backend/internal/app"
	"appleseum/backend/internal/db"
	"appleseum/backend/internal/session"
	"appleseum/backend/internal/storeclient"
	"appleseum/backend/internal/storeindex"
	"appleseum/backend/internal/wire"
)

func buildStoreFixtureIpa(t *testing.T, bundle, name, version, build string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	plist := `<plist><dict><key>CFBundleIdentifier</key><string>` + bundle + `</string><key>CFBundleDisplayName</key><string>` + name + `</string><key>CFBundleVersion</key><string>` + build + `</string><key>CFBundleShortVersionString</key><string>` + version + `</string><key>MinimumOSVersion</key><string>15.0</string><key>CFBundleExecutable</key><string>App</string></dict></plist>`
	w, err := zw.Create("Payload/App.app/Info.plist")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(plist)); err != nil {
		t.Fatal(err)
	}
	macho := make([]byte, 32)
	binary.LittleEndian.PutUint32(macho[0:4], 0xfeedfacf)
	binary.LittleEndian.PutUint32(macho[4:8], 0x0100000c)
	binary.LittleEndian.PutUint32(macho[12:16], 2)
	ew, err := zw.Create("Payload/App.app/App")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ew.Write(macho); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func startStoreUpstream(t *testing.T, ipaBytes []byte, ipaSha string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.v2.zip":
			idx := storeindex.Index{
				Version:   storeindex.FormatVersion,
				ReleaseId: "2026-12-05-001",
				Store: storeindex.StoreMeta{
					Id:       storeindex.DefStoreId,
					Name:     storeindex.DefStoreName,
					FilesUrl: srv.URL + "/files",
				},
				Bundles: []storeindex.Bundle{{
					Id:            "com.example.storeapp",
					AppStoreId:    999_001,
					Name:          "Store App",
					DeveloperName: "Store Dev",
					Versions: []storeindex.Version{{
						Version:    "1.5",
						Build:      "15",
						MinOs:      "15.0",
						ReleasedAt: "2026-12-01T10:00:00Z",
						CdHash:     strings.Repeat("d", 40),
						File:       storeindex.AssetFile{Path: "2026-12-05-001/app.ipa", Size: uint64(len(ipaBytes)), Sha256: ipaSha},
					}},
				}},
			}
			raw, _, err := storeindex.BuildIndexZip(idx)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(raw)
		case "/files/2026-12-05-001/app.ipa":
			_, _ = w.Write(ipaBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func apiJson(t *testing.T, client *http.Client, baseUrl, csrf, method, path string, body any, wantStatus int, out any) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, baseUrl+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" && method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s: status=%d want=%d", method, path, resp.StatusCode, wantStatus)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStoreRoutesLocalUnauthenticatedAndPublicService(t *testing.T) {
	ipaBytes, ipaSha := buildStoreFixtureIpa(t, "com.example.storeapp", "Store App", "1.5", "15")
	upstream := startStoreUpstream(t, ipaBytes, ipaSha)

	// 1. Local mode without Apple sign-in: store catalog, download, and details source work.
	localDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(localDir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	localApp, err := newTestServer(server.Config{
		DataDir: localDir,
		StoreSources: []storeclient.StoreConfig{{
			Id:       storeindex.DefStoreId,
			Name:     storeindex.DefStoreName,
			IndexUrl: upstream.URL + "/index.v2.zip",
		}},
		StoreHttpClient: upstream.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer localApp.Close()

	localSrv := httptest.NewServer(localApp.Handler())
	defer localSrv.Close()
	localClient := localSrv.Client()

	var localState wire.State
	apiJson(t, localClient, localSrv.URL, "", http.MethodGet, "/api/state", nil, http.StatusOK, &localState)

	var stores wire.StoreListResult
	apiJson(t, localClient, localSrv.URL, localState.Csrf, http.MethodGet, "/api/store/stores", nil, http.StatusOK, &stores)
	if stores.DefStore != storeindex.DefStoreId || len(stores.Stores) != 1 {
		t.Fatalf("unexpected stores: %+v", stores)
	}

	var page wire.StoreCatalogPage
	apiJson(t, localClient, localSrv.URL, localState.Csrf, http.MethodGet, "/api/store/catalog?q=st", nil, http.StatusOK, &page)
	if page.Total != 1 || page.Items[0].BundleId != "com.example.storeapp" {
		t.Fatalf("unexpected local store catalog: %+v", page)
	}

	apiJson(t, localClient, localSrv.URL, localState.Csrf, http.MethodPut, "/api/table-settings/store", wire.StoreView{Sort: "releasedAt", Direction: wire.Descending}, http.StatusOK, nil)
	apiJson(t, localClient, localSrv.URL, localState.Csrf, http.MethodPost, "/api/store/downloads", wire.StoreDownloadRequest{
		Selection: wire.Selection{Ids: []string{"com.example.storeapp"}},
	}, http.StatusAccepted, nil)

	var pkgId string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var libPage wire.LibraryPage
		apiJson(t, localClient, localSrv.URL, localState.Csrf, http.MethodGet, "/api/library", nil, http.StatusOK, &libPage)
		if len(libPage.Items) == 1 && libPage.Items[0].Status == wire.Done {
			pkgId = libPage.Items[0].Id
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pkgId == "" {
		t.Fatal("store download did not complete in local mode")
	}
	var details wire.PackageDetails
	apiJson(t, localClient, localSrv.URL, localState.Csrf, http.MethodGet, "/api/library/details/"+pkgId, nil, http.StatusOK, &details)
	if details.Source != wire.PackageSourceStore || details.SourceStore != storeindex.DefStoreId {
		t.Fatalf("expected store source in details, got %+v", details)
	}
	if details.ProductId != "" || !details.CanRename {
		t.Fatalf("expected ProductId='' and CanRename=true for standalone store bundle, got %+v", details)
	}
	apiJson(t, localClient, localSrv.URL, localState.Csrf, http.MethodPut, "/api/library/details/"+pkgId+"/name", wire.RenamePackageRequest{Name: "Renamed Store App"}, http.StatusOK, &details)
	if details.CustomName != "Renamed Store App" {
		t.Fatalf("expected CustomName='Renamed Store App', got %+v", details)
	}
	apiJson(t, localClient, localSrv.URL, localState.Csrf, http.MethodPut, "/api/library/details/"+pkgId+"/name", wire.RenamePackageRequest{Name: ""}, http.StatusOK, &details)
	if details.CustomName != "" {
		t.Fatalf("expected cleared CustomName='', got %+v", details)
	}
	standaloneIpa, _ := buildStoreFixtureIpa(t, "com.example.storeapp", "Store App", "2.0", "20")
	standaloneImpId := doImport(t, localClient, importRequest(t, localSrv.URL, localState.Csrf, "storeapp-2.0.ipa", standaloneIpa), http.StatusCreated)
	var impStandaloneDetails wire.PackageDetails
	apiJson(t, localClient, localSrv.URL, localState.Csrf, http.MethodGet, "/api/library/details/"+standaloneImpId, nil, http.StatusOK, &impStandaloneDetails)
	if impStandaloneDetails.Source != wire.PackageSourceImport || impStandaloneDetails.ProductId != "" || !impStandaloneDetails.CanRename {
		t.Fatalf("expected standalone imported bundle to keep ProductId='' and CanRename=true, got %+v", impStandaloneDetails)
	}

	// 2. Public mode: anonymous request rejected; service account allowed.
	pubDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(pubDir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	pubApp, err := newTestServer(server.Config{
		DataDir: pubDir,
		Public:  true,
		StoreSources: []storeclient.StoreConfig{{
			Id:       storeindex.DefStoreId,
			Name:     storeindex.DefStoreName,
			IndexUrl: upstream.URL + "/index.v2.zip",
		}},
		StoreHttpClient: upstream.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pubApp.Close()

	pubSrv := httptest.NewServer(pubApp.Handler())
	defer pubSrv.Close()
	jar, _ := cookiejar.New(nil)
	pubClient := &http.Client{Jar: jar}

	var pubState wire.State
	apiJson(t, pubClient, pubSrv.URL, "", http.MethodGet, "/api/state", nil, http.StatusOK, &pubState)
	apiJson(t, pubClient, pubSrv.URL, pubState.Csrf, http.MethodGet, "/api/store/catalog", nil, http.StatusUnauthorized, nil)

	// Sign in as service account.
	apiJson(t, pubClient, pubSrv.URL, pubState.Csrf, http.MethodPost, "/api/login", wire.LoginRequest{
		Email:    session.ServiceLogin,
		Password: pubApp.ServicePassword(),
	}, http.StatusOK, nil)
	apiJson(t, pubClient, pubSrv.URL, pubState.Csrf, http.MethodGet, "/api/store/catalog", nil, http.StatusOK, &page)
	if page.Total != 1 {
		t.Fatalf("service account could not read store catalog: %+v", page)
	}
}

func buildLegacyStoreFixtureIpa(t *testing.T, bundle, name, version, build string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	plist := `<plist><dict><key>CFBundleIdentifier</key><string>` + bundle + `</string><key>CFBundleDisplayName</key><string>` + name + `</string><key>CFBundleVersion</key><string>` + build + `</string><key>CFBundleShortVersionString</key><string>` + version + `</string><key>MinimumOSVersion</key><string>15.0</string><key>CFBundleExecutable</key><string>App</string></dict></plist>`
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "Payload/App.app/Info.plist", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(plist)); err != nil {
		t.Fatal(err)
	}
	macho := make([]byte, 32)
	binary.LittleEndian.PutUint32(macho[0:4], 0xfeedfacf)
	binary.LittleEndian.PutUint32(macho[4:8], 0x0100000c)
	binary.LittleEndian.PutUint32(macho[12:16], 2)
	ew, err := zw.CreateHeader(&zip.FileHeader{Name: "Payload/App.app/App", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ew.Write(macho); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	tmp := filepath.Join(t.TempDir(), "legacy-store.ipa")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	needsNorm, err := ipa.NeedsZipNormalization(tmp)
	if err != nil || !needsNorm {
		t.Fatalf("expected legacy store fixture to require normalization, got (%v, %v)", needsNorm, err)
	}
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestStoreDownloadNormalizesLegacyZip(t *testing.T) {
	ipaBytes, ipaSha := buildLegacyStoreFixtureIpa(t, "com.example.storeapp", "Store App", "1.5", "15")
	upstream := startStoreUpstream(t, ipaBytes, ipaSha)

	localDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(localDir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	localApp, err := newTestServer(server.Config{
		DataDir: localDir,
		StoreSources: []storeclient.StoreConfig{{
			Id:       storeindex.DefStoreId,
			Name:     storeindex.DefStoreName,
			IndexUrl: upstream.URL + "/index.v2.zip",
		}},
		StoreHttpClient: upstream.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer localApp.Close()

	localSrv := httptest.NewServer(localApp.Handler())
	defer localSrv.Close()
	localClient := localSrv.Client()

	var localState wire.State
	apiJson(t, localClient, localSrv.URL, "", http.MethodGet, "/api/state", nil, http.StatusOK, &localState)

	apiJson(t, localClient, localSrv.URL, localState.Csrf, http.MethodPost, "/api/store/downloads", wire.StoreDownloadRequest{
		Selection: wire.Selection{Ids: []string{"com.example.storeapp"}},
	}, http.StatusAccepted, nil)

	var doneItem wire.LibraryItem
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var libPage wire.LibraryPage
		apiJson(t, localClient, localSrv.URL, localState.Csrf, http.MethodGet, "/api/library", nil, http.StatusOK, &libPage)
		if len(libPage.Items) == 1 && libPage.Items[0].Status == wire.Done {
			doneItem = libPage.Items[0]
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if doneItem.Id == "" {
		t.Fatal("store download did not complete")
	}

	pkgPath := packageDiskPath(t, localDir, doneItem.Id)
	needsNorm, err := ipa.NeedsZipNormalization(pkgPath)
	if err != nil || needsNorm {
		t.Fatalf("published store package NeedsZipNormalization = (%v, %v), want (false, nil)", needsNorm, err)
	}
	stat, err := os.Stat(pkgPath)
	if err != nil {
		t.Fatal(err)
	}
	if doneItem.Size != stat.Size() {
		t.Fatalf("library entry Size = %d, want normalized file size %d", doneItem.Size, stat.Size())
	}
}

func TestStoreDownloadStripsTvosDeviceIds(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range []struct {
		name string
		body []byte
	}{
		{"Payload/App.app/Info.plist", []byte(`<plist><dict><key>CFBundleIdentifier</key><string>com.example.storeapp</string><key>CFBundleDisplayName</key><string>Store TV</string><key>CFBundleVersion</key><string>15</string><key>CFBundleShortVersionString</key><string>1.5</string><key>MinimumOSVersion</key><string>16.0</string><key>CFBundleExecutable</key><string>App</string><key>CFBundleSupportedPlatforms</key><array><string>AppleTVOS</string></array><key>UIDeviceFamily</key><array><integer>3</integer></array></dict></plist>`)},
		{"Payload/App.app/App", func() []byte {
			macho := make([]byte, 32)
			binary.LittleEndian.PutUint32(macho[0:4], 0xfeedfacf)
			binary.LittleEndian.PutUint32(macho[4:8], 0x0100000c)
			binary.LittleEndian.PutUint32(macho[12:16], 2)
			return macho
		}()},
		{"iTunesMetadata.plist", []byte(`<plist><dict><key>itemId</key><integer>999001</integer><key>softwareSupportedDeviceIds</key><array><integer>9</integer><integer>13</integer></array></dict></plist>`)},
	} {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: e.name, Method: zip.Deflate, CreatorVersion: 20, Flags: 0x8})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	ipaBytes := buf.Bytes()
	sum := sha256.Sum256(ipaBytes)
	upstream := startStoreUpstream(t, ipaBytes, hex.EncodeToString(sum[:]))

	localDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(localDir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	localApp, err := newTestServer(server.Config{
		DataDir: localDir,
		StoreSources: []storeclient.StoreConfig{{
			Id:       storeindex.DefStoreId,
			Name:     storeindex.DefStoreName,
			IndexUrl: upstream.URL + "/index.v2.zip",
		}},
		StoreHttpClient: upstream.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer localApp.Close()

	localSrv := httptest.NewServer(localApp.Handler())
	defer localSrv.Close()
	localClient := localSrv.Client()

	var localState wire.State
	apiJson(t, localClient, localSrv.URL, "", http.MethodGet, "/api/state", nil, http.StatusOK, &localState)
	apiJson(t, localClient, localSrv.URL, localState.Csrf, http.MethodPost, "/api/store/downloads", wire.StoreDownloadRequest{
		Selection: wire.Selection{Ids: []string{"com.example.storeapp"}},
	}, http.StatusAccepted, nil)

	var doneItem wire.LibraryItem
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var libPage wire.LibraryPage
		apiJson(t, localClient, localSrv.URL, localState.Csrf, http.MethodGet, "/api/library", nil, http.StatusOK, &libPage)
		if len(libPage.Items) == 1 && libPage.Items[0].Status == wire.Done {
			doneItem = libPage.Items[0]
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if doneItem.Id == "" {
		t.Fatal("store tvOS download did not complete")
	}

	pkgPath := packageDiskPath(t, localDir, doneItem.Id)
	if needs, err := ipa.NeedsPackageNormalization(pkgPath); err != nil || needs {
		t.Fatalf("published tvOS store package NeedsPackageNormalization = (%v, %v), want (false, nil)", needs, err)
	}
	rawPkg, err := os.ReadFile(pkgPath)
	if err != nil {
		t.Fatal(err)
	}
	meta := readMetaFromIpaBytes(t, rawPkg)
	if _, exists := meta["softwareSupportedDeviceIds"]; exists {
		t.Fatalf("store tvOS download kept softwareSupportedDeviceIds: %#v", meta)
	}
	if meta["itemId"] != uint64(999_001) {
		t.Fatalf("store tvOS download lost itemId: %#v", meta)
	}
}

func TestStoreDownloadPublicIsolatedAccountsAllowSameApp(t *testing.T) {
	ipaBytes, ipaSha := buildStoreFixtureIpa(t, "com.example.storeapp", "Store App", "1.5", "15")
	upstream := startStoreUpstream(t, ipaBytes, ipaSha)

	launchPublicStoreServer := func(t *testing.T, shared bool) (*httptest.Server, string) {
		t.Helper()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
			t.Fatal(err)
		}
		app, err := newTestServer(server.Config{
			DataDir:       dir,
			Public:        true,
			SharedLibrary: shared,
			Apple: &testApple{
				signIn: func(_ context.Context, login, password, code string) (account.Session, error) {
					return &fakeApple{owner: strings.Split(login, "@")[0]}, nil
				},
				open: func(record db.Identity) (account.Session, error) {
					return &fakeApple{owner: record.Owner}, nil
				},
			},
			StoreSources: []storeclient.StoreConfig{{
				Id:       storeindex.DefStoreId,
				Name:     storeindex.DefStoreName,
				IndexUrl: upstream.URL + "/index.v2.zip",
			}},
			StoreHttpClient: upstream.Client(),
		})
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewTLSServer(app.Handler())
		t.Cleanup(func() { ts.Close(); app.Close() })
		return ts, dir
	}

	waitDone := func(t *testing.T, b *browser) wire.LibraryItem {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var libPage wire.LibraryPage
			b.request(http.MethodGet, "/api/library", nil, http.StatusOK, &libPage)
			if len(libPage.Items) == 1 {
				switch libPage.Items[0].Status {
				case wire.Done:
					return libPage.Items[0]
				case wire.Failed, wire.Canceled:
					t.Fatalf("store download ended with status %s (error=%q)", libPage.Items[0].Status, libPage.Items[0].Error)
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("store download did not complete")
		return wire.LibraryItem{}
	}

	t.Run("isolated accounts", func(t *testing.T) {
		ts, dir := launchPublicStoreServer(t, false)
		alice := newBrowser(t, ts)
		alice.login("alice@example.test", "pw")
		bob := newBrowser(t, ts)
		bob.login("bob@example.test", "pw")

		alice.request(http.MethodPost, "/api/store/downloads", wire.StoreDownloadRequest{
			Selection: wire.Selection{Ids: []string{"com.example.storeapp"}},
		}, http.StatusAccepted, nil)
		aliceItem := waitDone(t, alice)

		var bobBefore wire.LibraryPage
		bob.request(http.MethodGet, "/api/library", nil, http.StatusOK, &bobBefore)
		if len(bobBefore.Items) != 0 {
			t.Fatalf("expected isolated library for bob before download, got %+v", bobBefore.Items)
		}

		bob.request(http.MethodPost, "/api/store/downloads", wire.StoreDownloadRequest{
			Selection: wire.Selection{Ids: []string{"com.example.storeapp"}},
		}, http.StatusAccepted, nil)
		bobItem := waitDone(t, bob)

		if aliceItem.Id == bobItem.Id {
			t.Fatalf("expected distinct package IDs for isolated accounts, both %q", aliceItem.Id)
		}
		for _, id := range []string{aliceItem.Id, bobItem.Id} {
			if _, err := os.Stat(packageDiskPath(t, dir, id)); err != nil {
				t.Fatalf("missing published package %s: %v", id, err)
			}
		}
	})

	t.Run("shared library", func(t *testing.T) {
		ts, _ := launchPublicStoreServer(t, true)
		alice := newBrowser(t, ts)
		alice.login("alice@example.test", "pw")
		bob := newBrowser(t, ts)
		bob.login("bob@example.test", "pw")

		alice.request(http.MethodPost, "/api/store/downloads", wire.StoreDownloadRequest{
			Selection: wire.Selection{Ids: []string{"com.example.storeapp"}},
		}, http.StatusAccepted, nil)
		aliceItem := waitDone(t, alice)

		var bobLib wire.LibraryPage
		bob.request(http.MethodGet, "/api/library?mine=false", nil, http.StatusOK, &bobLib)
		if len(bobLib.Items) != 1 || bobLib.Items[0].Id != aliceItem.Id {
			t.Fatalf("expected shared library to expose alice's package %q to bob, got %+v", aliceItem.Id, bobLib.Items)
		}

		var versions wire.StoreVersionsResult
		bob.request(http.MethodPost, "/api/store/versions", wire.StoreVersionsRequest{
			Ids: []string{"com.example.storeapp"},
		}, http.StatusOK, &versions)
		if len(versions.Apps) != 1 || len(versions.Apps[0].Versions) != 1 || !versions.Apps[0].Versions[0].InLibrary {
			t.Fatalf("expected InLibrary=true in shared library mode, got %+v", versions)
		}

		bob.request(http.MethodPost, "/api/store/downloads", wire.StoreDownloadRequest{
			Selection: wire.Selection{Ids: []string{"com.example.storeapp"}},
		}, http.StatusAccepted, nil)
		time.Sleep(100 * time.Millisecond)

		var bobAfter wire.LibraryPage
		bob.request(http.MethodGet, "/api/library?mine=false", nil, http.StatusOK, &bobAfter)
		if len(bobAfter.Items) != 1 || bobAfter.Items[0].Id != aliceItem.Id {
			t.Fatalf("expected no duplicate package in shared library mode, got %+v", bobAfter.Items)
		}
	})
}

func makeStoreTestPng(t *testing.T, c color.NRGBA) (string, []byte) {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	name, normalized, err := storeindex.NormalizeIcon(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return name, normalized
}

func TestManifestMimicTitleAndIcon(t *testing.T) {
	ipaBytes, ipaSha := buildStoreFixtureIpa(t, "com.example.mimic", "Kafario", "1.0", "10")
	prodIconName, prodIconBytes := makeStoreTestPng(t, color.NRGBA{R: 10, G: 90, B: 210, A: 255})
	bundleIconName, bundleIconBytes := makeStoreTestPng(t, color.NRGBA{R: 220, G: 70, B: 40, A: 255})
	iconsZip, iconsAsset, err := storeindex.BuildIconsZip(
		map[string][]byte{
			prodIconName:   prodIconBytes,
			bundleIconName: bundleIconBytes,
		},
		[]string{prodIconName, bundleIconName},
	)
	if err != nil {
		t.Fatal(err)
	}
	prodId := storeindex.NewProductId()

	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.v2.zip":
			idx := storeindex.Index{
				Version:     storeindex.FormatVersion,
				ReleaseId:   "2026-12-10-001",
				IconsSha256: iconsAsset.Sha256,
				Store: storeindex.StoreMeta{
					Id:       storeindex.DefStoreId,
					Name:     storeindex.DefStoreName,
					FilesUrl: upstream.URL + "/files",
				},
				Products: []storeindex.Product{{
					Id:   prodId,
					Name: "ВТБ-Инвестиции",
					Icon: prodIconName,
				}},
				Bundles: []storeindex.Bundle{{
					Id:            "com.example.mimic",
					ProductId:     prodId,
					AppStoreId:    888_001,
					Name:          "Kafario",
					DeveloperName: "Mimic Dev",
					Icon:          bundleIconName,
					Versions: []storeindex.Version{{
						Version:    "1.0",
						Build:      "10",
						MinOs:      "15.0",
						ReleasedAt: "2026-12-01T10:00:00Z",
						CdHash:     strings.Repeat("e", 40),
						File:       storeindex.AssetFile{Path: "2026-12-10-001/mimic.ipa", Size: uint64(len(ipaBytes)), Sha256: ipaSha},
					}},
				}},
			}
			raw, _, buildErr := storeindex.BuildIndexZip(idx)
			if buildErr != nil {
				http.Error(w, buildErr.Error(), http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(raw)
		case "/files/2026-12-10-001/icons.zip":
			_, _ = w.Write(iconsZip)
		case "/files/2026-12-10-001/mimic.ipa":
			_, _ = w.Write(ipaBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	app, err := newTestServer(server.Config{
		DataDir: dir,
		StoreSources: []storeclient.StoreConfig{{
			Id:       storeindex.DefStoreId,
			Name:     storeindex.DefStoreName,
			IndexUrl: upstream.URL + "/index.v2.zip",
		}},
		StoreHttpClient: upstream.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	httpSrv := httptest.NewServer(app.Handler())
	defer httpSrv.Close()
	distSrv := httptest.NewTLSServer(app.Distribution())
	defer distSrv.Close()

	client := httpSrv.Client()
	distClient := distSrv.Client()

	var state wire.State
	apiJson(t, client, httpSrv.URL, "", http.MethodGet, "/api/state", nil, http.StatusOK, &state)

	apiJson(t, client, httpSrv.URL, state.Csrf, http.MethodPost, "/api/store/downloads", wire.StoreDownloadRequest{
		Selection: wire.Selection{Ids: []string{"product:" + prodId}},
	}, http.StatusAccepted, nil)

	var mimicPkgId string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var libPage wire.LibraryPage
		apiJson(t, client, httpSrv.URL, state.Csrf, http.MethodGet, "/api/library", nil, http.StatusOK, &libPage)
		if len(libPage.Items) == 1 && libPage.Items[0].Status == wire.Done {
			mimicPkgId = libPage.Items[0].Id
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if mimicPkgId == "" {
		t.Fatal("mimic store download did not finish")
	}
	var mimicDetails wire.PackageDetails
	apiJson(t, client, httpSrv.URL, state.Csrf, http.MethodGet, "/api/library/details/"+mimicPkgId, nil, http.StatusOK, &mimicDetails)
	if mimicDetails.ProductId != prodId || mimicDetails.CanRename || mimicDetails.CustomName != "" {
		t.Fatalf("expected store product details ProductId=%q CanRename=false CustomName='', got %+v", prodId, mimicDetails)
	}
	apiJson(t, client, httpSrv.URL, state.Csrf, http.MethodPut, "/api/library/details/"+mimicPkgId+"/name", wire.RenamePackageRequest{Name: "Blocked"}, http.StatusConflict, nil)

	var mimicHosting wire.Hosting
	apiJson(t, client, httpSrv.URL, state.Csrf, http.MethodPost, "/api/hostings", wire.Selection{Ids: []string{mimicPkgId}}, http.StatusCreated, &mimicHosting)

	type parsedManifest struct {
		Items []struct {
			Metadata struct {
				Title string `plist:"title"`
			} `plist:"metadata"`
			Assets []struct {
				Kind       string `plist:"kind"`
				NeedsShine *bool  `plist:"needs-shine"`
				Url        string `plist:"url"`
			} `plist:"assets"`
		} `plist:"items"`
	}

	fetchManifest := func(query, acceptLang string) parsedManifest {
		t.Helper()
		req, reqErr := http.NewRequest(http.MethodGet, distSrv.URL+"/manifests/"+mimicHosting.Id+".plist"+query, nil)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		if acceptLang != "" {
			req.Header.Set("Accept-Language", acceptLang)
		}
		resp, respErr := distClient.Do(req)
		if respErr != nil {
			t.Fatal(respErr)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("manifest %s status=%d", query, resp.StatusCode)
		}
		raw, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			t.Fatal(readErr)
		}
		var doc parsedManifest
		if _, parseErr := plist.Unmarshal(raw, &doc); parseErr != nil {
			t.Fatal(parseErr)
		}
		if len(doc.Items) != 1 {
			t.Fatalf("expected 1 item, got %+v", doc.Items)
		}
		return doc
	}

	ruDoc := fetchManifest("?trace_id=abc1234&lang=ru", "")
	if got, want := ruDoc.Items[0].Metadata.Title, "ВТБ-Инвестиции (отображается как: Kafario)"; got != want {
		t.Fatalf("ru title=%q want=%q", got, want)
	}
	if len(ruDoc.Items[0].Assets) != 3 {
		t.Fatalf("expected 3 assets in mimic manifest, got %+v", ruDoc.Items[0].Assets)
	}
	if ruDoc.Items[0].Assets[1].Kind != "display-image" || ruDoc.Items[0].Assets[1].NeedsShine == nil || *ruDoc.Items[0].Assets[1].NeedsShine ||
		ruDoc.Items[0].Assets[2].Kind != "full-size-image" || ruDoc.Items[0].Assets[2].NeedsShine == nil || *ruDoc.Items[0].Assets[2].NeedsShine {
		t.Fatalf("unexpected icon assets: %+v", ruDoc.Items[0].Assets)
	}
	iconParsed, err := url.Parse(ruDoc.Items[0].Assets[1].Url)
	if err != nil {
		t.Fatal(err)
	}
	wantIconPath := "/packages/" + mimicHosting.Id + "/" + mimicPkgId + ".png"
	if iconParsed.Path != wantIconPath || iconParsed.RawQuery != "" {
		t.Fatalf("unexpected icon URL %q (want path %q without query)", ruDoc.Items[0].Assets[1].Url, wantIconPath)
	}

	enDoc := fetchManifest("?lang=en", "ru-RU,ru;q=0.9")
	if got, want := enDoc.Items[0].Metadata.Title, "ВТБ-Инвестиции (displayed as: Kafario)"; got != want {
		t.Fatalf("en title=%q want=%q", got, want)
	}
	acceptRuDoc := fetchManifest("", "ru-RU,ru;q=0.9")
	if got, want := acceptRuDoc.Items[0].Metadata.Title, "ВТБ-Инвестиции (отображается как: Kafario)"; got != want {
		t.Fatalf("accept-lang ru title=%q want=%q", got, want)
	}
	defDoc := fetchManifest("", "")
	if got, want := defDoc.Items[0].Metadata.Title, "ВТБ-Инвестиции (displayed as: Kafario)"; got != want {
		t.Fatalf("default title=%q want=%q", got, want)
	}

	// Delivery serves the manifest icon without auth via the distribution path.
	plainClient := &http.Client{Timeout: 5 * time.Second}
	iconResp, err := plainClient.Get(httpSrv.URL + wantIconPath)
	if err != nil {
		t.Fatal(err)
	}
	iconBody, err := io.ReadAll(iconResp.Body)
	iconResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if iconResp.StatusCode != http.StatusOK || iconResp.Header.Get("Content-Type") != "image/png" || !bytes.Equal(iconBody, prodIconBytes) {
		t.Fatalf("icon response status=%d ct=%q len=%d want len=%d", iconResp.StatusCode, iconResp.Header.Get("Content-Type"), len(iconBody), len(prodIconBytes))
	}

	// Stopping hosting invalidates the hosted icon URL.
	apiJson(t, client, httpSrv.URL, state.Csrf, http.MethodPost, "/api/hostings/stop", wire.Selection{Ids: []string{mimicHosting.Id}}, http.StatusNoContent, nil)
	stoppedResp, err := plainClient.Get(httpSrv.URL + wantIconPath)
	if err != nil {
		t.Fatal(err)
	}
	stoppedResp.Body.Close()
	if stoppedResp.StatusCode != http.StatusNotFound {
		t.Fatalf("stopped icon status=%d want=404", stoppedResp.StatusCode)
	}

	// Imported app without an icon keeps plain title and omits image assets.
	plainIpa, _ := buildStoreFixtureIpa(t, "test.plain.noicon", "No Icon App", "1.0", "10")
	noIconPkgId := doImport(t, client, importRequest(t, httpSrv.URL, state.Csrf, "plain.ipa", plainIpa), http.StatusCreated)
	var plainHosting wire.Hosting
	apiJson(t, client, httpSrv.URL, state.Csrf, http.MethodPost, "/api/hostings", wire.Selection{Ids: []string{noIconPkgId}}, http.StatusCreated, &plainHosting)

	plainResp, err := distClient.Get(distSrv.URL + "/manifests/" + plainHosting.Id + ".plist?lang=ru")
	if err != nil {
		t.Fatal(err)
	}
	plainRaw, err := io.ReadAll(plainResp.Body)
	plainResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if plainResp.StatusCode != http.StatusOK {
		t.Fatalf("plain manifest status=%d", plainResp.StatusCode)
	}
	var plainDoc parsedManifest
	if _, err := plist.Unmarshal(plainRaw, &plainDoc); err != nil {
		t.Fatal(err)
	}
	if len(plainDoc.Items) != 1 || plainDoc.Items[0].Metadata.Title != "No Icon App" || len(plainDoc.Items[0].Assets) != 1 || plainDoc.Items[0].Assets[0].Kind != "software-package" {
		t.Fatalf("unexpected plain manifest: %+v", plainDoc)
	}

	// Multi-app manifest keeps the same display-name order as Hosting.Items even when newer IDs sort later.
	var multiHosting wire.Hosting
	apiJson(t, client, httpSrv.URL, state.Csrf, http.MethodPost, "/api/hostings", wire.Selection{Ids: []string{mimicPkgId, noIconPkgId}}, http.StatusCreated, &multiHosting)
	if len(multiHosting.Items) != 2 || multiHosting.Items[0].Name != "No Icon App" || multiHosting.Items[1].Name != "ВТБ-Инвестиции" {
		t.Fatalf("unexpected hosting item order: %+v", multiHosting.Items)
	}
	multiResp, err := distClient.Get(distSrv.URL + "/manifests/" + multiHosting.Id + ".plist?lang=ru")
	if err != nil {
		t.Fatal(err)
	}
	multiRaw, err := io.ReadAll(multiResp.Body)
	multiResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if multiResp.StatusCode != http.StatusOK {
		t.Fatalf("multi manifest status=%d", multiResp.StatusCode)
	}
	var multiDoc parsedManifest
	if _, err := plist.Unmarshal(multiRaw, &multiDoc); err != nil {
		t.Fatal(err)
	}
	if len(multiDoc.Items) != 2 ||
		multiDoc.Items[0].Metadata.Title != "No Icon App" ||
		multiDoc.Items[1].Metadata.Title != "ВТБ-Инвестиции (отображается как: Kafario)" {
		t.Fatalf("unexpected multi manifest order/titles: %+v", multiDoc.Items)
	}

	// Manually imported mimicry IPA (source=import) is recognized as the store product,
	// blocked from renaming, and hosted with product title + product icon.
	importedMimicIpa, _ := buildStoreFixtureIpa(t, "com.example.mimic", "Kafario", "2.0", "20")
	importedMimicId := doImport(t, client, importRequest(t, httpSrv.URL, state.Csrf, "kafario-2.0.ipa", importedMimicIpa), http.StatusCreated)
	var impDetails wire.PackageDetails
	apiJson(t, client, httpSrv.URL, state.Csrf, http.MethodGet, "/api/library/details/"+importedMimicId, nil, http.StatusOK, &impDetails)
	if impDetails.Source != wire.PackageSourceImport || impDetails.ProductId != prodId || impDetails.ProductName != "ВТБ-Инвестиции" || impDetails.CanRename {
		t.Fatalf("expected imported mimic recognized as store product %q, got %+v", prodId, impDetails)
	}
	apiJson(t, client, httpSrv.URL, state.Csrf, http.MethodPut, "/api/library/details/"+importedMimicId+"/name", wire.RenamePackageRequest{Name: "Blocked"}, http.StatusConflict, nil)

	var impLibPage wire.LibraryPage
	apiJson(t, client, httpSrv.URL, state.Csrf, http.MethodGet, "/api/library?q=ВТБ", nil, http.StatusOK, &impLibPage)
	if len(impLibPage.Items) != 1 || impLibPage.Items[0].ProductId != prodId || impLibPage.Items[0].VersionCount != 2 {
		t.Fatalf("expected imported mimic grouped with store product (2 versions), got %+v", impLibPage.Items)
	}

	var impHosting wire.Hosting
	apiJson(t, client, httpSrv.URL, state.Csrf, http.MethodPost, "/api/hostings", wire.Selection{Ids: []string{importedMimicId}}, http.StatusCreated, &impHosting)
	impManifestResp, err := distClient.Get(distSrv.URL + "/manifests/" + impHosting.Id + ".plist?lang=ru")
	if err != nil {
		t.Fatal(err)
	}
	impManifestRaw, err := io.ReadAll(impManifestResp.Body)
	impManifestResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if impManifestResp.StatusCode != http.StatusOK {
		t.Fatalf("imported mimic manifest status=%d", impManifestResp.StatusCode)
	}
	var impManifestDoc parsedManifest
	if _, err := plist.Unmarshal(impManifestRaw, &impManifestDoc); err != nil {
		t.Fatal(err)
	}
	if len(impManifestDoc.Items) != 1 || impManifestDoc.Items[0].Metadata.Title != "ВТБ-Инвестиции (отображается как: Kafario)" {
		t.Fatalf("unexpected imported mimic manifest: %+v", impManifestDoc)
	}
	impIconResp, err := plainClient.Get(httpSrv.URL + "/packages/" + impHosting.Id + "/" + importedMimicId + ".png")
	if err != nil {
		t.Fatal(err)
	}
	impIconBody, err := io.ReadAll(impIconResp.Body)
	impIconResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if impIconResp.StatusCode != http.StatusOK || !bytes.Equal(impIconBody, prodIconBytes) {
		t.Fatalf("imported mimic icon status=%d len=%d want len=%d", impIconResp.StatusCode, len(impIconBody), len(prodIconBytes))
	}
}
