package integration_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	server "appleseum/backend/internal/app"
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
		case "/index.zip":
			idx := storeindex.Index{
				Version:   1,
				ReleaseId: "2026-12-05-001",
				Store: storeindex.StoreMeta{
					Id:       storeindex.DefStoreId,
					Name:     storeindex.DefStoreName,
					FilesUrl: srv.URL + "/files",
				},
				Apps: []storeindex.App{{
					BundleId:   "com.example.storeapp",
					AppId:      999_001,
					Name:       "Store App",
					ArtistName: "Store Dev",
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
			IndexUrl: upstream.URL + "/index.zip",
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
			IndexUrl: upstream.URL + "/index.zip",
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
