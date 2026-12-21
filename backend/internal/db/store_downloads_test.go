package db

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/paging"
	"appleseum/backend/internal/searchnorm"
	"appleseum/backend/internal/wire"
	"github.com/hyperion-cs/appleseum/applekit/ipa"
)

func TestStoreDownloadLifecycleAndSourceDetails(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.conn.Exec("INSERT INTO sessions(id,scope,csrf) VALUES('local','local','fixture')"); err != nil {
		t.Fatal(err)
	}
	scope := Scope{}
	id := NewId()
	cdHash := "0123456789abcdef0123456789abcdef01234567"
	item := StoreDownloadInput{
		Id:         id,
		StoreId:    "hyperion-cs/appleseum-store",
		Name:       "РСХБ",
		Bundle:     "ru.rshb.dbo",
		Version:    "22.10.2",
		Build:      "22.10.2",
		MinOs:      "12.0",
		ReleasedAt: "2022-11-08T08:03:06Z",
		CdHash:     cdHash,
		Url:        "https://example.com/rshb.ipa",
		Sha256:     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		AppId:      1_117_817_509,
		Size:       100,
	}
	enqueued, err := s.EnqueueStoreDownloads(ctx, scope, "local", []StoreDownloadInput{item})
	if err != nil || enqueued != 1 {
		t.Fatalf("enqueue store download: enqueued=%d err=%v", enqueued, err)
	}
	// Duplicate active store job is deduplicated.
	dupItem := item
	dupItem.Id = NewId()
	if dup, err := s.EnqueueStoreDownloads(ctx, scope, "local", []StoreDownloadInput{dupItem}); err != nil || dup != 0 {
		t.Fatalf("expected active dedup: dup=%d err=%v", dup, err)
	}
	// App Store session queue must ignore store jobs.
	if queued, err := s.Queued(ctx, "local"); err != nil || queued {
		t.Fatalf("apple Queued saw store job: queued=%v err=%v", queued, err)
	}
	if queued, err := s.HasQueuedStoreDownloads(ctx); err != nil || !queued {
		t.Fatalf("HasQueuedStoreDownloads: queued=%v err=%v", queued, err)
	}
	job, ok, err := s.ClaimStoreDownload(ctx)
	if err != nil || !ok || job.Id != id || job.CdHash != cdHash || job.Url != item.Url {
		t.Fatalf("ClaimStoreDownload: ok=%v job=%+v err=%v", ok, job, err)
	}
	// Fail then requeue via Retry (without Apple sign-in).
	if err := s.FinishDownload(ctx, id, wire.Failed, fault.DownloadFailed); err != nil {
		t.Fatal(err)
	}
	appCount, storeCount, err := s.RequeueFailedDownloads(ctx, scope, "local", false, []string{id})
	if err != nil || appCount != 0 || storeCount != 1 {
		t.Fatalf("RequeueFailedDownloads: app=%d store=%d err=%v", appCount, storeCount, err)
	}
	job, ok, err = s.ClaimStoreDownload(ctx)
	if err != nil || !ok {
		t.Fatalf("re-claim after retry: ok=%v err=%v", ok, err)
	}
	partial := filepath.Join(s.Directory(), "packages", id+".partial")
	if err := os.WriteFile(partial, []byte("ipa-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishStoreDownload(ctx, scope, partial, ipa.Metadata{
		Bundle:         "ru.rshb.dbo",
		Name:           "РСХБ",
		DisplayVersion: "22.10.2",
		Version:        "22.10.2",
		MinimumOs:      "12.0",
	}, job, 9, "", false); err != nil {
		t.Fatalf("PublishStoreDownload: %v", err)
	}
	detail, err := s.PackageDetailRecord(ctx, scope, id)
	if err != nil || detail.Source != wire.PackageSourceStore || detail.SourceStore != "hyperion-cs/appleseum-store" || detail.ReleasedAt != item.ReleasedAt {
		t.Fatalf("PackageDetailRecord: %+v err=%v", detail, err)
	}
	snap, err := s.StoreLibrarySnapshot(ctx, scope)
	if err != nil || len(snap) != 1 || snap[0].Bundle != "ru.rshb.dbo" || snap[0].CdHash != cdHash {
		t.Fatalf("StoreLibrarySnapshot: %+v err=%v", snap, err)
	}
	// Ready package prevents enqueueing the same version again.
	again := item
	again.Id = NewId()
	if enq, err := s.EnqueueStoreDownloads(ctx, scope, "local", []StoreDownloadInput{again}); err != nil || enq != 0 {
		t.Fatalf("expected ready dedup: enq=%d err=%v", enq, err)
	}
}

func TestStoreProjectionGroupingSearchFallbackAndIsolation(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.conn.Exec("INSERT INTO sessions(id,scope,csrf) VALUES('local','local','fixture')"); err != nil {
		t.Fatal(err)
	}
	scope := Scope{}

	publishStorePkg := func(storeId, bundle, name, version, releasedAt string, appId int64) string {
		t.Helper()
		id := NewId()
		in := StoreDownloadInput{
			Id:         id,
			StoreId:    storeId,
			Name:       name,
			Bundle:     bundle,
			Version:    version,
			Build:      version,
			MinOs:      "15.0",
			ReleasedAt: releasedAt,
			CdHash:     (strings.ReplaceAll(id, "-", "") + "00000000")[:40],
			Url:        "https://example.com/" + id + ".ipa",
			Sha256:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			AppId:      appId,
			Size:       128,
		}
		if _, err := s.EnqueueStoreDownloads(ctx, scope, "local", []StoreDownloadInput{in}); err != nil {
			t.Fatal(err)
		}
		job, ok, err := s.ClaimStoreDownload(ctx)
		if err != nil || !ok || job.Id != id {
			t.Fatalf("ClaimStoreDownload(%s): ok=%v job=%+v err=%v", id, ok, job, err)
		}
		partial := filepath.Join(s.Directory(), "packages", id+".partial")
		if err := os.WriteFile(partial, []byte("ipa-data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.PublishStoreDownload(ctx, scope, partial, ipa.Metadata{
			Bundle:         bundle,
			Name:           name,
			DisplayVersion: version,
			Version:        version,
			MinimumOs:      "15.0",
		}, job, 8, "", false); err != nil {
			t.Fatal(err)
		}
		return id
	}

	origId := publishStorePkg("org/repo", "ru.rshb.dbo", "РСХБ Оригинал", "1.0", "2025-01-01T00:00:00Z", 101)
	mimicId := publishStorePkg("org/repo", "ru.rshb.mimic", "Учет финансов", "2.0", "2026-01-01T00:00:00Z", 102)
	draftId := publishStorePkg("local/draft", "com.draft.shared", "Draft Mimic", "1.0", "2026-02-01T00:00:00Z", 103)

	// App Store and imported packages matching a store product join its product group and search terms;
	// standalone store bundles (product_id == '') stay isolated from non-store packages.
	appStoreId := NewId()
	partialAs := filepath.Join(s.Directory(), "packages", appStoreId+".partial")
	if err := os.WriteFile(partialAs, []byte("as-ipa"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginImport(ctx, Import{Id: appStoreId, SessionId: "local", Name: "AppStore RSHB", AppId: 201}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.conn.Exec("UPDATE packages SET source='appstore' WHERE id=?", appStoreId); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishDownload(ctx, scope, appStoreId, partialAs, ipa.Metadata{
		Bundle:         "ru.rshb.dbo",
		Name:           "AppStore RSHB",
		DisplayVersion: "1.0",
		Version:        "1.0",
		MinimumOs:      "15.0",
	}, 6, "1", "", "", false); err != nil {
		t.Fatal(err)
	}

	importMimicId := NewId()
	partialImportMimic := filepath.Join(s.Directory(), "packages", importMimicId+".partial")
	if err := os.WriteFile(partialImportMimic, []byte("imp-mimic-ipa"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginImport(ctx, Import{Id: importMimicId, SessionId: "local", Name: "Imported Mimic", AppId: -201}); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishImport(ctx, importMimicId, "", -201, partialImportMimic, ipa.Metadata{
		Bundle:         "ru.rshb.mimic",
		Name:           "Imported Mimic",
		DisplayVersion: "1.5",
		Version:        "1.5",
		MinimumOs:      "15.0",
	}, 13, "", ""); err != nil {
		t.Fatal(err)
	}

	standaloneImportId := NewId()
	partialStandalone := filepath.Join(s.Directory(), "packages", standaloneImportId+".partial")
	if err := os.WriteFile(partialStandalone, []byte("imp-standalone-ipa"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginImport(ctx, Import{Id: standaloneImportId, SessionId: "local", Name: "Standalone App", AppId: -202}); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishImport(ctx, standaloneImportId, "", -202, partialStandalone, ipa.Metadata{
		Bundle:         "com.example.standalone",
		Name:           "Standalone App",
		DisplayVersion: "1.0",
		Version:        "1.0",
		MinimumOs:      "15.0",
	}, 18, "", ""); err != nil {
		t.Fatal(err)
	}

	// Set a manual custom name for a mimicry bundle; store product must override it while active
	// and restore it if the store projection is pruned.
	if err := s.SetBundleCustomName(ctx, scope, "ru.rshb.dbo", "Manual RSHB"); err != nil {
		t.Fatal(err)
	}

	// Project two RSHB bundles into one product + one fallback bundle + one standalone bundle in org/repo.
	s.SetDefaultStore("org/repo")
	docRshb := searchnorm.PrepareDoc("Россельхозбанк", "РСХБ", "RSHB")
	docShared := searchnorm.PrepareDoc("Общий Продукт", "супер алиас")
	docStandalone := searchnorm.PrepareDoc("Standalone App", "storeonlytag")
	normRshb, compactRshb := docRshb.IndexNorm(), docRshb.IndexCompact()
	normShared, compactShared := docShared.IndexNorm(), docShared.IndexCompact()
	if err := s.ReplaceStoreProjection(ctx, "org/repo", []StoreBundleProjection{
		{
			BundleId:      "ru.rshb.dbo",
			ProductId:     "prod-rshb",
			DisplayName:   "Россельхозбанк",
			SearchNorm:    normRshb,
			SearchCompact: compactRshb,
		},
		{
			BundleId:      "ru.rshb.mimic",
			ProductId:     "prod-rshb",
			DisplayName:   "Россельхозбанк",
			SearchNorm:    normRshb,
			SearchCompact: compactRshb,
		},
		{
			BundleId:      "com.draft.shared",
			ProductId:     "prod-shared",
			DisplayName:   "Общий Продукт",
			SearchNorm:    normShared,
			SearchCompact: compactShared,
		},
		{
			BundleId:      "com.example.standalone",
			ProductId:     "",
			DisplayName:   "Standalone App",
			SearchNorm:    docStandalone.IndexNorm(),
			SearchCompact: docStandalone.IndexCompact(),
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Library groups store, App Store, and imported packages under sp:prod-rshb; standalone import stays isolated.
	libPage, err := s.Library(ctx, scope, Query{Sort: "name", Page: paging.Page{Limit: 10}})
	if err != nil {
		t.Fatal(err)
	}
	if libPage.Total != 3 {
		t.Fatalf("expected 3 library groups (1 rshb product + 1 fallback store product + 1 standalone import), got %d: %+v", libPage.Total, libPage.Items)
	}
	byId := map[string]wire.LibraryItem{}
	for _, it := range libPage.Items {
		byId[it.Id] = it
	}
	if rshb, ok := byId[mimicId]; !ok || rshb.ProductId != "prod-rshb" || rshb.Name != "Россельхозбанк" || rshb.VersionCount != 4 {
		t.Fatalf("expected grouped product head on mimicId=%s with 4 versions, got %+v", mimicId, libPage.Items)
	}
	if stItem, ok := byId[standaloneImportId]; !ok || stItem.ProductId != "" || stItem.Name != "Standalone App" || stItem.VersionCount != 1 {
		t.Fatalf("expected standalone import unaffected by store projection, got %+v", byId[standaloneImportId])
	}
	if draftItem, ok := byId[draftId]; !ok || draftItem.ProductId != "prod-shared" || draftItem.Name != "Общий Продукт" {
		t.Fatalf("expected draft store item to fall back to default store projection, got %+v", byId[draftId])
	}

	// PackageDetailRecord recognizes product on App Store/import packages (disabling rename) and keeps standalone renamable.
	for _, pid := range []string{appStoreId, importMimicId} {
		det, err := s.PackageDetailRecord(ctx, scope, pid)
		if err != nil {
			t.Fatal(err)
		}
		if det.ProductId != "prod-rshb" || det.CanRename || det.CustomName != "" {
			t.Fatalf("expected recognized product detail for %s, got %+v", pid, det)
		}
	}
	standaloneDet, err := s.PackageDetailRecord(ctx, scope, standaloneImportId)
	if err != nil {
		t.Fatal(err)
	}
	if standaloneDet.ProductId != "" || !standaloneDet.CanRename {
		t.Fatalf("expected standalone import renamable with empty ProductId, got %+v", standaloneDet)
	}

	// ExportRecords uses ProductName for recognized App Store/imported product packages and hides manual CustomName.
	exports, err := s.ExportRecords(ctx, scope, []string{appStoreId, importMimicId, standaloneImportId})
	if err != nil || len(exports) != 3 {
		t.Fatalf("ExportRecords: %+v err=%v", exports, err)
	}
	expById := map[string]ExportRecord{}
	for _, rec := range exports {
		expById[rec.Id] = rec
	}
	for _, pid := range []string{appStoreId, importMimicId} {
		if expById[pid].ProductName != "Россельхозбанк" || expById[pid].CustomName != "" {
			t.Fatalf("unexpected export record for recognized package %s: %+v", pid, expById[pid])
		}
	}
	if expById[standaloneImportId].ProductName != "" {
		t.Fatalf("unexpected ProductName for standalone import: %+v", expById[standaloneImportId])
	}

	// PackageVersions and LibraryVersionGroups return all 4 versions regardless of which member ID is passed.
	vers, err := s.PackageVersions(ctx, scope, false, appStoreId)
	if err != nil || len(vers) != 4 {
		t.Fatalf("PackageVersions(%s): %+v err=%v", appStoreId, vers, err)
	}
	groups, err := s.LibraryVersionGroups(ctx, scope, false, []string{origId})
	if err != nil || len(groups) != 1 || groups[0].Id != origId || groups[0].ProductId != "prod-rshb" || len(groups[0].Versions) != 4 {
		t.Fatalf("LibraryVersionGroups: %+v err=%v", groups, err)
	}

	// Grouped selection and raw selection support product/alias search across store, App Store, and import;
	// standalone non-store import must NOT match store-only search terms.
	groupedSel, err := s.LibraryGroupedSelection(ctx, scope, wire.Selection{Filter: &wire.Filter{Query: "рсхб"}}, false)
	if err != nil || len(groupedSel) != 1 || groupedSel[0].VersionCount != 4 {
		t.Fatalf("LibraryGroupedSelection by product alias failed: %+v err=%v", groupedSel, err)
	}
	sel, err := s.LibrarySelection(ctx, scope, wire.Selection{Filter: &wire.Filter{Query: "россельхоз"}}, false)
	if err != nil || len(sel) != 4 {
		t.Fatalf("expected 4 packages matching product name (store + appstore + import), got %d: %+v err=%v", len(sel), sel, err)
	}
	standaloneSearch, err := s.LibrarySelection(ctx, scope, wire.Selection{Filter: &wire.Filter{Query: "storeonlytag"}}, false)
	if err != nil || len(standaloneSearch) != 0 {
		t.Fatalf("expected standalone non-store import not to match store-only tag, got %+v err=%v", standaloneSearch, err)
	}
	translitSel, err := s.LibraryGroupedSelection(ctx, scope, wire.Selection{Filter: &wire.Filter{Query: "rosselhozbank"}}, false)
	if err != nil || len(translitSel) != 1 || translitSel[0].VersionCount != 4 {
		t.Fatalf("LibraryGroupedSelection by transliterated product name failed: %+v err=%v", translitSel, err)
	}
	ruFromLatinAlias, err := s.LibraryGroupedSelection(ctx, scope, wire.Selection{Filter: &wire.Filter{Query: "super"}}, false)
	if err != nil || len(ruFromLatinAlias) != 1 {
		t.Fatalf("LibraryGroupedSelection by transliterated query for Cyrillic alias failed: %+v err=%v", ruFromLatinAlias, err)
	}

	// Create hosting on mimicId and verify HostingPackages + Hostings search by product alias.
	hostingId := NewId()
	if _, err := s.CreateHosting(ctx, Scope{}, NewHosting{
		Id:        hostingId,
		SessionId: "local",
		Owner:     "local-user",
		Name:      "Local",
		Packages:  []string{mimicId},
		Limit:     8,
	}); err != nil {
		t.Fatal(err)
	}
	hostingPkgs, err := s.HostingPackages(ctx, []string{hostingId}, false)
	if err != nil || len(hostingPkgs[hostingId]) != 1 || hostingPkgs[hostingId][0].Bundle != "ru.rshb.mimic" || hostingPkgs[hostingId][0].SourceStore != "org/repo" {
		t.Fatalf("HostingPackages: %+v err=%v", hostingPkgs, err)
	}
	hostingsPage, err := s.Hostings(ctx, scope, Query{Search: "рсхб", Sort: "createdAt", Desc: true, Page: paging.Page{Limit: 10}})
	if err != nil || hostingsPage.Total != 1 || hostingsPage.Items[0].Id != hostingId {
		t.Fatalf("Hostings search by product alias failed: %+v err=%v", hostingsPage, err)
	}

	// Pruning inactive stores removes their projection rows, disbands product groups, and reveals manual bundle_meta name.
	if err := s.PruneStoreProjections(ctx, []string{"other/repo"}); err != nil {
		t.Fatal(err)
	}
	afterPrune, err := s.Library(ctx, scope, Query{Sort: "name", Page: paging.Page{Limit: 10}})
	if err != nil || afterPrune.Total != 4 {
		t.Fatalf("expected 4 rows after pruning org/repo projection (mimic/dbo/draft/standalone), got total=%d err=%v", afterPrune.Total, err)
	}
	for _, it := range afterPrune.Items {
		if it.ProductId != "" {
			t.Fatalf("expected empty ProductId after pruning projection, got %+v", it)
		}
	}
	restoredDet, err := s.PackageDetailRecord(ctx, scope, appStoreId)
	if err != nil || !restoredDet.CanRename || restoredDet.CustomName != "Manual RSHB" {
		t.Fatalf("expected manual bundle_meta name restored after pruning projection, got %+v err=%v", restoredDet, err)
	}
}

func TestLegacyStoreSortPreferencesNormalized(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	sessionId := NewId()
	if _, err := s.conn.ExecContext(ctx, `INSERT INTO sessions(id,scope,csrf) VALUES(?,'local','fixture')`, sessionId); err != nil {
		t.Fatal(err)
	}
	if _, err := s.conn.ExecContext(ctx, `INSERT INTO table_preferences(session_id,resource,sort,direction,delisted,mine,revision) VALUES(?,?,?,?,0,1,1)`, sessionId, string(wire.StoreTable), "status", "desc"); err != nil {
		t.Fatal(err)
	}
	tables, err := s.Tables(ctx, sessionId)
	if err != nil {
		t.Fatal(err)
	}
	if tables.Store.Value.Sort != "name" || tables.Store.Value.Direction != wire.Ascending {
		t.Fatalf("expected invalid store sort preference normalized to name/asc, got %+v", tables.Store.Value)
	}
}

func TestPublishStoreDownloadRespectsPublicIsolation(t *testing.T) {
	const (
		bundle  = "com.example.yaqin"
		cdHash  = "1111111111111111111111111111111111111111"
		version = "1.0.0"
		build   = "10"
	)
	s := testStore(t)
	ctx := context.Background()
	for _, sid := range []string{"sess-a", "sess-b"} {
		if _, err := s.conn.ExecContext(ctx, `INSERT INTO sessions(id,scope,csrf) VALUES(?,'public','fixture')`, sid); err != nil {
			t.Fatal(err)
		}
	}
	meta := ipa.Metadata{
		Bundle:         bundle,
		Name:           "Yaqin Messenger",
		DisplayVersion: version,
		Version:        build,
		MinimumOs:      "15.0",
	}
	queueAndClaim := func(owner, sessionId string) (string, StoreJob, string) {
		t.Helper()
		id := NewId()
		in := StoreDownloadInput{
			Id:      id,
			StoreId: "hyperion-cs/appleseum-store",
			Name:    "Yaqin Messenger",
			Bundle:  bundle,
			Version: version,
			Build:   build,
			MinOs:   "15.0",
			CdHash:  cdHash,
			Url:     "https://example.com/" + id + ".ipa",
			Sha256:  strings.Repeat("a", 64),
			AppId:   777_001,
			Size:    9,
		}
		if enq, err := s.EnqueueStoreDownloads(ctx, Scope{Owner: owner, Public: true}, sessionId, []StoreDownloadInput{in}); err != nil || enq != 1 {
			t.Fatalf("EnqueueStoreDownloads(%s): enq=%d err=%v", owner, enq, err)
		}
		job, ok, err := s.ClaimStoreDownload(ctx)
		if err != nil || !ok || job.Id != id {
			t.Fatalf("ClaimStoreDownload(%s): ok=%v job=%+v err=%v", owner, ok, job, err)
		}
		partial := filepath.Join(s.Directory(), "packages", id+".partial")
		if err := os.WriteFile(partial, []byte("ipa-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		return id, job, partial
	}

	// Queue for both isolated accounts before publishing either, then publish both.
	idA, jobA, partialA := queueAndClaim("acc-a", "sess-a")
	idB, jobB, partialB := queueAndClaim("acc-b", "sess-b")

	scopeA := Scope{Owner: "acc-a", Public: true}
	scopeB := Scope{Owner: "acc-b", Public: true}
	if err := s.PublishStoreDownload(ctx, scopeA, partialA, meta, jobA, 9, "", false); err != nil {
		t.Fatalf("PublishStoreDownload(acc-a): %v", err)
	}
	if err := s.PublishStoreDownload(ctx, scopeB, partialB, meta, jobB, 9, "", false); err != nil {
		t.Fatalf("PublishStoreDownload(acc-b) in isolated public mode failed: %v", err)
	}
	for _, pair := range []struct {
		id    string
		scope Scope
	}{{idA, scopeA}, {idB, scopeB}} {
		detail, err := s.PackageDetailRecord(ctx, pair.scope, pair.id)
		if err != nil || detail.Owner != pair.scope.Owner {
			t.Fatalf("PackageDetailRecord(%s): %+v err=%v", pair.scope.Owner, detail, err)
		}
		snap, err := s.StoreLibrarySnapshot(ctx, pair.scope)
		if err != nil || len(snap) != 1 || snap[0].Bundle != bundle || snap[0].CdHash != cdHash {
			t.Fatalf("StoreLibrarySnapshot(%s): %+v err=%v", pair.scope.Owner, snap, err)
		}
	}

	// Same-account duplicate publish must still cancel.
	dupId := NewId()
	if _, err := s.conn.ExecContext(ctx, "INSERT INTO packages(id,account_id,app_id,name,created_at,source,source_store) VALUES(?,?,?,?,?,'store','hyperion-cs/appleseum-store')", dupId, "acc-b", 777_001, "Yaqin Messenger", now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.conn.ExecContext(ctx, "INSERT INTO downloads(package_id,session_id,status,total,store_id,store_bundle,store_version,store_build,store_cd_hash) VALUES(?,?,?,?,?,?,?,?,?)", dupId, "sess-b", wire.Queued, 9, "hyperion-cs/appleseum-store", bundle, version, build, cdHash); err != nil {
		t.Fatal(err)
	}
	dupJob, ok, err := s.ClaimStoreDownload(ctx)
	if err != nil || !ok || dupJob.Id != dupId {
		t.Fatalf("ClaimStoreDownload(dup): ok=%v job=%+v err=%v", ok, dupJob, err)
	}
	dupPartial := filepath.Join(s.Directory(), "packages", dupId+".partial")
	if err := os.WriteFile(dupPartial, []byte("ipa-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishStoreDownload(ctx, scopeB, dupPartial, meta, dupJob, 9, "", false); !errors.Is(err, fault.Canceled) {
		t.Fatalf("same-account duplicate PublishStoreDownload = %v, want fault.Canceled", err)
	}

	// Shared-library public mode must still deduplicate across accounts.
	sharedId := NewId()
	if _, err := s.conn.ExecContext(ctx, "INSERT INTO accounts(id) VALUES('acc-c')"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.conn.ExecContext(ctx, "INSERT INTO packages(id,account_id,app_id,name,created_at,source,source_store) VALUES(?,?,?,?,?,'store','hyperion-cs/appleseum-store')", sharedId, "acc-c", 777_001, "Yaqin Messenger", now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.conn.ExecContext(ctx, "INSERT INTO downloads(package_id,session_id,status,total,store_id,store_bundle,store_version,store_build,store_cd_hash) VALUES(?,?,?,?,?,?,?,?,?)", sharedId, "sess-b", wire.Queued, 9, "hyperion-cs/appleseum-store", bundle, version, build, cdHash); err != nil {
		t.Fatal(err)
	}
	sharedJob, ok, err := s.ClaimStoreDownload(ctx)
	if err != nil || !ok || sharedJob.Id != sharedId {
		t.Fatalf("ClaimStoreDownload(shared): ok=%v job=%+v err=%v", ok, sharedJob, err)
	}
	sharedPartial := filepath.Join(s.Directory(), "packages", sharedId+".partial")
	if err := os.WriteFile(sharedPartial, []byte("ipa-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	sharedScope := Scope{Owner: "acc-c", Public: true, SharedLibrary: true}
	if err := s.PublishStoreDownload(ctx, sharedScope, sharedPartial, meta, sharedJob, 9, "", false); !errors.Is(err, fault.Canceled) {
		t.Fatalf("shared-library cross-account PublishStoreDownload = %v, want fault.Canceled", err)
	}
}
