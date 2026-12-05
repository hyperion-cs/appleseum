package storeclient

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"appleseum/backend/internal/db"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/library"
	"appleseum/backend/internal/paging"
	"appleseum/backend/internal/storeindex"
	"appleseum/backend/internal/wire"
)

func makeStorePng(t *testing.T, c color.NRGBA) (string, []byte) {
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

func makeStoreIpa(t *testing.T, bundleId, name, version, build, minOs string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
	<key>CFBundleIdentifier</key><string>` + bundleId + `</string>
	<key>CFBundleDisplayName</key><string>` + name + `</string>
	<key>CFBundleVersion</key><string>` + build + `</string>
	<key>CFBundleShortVersionString</key><string>` + version + `</string>
	<key>MinimumOSVersion</key><string>` + minOs + `</string>
	<key>CFBundleExecutable</key><string>App</string>
</dict></plist>`
	w, err := zw.Create("Payload/Test.app/Info.plist")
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
	execW, err := zw.Create("Payload/Test.app/App")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execW.Write(macho); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestStoreClientSyncSearchPagingAndDownload(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ctx := context.Background()
	if err := s.EnsureLocalSession(ctx, "csrf"); err != nil {
		t.Fatal(err)
	}
	lib := library.New(s, nil, func(string, error) {}, false)

	iconName, iconBytes := makeStorePng(t, color.NRGBA{R: 20, G: 120, B: 220, A: 255})
	ipaNew, shaNew := makeStoreIpa(t, "ru.rshb.dbo", "РСХБ", "22.10.2", "22102", "12.0")
	ipaOld, shaOld := makeStoreIpa(t, "ru.rshb.dbo", "РСХБ", "21.0.0", "21000", "12.0")
	ipaVk, shaVk := makeStoreIpa(t, "com.vk.client", "VK Клиент", "8.0", "800", "14.0")

	iconsZip, iconsAsset, err := storeindex.BuildIconsZip(map[string][]byte{iconName: iconBytes}, []string{iconName})
	if err != nil {
		t.Fatal(err)
	}
	iconsAsset.Path = "2026-12-05-002/icons.zip"

	rshbTagId := storeindex.NewTagId()
	bankTagId := storeindex.NewTagId()

	var srv *httptest.Server
	var corruptNextIpa bool
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest/download/index.zip":
			idx := storeindex.Index{
				Version:   1,
				ReleaseId: "2026-12-05-002",
				Store: storeindex.StoreMeta{
					Id:       storeindex.DefStoreId,
					Name:     "Appleseum Store",
					Homepage: "https://example.com",
					FilesUrl: srv.URL + "/releases/download",
				},
				Icons: &iconsAsset,
				Tags: []storeindex.Tag{
					{
						Id:      rshbTagId,
						Name:    "Россельхозбанк",
						Color:   storeindex.TagColorGreen,
						Weight:  100,
						Aliases: []string{"РСХБ", "RSHB"},
					},
					{
						Id:     bankTagId,
						Name:   "Банки",
						Color:  storeindex.TagColorAmber,
						Weight: 10,
					},
				},
				Apps: []storeindex.App{
					{
						BundleId:   "com.vk.client",
						AppId:      564_000_001,
						Name:       "VK Клиент",
						ArtistName: "VK LLC",
						Icon:       iconName,
						Aliases:    []string{"ВКонтакте", "VKontakte"},
						Versions: []storeindex.Version{{
							Version:    "8.0",
							Build:      "800",
							MinOs:      "14.0",
							ReleasedAt: "2026-06-01T10:00:00Z",
							CdHash:     strings.Repeat("b", 40),
							File:       storeindex.AssetFile{Path: "2026-12-05-002/vk.ipa", Size: uint64(len(ipaVk)), Sha256: shaVk},
						}},
					},
					{
						BundleId:   "ru.rshb.dbo",
						AppId:      1_117_817_509,
						Name:       "РСХБ",
						ArtistName: "Russian Agricultural Bank",
						Icon:       iconName,
						Tags:       []string{rshbTagId, bankTagId},
						Aliases:    []string{"Урожай", "RSHB"},
						Versions: []storeindex.Version{
							{
								Version:    "22.10.2",
								Build:      "22102",
								MinOs:      "12.0",
								ReleasedAt: "2022-11-08T08:03:06Z",
								CdHash:     strings.Repeat("a", 40),
								File:       storeindex.AssetFile{Path: "2026-12-05-001/rshb-new.ipa", Size: uint64(len(ipaNew)), Sha256: shaNew},
							},
							{
								Version:    "21.0.0",
								Build:      "21000",
								MinOs:      "12.0",
								ReleasedAt: "2021-05-01T08:00:00Z",
								CdHash:     strings.Repeat("c", 40),
								File:       storeindex.AssetFile{Path: "2026-12-05-001/rshb-old.ipa", Size: uint64(len(ipaOld)), Sha256: shaOld},
							},
						},
					},
				},
			}
			indexZip, _, err := storeindex.BuildIndexZip(idx)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(indexZip)
		case "/releases/download/2026-12-05-002/icons.zip":
			_, _ = w.Write(iconsZip)
		case "/releases/download/2026-12-05-001/rshb-new.ipa":
			if corruptNextIpa {
				_, _ = w.Write([]byte("corrupted"))
				return
			}
			_, _ = w.Write(ipaNew)
		case "/releases/download/2026-12-05-001/rshb-old.ipa":
			_, _ = w.Write(ipaOld)
		case "/releases/download/2026-12-05-002/vk.ipa":
			_, _ = w.Write(ipaVk)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	now := time.Date(2_026, 12, 5, 17, 0, 0, 0, time.UTC)
	svc, err := New(ctx, Config{
		DataDir: dir,
		Stores: []StoreConfig{{
			Id:       storeindex.DefStoreId,
			Name:     storeindex.DefStoreName,
			Homepage: storeindex.DefStoreHomepage,
			IndexUrl: srv.URL + "/releases/latest/download/index.zip",
		}},
		HttpClient: srv.Client(),
		Now:        func() time.Time { return now },
	}, s, lib)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	scope := db.Scope{}
	// 2-char search by alias/name works after initial sync.
	page, err := svc.Catalog(ctx, scope, "", db.Query{Sort: "name", Search: "vk", Page: paging.Page{Limit: 10}})
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].BundleId != "com.vk.client" {
		t.Fatalf("2-char vk search failed: %+v err=%v", page, err)
	}
	// Private app alias search finds standalone app without any public tags.
	page, err = svc.Catalog(ctx, scope, "", db.Query{Sort: "name", Search: "ВКонтакте", Page: paging.Page{Limit: 10}})
	if err != nil || page.Total != 1 || page.Items[0].BundleId != "com.vk.client" || len(page.Items[0].Tags) != 0 {
		t.Fatalf("app private alias search failed: %+v err=%v", page, err)
	}
	// Search by public tag name finds masked clone and returns all colored public tags.
	page, err = svc.Catalog(ctx, scope, "", db.Query{Sort: "name", Search: "Россельхоз", Page: paging.Page{Limit: 10}})
	if err != nil || page.Total != 1 || len(page.Items[0].Tags) != 2 || page.Items[0].VersionCount != 2 {
		t.Fatalf("tag search failed: %+v err=%v", page, err)
	}
	if page.Items[0].Tags[0].Name != "Россельхозбанк" || page.Items[0].Tags[0].Color != storeindex.TagColorGreen || page.Items[0].Tags[0].Weight != 100 ||
		page.Items[0].Tags[1].Name != "Банки" || page.Items[0].Tags[1].Color != storeindex.TagColorAmber || page.Items[0].Tags[1].Weight != 10 {
		t.Fatalf("unexpected resolved tags order on catalog row: %+v", page.Items[0].Tags)
	}
	// App-specific private alias also finds ru.rshb.dbo.
	page, err = svc.Catalog(ctx, scope, "", db.Query{Sort: "name", Search: "Урожай", Page: paging.Page{Limit: 10}})
	if err != nil || page.Total != 1 || page.Items[0].BundleId != "ru.rshb.dbo" {
		t.Fatalf("rshb private alias search failed: %+v err=%v", page, err)
	}
	// Cursor paging across 2 items with limit 1.
	p1, err := svc.Catalog(ctx, scope, "", db.Query{Sort: "name", Page: paging.Page{Limit: 1}})
	if err != nil || len(p1.Items) != 1 || !p1.Next || p1.Previous {
		t.Fatalf("page 1: %+v err=%v", p1, err)
	}
	cursor, err := paging.ParseCursor(p1.Items[0].Cursor)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := svc.Catalog(ctx, scope, "", db.Query{Sort: "name", Page: paging.Page{Limit: 1, After: &cursor}})
	if err != nil || len(p2.Items) != 1 || p2.Next || !p2.Previous || p2.Items[0].BundleId == p1.Items[0].BundleId {
		t.Fatalf("page 2: %+v err=%v", p2, err)
	}
	// Cached icon file exists.
	if _, err := svc.IconFile("", iconName); err != nil {
		t.Fatalf("IconFile: %v", err)
	}

	// SHA-256 mismatch on IPA results in failed download; Retry recovers it.
	corruptNextIpa = true
	if err := svc.QueueDownloads(ctx, scope, "local", wire.StoreDownloadRequest{
		Selection: wire.Selection{Ids: []string{"ru.rshb.dbo"}},
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var failedId string
	for time.Now().Before(deadline) {
		libPage, err := s.Library(ctx, scope, db.Query{Sort: "createdAt", Desc: true, Page: paging.Page{Limit: 10}})
		if err == nil && len(libPage.Items) == 1 && libPage.Items[0].Status == wire.Failed {
			failedId = libPage.Items[0].Id
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if failedId == "" {
		t.Fatal("corrupted IPA download did not fail")
	}

	corruptNextIpa = false
	appCnt, storeCnt, err := lib.Retry(ctx, scope, "local", false, true, wire.Selection{Ids: []string{failedId}})
	if err != nil || appCnt != 0 || storeCnt != 1 {
		t.Fatalf("Retry failed: app=%d store=%d err=%v", appCnt, storeCnt, err)
	}
	svc.Wake()

	var doneItem wire.LibraryItem
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		libPage, err := s.Library(ctx, scope, db.Query{Sort: "createdAt", Desc: true, Page: paging.Page{Limit: 10}})
		if err == nil && len(libPage.Items) == 1 && libPage.Items[0].Status == wire.Done {
			doneItem = libPage.Items[0]
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if doneItem.Status != wire.Done {
		t.Fatal("retried store download did not finish")
	}
	details, err := lib.Details(ctx, scope, false, doneItem.Id, library.DetailsAuth{})
	if err != nil {
		t.Fatal(err)
	}
	if details.Source != wire.PackageSourceStore || details.SourceStore != storeindex.DefStoreId || details.ReleasedAt != "2022-11-08T08:03:06Z" {
		t.Fatalf("unexpected details: %+v", details)
	}
	if doneItem.Icon == "" {
		t.Fatal("expected icon saved for downloaded store package")
	}

	// Versions marks latest as InLibrary=true, older as InLibrary=false, and merges/deduplicates aliases.
	vers, err := svc.Versions(ctx, scope, wire.StoreVersionsRequest{Ids: []string{"ru.rshb.dbo"}})
	if err != nil || len(vers.Apps) != 1 || len(vers.Apps[0].Versions) != 2 {
		t.Fatalf("Versions: %+v err=%v", vers, err)
	}
	if !vers.Apps[0].Versions[0].InLibrary || vers.Apps[0].Versions[1].InLibrary {
		t.Fatalf("unexpected InLibrary flags: %+v", vers.Apps[0].Versions)
	}
	if len(vers.Apps[0].Tags) != 2 || len(vers.Apps[0].Aliases) != 3 {
		t.Fatalf("expected 2 tags and 3 deduplicated aliases in Versions, got tags=%+v aliases=%+v", vers.Apps[0].Tags, vers.Apps[0].Aliases)
	}

	// Reload from disk with broken upstream URL works from disk cache.
	svc2, err := New(ctx, Config{
		DataDir: dir,
		Stores: []StoreConfig{{
			Id:       storeindex.DefStoreId,
			Name:     storeindex.DefStoreName,
			Homepage: storeindex.DefStoreHomepage,
			IndexUrl: "http://127.0.0.1:1/unreachable.zip",
		}},
		Now: func() time.Time { return now.Add(time.Minute) },
	}, s, lib)
	if err != nil {
		t.Fatal(err)
	}
	defer svc2.Close()
	cachedPage, err := svc2.Catalog(ctx, scope, "", db.Query{Sort: "name", Page: paging.Page{Limit: 10}})
	if err != nil || cachedPage.Total != 2 {
		t.Fatalf("disk cache reload failed: %+v err=%v", cachedPage, err)
	}
	if _, err := svc2.Refresh(ctx, ""); !fault.Is(err, fault.StoreUnavailable) {
		t.Fatalf("expected StoreUnavailable on unreachable refresh, got %v", err)
	}
}

func TestStoreClientNoPublishedReleasesReturnsEmptyCatalog(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ctx := context.Background()
	lib := library.New(s, nil, func(string, error) {}, false)
	ipaBytes, ipaSha := makeStoreIpa(t, "com.example.first", "First App", "1.0", "10", "15.0")

	var hasRelease bool
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/releases/latest/download/index.zip" || !hasRelease {
			http.NotFound(w, r)
			return
		}
		idx := storeindex.Index{
			Version:   storeindex.FormatVersion,
			ReleaseId: "2026-12-05-001",
			Store: storeindex.StoreMeta{
				Id:       storeindex.DefStoreId,
				Name:     storeindex.DefStoreName,
				FilesUrl: srv.URL + "/releases/download",
			},
			Apps: []storeindex.App{{
				BundleId: "com.example.first",
				Name:     "First App",
				Versions: []storeindex.Version{{
					Version: "1.0",
					Build:   "10",
					MinOs:   "15.0",
					CdHash:  strings.Repeat("d", 40),
					File: storeindex.AssetFile{
						Path:   "2026-12-05-001/first.ipa",
						Size:   uint64(len(ipaBytes)),
						Sha256: ipaSha,
					},
				}},
			}},
		}
		indexZip, _, err := storeindex.BuildIndexZip(idx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(indexZip)
	}))
	defer srv.Close()

	now := time.Date(2_026, 12, 5, 19, 0, 0, 0, time.UTC)
	svc, err := New(ctx, Config{
		DataDir: dir,
		Stores: []StoreConfig{{
			Id:       storeindex.DefStoreId,
			Name:     storeindex.DefStoreName,
			Homepage: storeindex.DefStoreHomepage,
			IndexUrl: srv.URL + "/releases/latest/download/index.zip",
		}},
		HttpClient: srv.Client(),
		Now:        func() time.Time { return now },
	}, s, lib)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	scope := db.Scope{}
	page, err := svc.Catalog(ctx, scope, "", db.Query{Sort: "name", Page: paging.Page{Limit: 10}})
	if err != nil || page.Total != 0 || len(page.Items) != 0 {
		t.Fatalf("expected empty catalog without error on 404, got page=%+v err=%v", page, err)
	}
	stores := svc.Stores()
	if len(stores.Stores) != 1 || stores.Stores[0].Error != "" || stores.Stores[0].AppCount != 0 || stores.Stores[0].SyncedAt == "" {
		t.Fatalf("unexpected store status on 404: %+v", stores)
	}
	info, err := svc.Refresh(ctx, "")
	if err != nil || info.Error != "" || info.AppCount != 0 {
		t.Fatalf("expected Refresh on 404 to return empty clean state, got info=%+v err=%v", info, err)
	}

	// Once a release is published, Refresh loads it immediately.
	hasRelease = true
	info, err = svc.Refresh(ctx, "")
	if err != nil || info.Error != "" || info.AppCount != 1 {
		t.Fatalf("expected Refresh after publish to load 1 app, got info=%+v err=%v", info, err)
	}
	page, err = svc.Catalog(ctx, scope, "", db.Query{Sort: "name", Page: paging.Page{Limit: 10}})
	if err != nil || page.Total != 1 || len(page.Items) != 1 {
		t.Fatalf("expected 1 app in catalog after publish, got page=%+v err=%v", page, err)
	}
}
