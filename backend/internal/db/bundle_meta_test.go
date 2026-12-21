package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/paging"
	"appleseum/backend/internal/searchnorm"
	"appleseum/backend/internal/wire"
)

func TestBundleMetaRenameSearchHostingsAndExportRecords(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.conn.Exec("INSERT INTO accounts(id) VALUES('local'),('other')"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.conn.Exec("INSERT INTO sessions(id,scope,csrf) VALUES('s1','local','csrf')"); err != nil {
		t.Fatal(err)
	}

	localScope := Scope{Owner: "local"}
	pubUserScope := Scope{Owner: "local", Public: true}
	pubOtherScope := Scope{Owner: "other", Public: true}
	pubGuestScope := Scope{Public: true}
	pubRootScope := Scope{Owner: "local", Public: true, Service: true}

	pkg1 := NewId()
	pkg2 := NewId()
	storePkg := NewId()
	for _, p := range []struct {
		id, bundle, name, ver, source, storeId string
		appId                                  int64
	}{
		{pkg1, "ru.vk.admin", "VK Admin: Manage communities", "1.28.4", "", "", 1_219_369_741},
		{pkg2, "ru.vk.admin", "VK Admin: Manage communities", "1.29.0", "", "", 1_219_369_741},
		{storePkg, "io.lithiclabs.strata", "Strata Archeology", "1.4.1", "store", "org/repo", 6_736_723_640},
	} {
		if _, err := s.conn.Exec(
			`INSERT INTO packages(id,account_id,app_id,name,created_at,bundle,version,display_version,minimum_os,size,source,source_store,blob_sha256)
 VALUES(?,'local',?,?,?,?,?,?, '15.0', 1024, ?, ?, ?)`,
			p.id, p.appId, p.name, "2026-12-12T10:00:00Z", p.bundle, p.ver, p.ver, p.source, p.storeId, p.id,
		); err != nil {
			t.Fatal(err)
		}
	}

	s.SetDefaultStore("org/repo")
	doc := searchnorm.PrepareDoc("Т-Банк")
	if err := s.ReplaceStoreProjection(ctx, "org/repo", []StoreBundleProjection{{
		BundleId:      "io.lithiclabs.strata",
		ProductId:     "prod-tbank",
		DisplayName:   "Т-Банк",
		SearchNorm:    doc.IndexNorm(),
		SearchCompact: doc.IndexCompact(),
	}}); err != nil {
		t.Fatal(err)
	}

	if err := s.SetBundleCustomName(ctx, localScope, "ru.vk.admin", "VK Админ"); err != nil {
		t.Fatal(err)
	}
	// Writing a row into bundle_meta for a store bundle must be ignored by display/details/export queries.
	if err := s.SetBundleCustomName(ctx, localScope, "io.lithiclabs.strata", "Ignored"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetBundleCustomName(ctx, pubGuestScope, "ru.vk.admin", "Nope"); err != fault.ReadOnly {
		t.Fatalf("expected ReadOnly for unauthenticated public scope, got %v", err)
	}

	detail, err := s.PackageDetailRecord(ctx, localScope, pkg1)
	if err != nil {
		t.Fatal(err)
	}
	if detail.CustomName != "VK Админ" || detail.Name != "VK Admin: Manage communities" || !detail.CanRename {
		t.Fatalf("unexpected non-store package details: %+v", detail)
	}
	if dUser, err := s.PackageDetailRecord(ctx, pubUserScope, pkg1); err != nil || !dUser.CanRename || dUser.CustomName != "" {
		t.Fatalf("expected private public user CanRename=true and isolated CustomName='', got %+v err=%v", dUser, err)
	}
	if dRoot, err := s.PackageDetailRecord(ctx, pubRootScope, pkg1); err != nil || !dRoot.CanRename || dRoot.CustomName != "VK Админ" {
		t.Fatalf("expected public root CanRename=true and CustomName='VK Админ', got %+v err=%v", dRoot, err)
	}
	if dStore, err := s.PackageDetailRecord(ctx, localScope, storePkg); err != nil || dStore.CanRename || dStore.CustomName != "" {
		t.Fatalf("expected store package CanRename=false and empty CustomName, got %+v err=%v", dStore, err)
	}
	if dOther, err := s.PackageDetailRecord(ctx, Scope{Owner: "other", Public: true, SharedLibrary: true}, pkg1); err != nil || !dOther.CanRename || dOther.CustomName != "VK Админ" {
		t.Fatalf("expected shared public user to inherit root name and allow rename, got %+v err=%v", dOther, err)
	}

	// Library displays custom name and matches searches for custom name (incl. translit) and original name.
	for _, query := range []string{"админ", "vk admin", "admin"} {
		page, err := s.Library(ctx, localScope, Query{Sort: "name", Search: query, Page: paging.Page{Limit: 10}, Mine: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 || page.Items[0].Name != "VK Админ" || page.Items[0].BundleName != "VK Admin: Manage communities" {
			t.Fatalf("query %q unexpected library result: %+v", query, page.Items)
		}
	}

	// Hosting creation, search, HostingPackages, and HostedFiles use the custom name.
	hostingId := NewId()
	if _, err := s.CreateHosting(ctx, Scope{}, NewHosting{Id: hostingId, SessionId: "s1", Owner: "local", Name: "local", Packages: []string{pkg1}, Limit: 8}); err != nil {
		t.Fatal(err)
	}
	hostings, err := s.Hostings(ctx, localScope, Query{Sort: "name", Search: "админ", Page: paging.Page{Limit: 10}})
	if err != nil || len(hostings.Items) != 1 || hostings.Items[0].Name != "VK Админ" {
		t.Fatalf("unexpected hosting search result: %+v err=%v", hostings.Items, err)
	}
	hosted, err := s.HostedFiles(ctx, hostingId, false)
	if err != nil || len(hosted) != 1 || hosted[0].DisplayName != "VK Админ" {
		t.Fatalf("unexpected hosted file display name: %+v err=%v", hosted, err)
	}

	// ExportRecords resolves ProductName for store products and CustomName for non-store bundles.
	exports, err := s.ExportRecords(ctx, localScope, []string{pkg1, storePkg})
	if err != nil || len(exports) != 2 {
		t.Fatalf("ExportRecords: %+v err=%v", exports, err)
	}
	byId := map[string]ExportRecord{}
	for _, rec := range exports {
		byId[rec.Id] = rec
	}
	if byId[pkg1].CustomName != "VK Админ" || byId[pkg1].ProductName != "" {
		t.Fatalf("unexpected export record for renamed bundle: %+v", byId[pkg1])
	}
	if byId[storePkg].ProductName != "Т-Банк" || byId[storePkg].CustomName != "" {
		t.Fatalf("unexpected export record for store product: %+v", byId[storePkg])
	}

	// Per-owner isolation in private public mode vs fallback in shared public mode.
	if err := s.SetBundleCustomName(ctx, pubUserScope, "ru.vk.admin", "Мой ВК"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetBundleCustomName(ctx, pubOtherScope, "ru.vk.admin", "Чужой ВК"); err != nil {
		t.Fatal(err)
	}
	userHostingId := NewId()
	if _, err := s.CreateHosting(ctx, Scope{}, NewHosting{Id: userHostingId, SessionId: "s1", Owner: "account:local", Name: "local", Packages: []string{pkg1}, Limit: 8}); err != nil {
		t.Fatal(err)
	}
	if rootHostings, err := s.Hostings(ctx, pubRootScope, Query{Sort: "name", Search: "мой вк", Page: paging.Page{Limit: 10}}); err != nil || len(rootHostings.Items) != 1 || rootHostings.Items[0].Id != userHostingId || rootHostings.Items[0].Name != "Мой ВК" {
		t.Fatalf("expected root hosting view to resolve owner's custom name, got %+v err=%v", rootHostings.Items, err)
	}
	if userHosted, err := s.HostedFiles(ctx, userHostingId, false); err != nil || len(userHosted) != 1 || userHosted[0].DisplayName != "Мой ВК" {
		t.Fatalf("expected user HostedFiles to use account custom name, got %+v err=%v", userHosted, err)
	}
	// Root search by user's overridden custom name in private mode must not match root's own hosting.
	if rootOnly, err := s.Hostings(ctx, pubRootScope, Query{Sort: "name", Search: "админ", Page: paging.Page{Limit: 10}}); err != nil || len(rootOnly.Items) != 1 || rootOnly.Items[0].Id != hostingId {
		t.Fatalf("expected root name search to match only local/root hosting, got %+v err=%v", rootOnly.Items, err)
	}

	// Clearing custom name reverts display name to original.
	if err := s.SetBundleCustomName(ctx, localScope, "ru.vk.admin", "   "); err != nil {
		t.Fatal(err)
	}
	page, err := s.Library(ctx, localScope, Query{Sort: "name", Search: "админ", Page: paging.Page{Limit: 10}, Mine: true})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("expected cleared custom name no longer matched: %+v err=%v", page.Items, err)
	}
	allPage, err := s.Library(ctx, localScope, Query{Sort: "name", Page: paging.Page{Limit: 10}, Mine: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(allPage.Items, func(it wire.LibraryItem) bool {
		return it.Bundle == "ru.vk.admin" && it.Name == "VK Admin: Manage communities"
	}) {
		t.Fatalf("expected original name restored in Library, got %+v", allPage.Items)
	}

	if err := s.SetBundleCustomName(ctx, localScope, "", "nope"); err != fault.InvalidRequest {
		t.Fatalf("expected InvalidRequest for empty bundle, got %v", err)
	}
}

func TestBundleMetaSharedFallbackSearchAndHostingOrder(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.conn.Exec("INSERT INTO accounts(id) VALUES('u1'),('u2')"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.conn.Exec("INSERT INTO sessions(id,scope,csrf) VALUES('s1','public','csrf')"); err != nil {
		t.Fatal(err)
	}

	pkgA := NewId()
	pkgB := NewId()
	for _, p := range []struct{ id, owner, bundle, name string }{
		{pkgA, "u1", "com.example.a", "Orig A"},
		{pkgB, "u2", "com.example.b", "Orig B"},
	} {
		if _, err := s.conn.Exec(
			`INSERT INTO packages(id,account_id,app_id,name,created_at,bundle,version,display_version,minimum_os,size,source,source_store,blob_sha256)
 VALUES(?,?,0,?,'2026-12-12T10:00:00Z',?,'1.0','1.0','15.0',1024,'import','',?)`,
			p.id, p.owner, p.name, p.bundle, p.id,
		); err != nil {
			t.Fatal(err)
		}
	}

	rootScope := Scope{Public: true, Service: true, SharedLibrary: true}
	u1Shared := Scope{Owner: "u1", Public: true, SharedLibrary: true}
	u2Shared := Scope{Owner: "u2", Public: true, SharedLibrary: true}

	if err := s.SetBundleCustomName(ctx, rootScope, "com.example.a", "Альфа"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetBundleCustomName(ctx, rootScope, "com.example.b", "Омега"); err != nil {
		t.Fatal(err)
	}
	// u1 overrides root's "Альфа" with "Янтарь", so "Альфа" must no longer match for u1,
	// while u2 still inherits and matches "Альфа".
	if err := s.SetBundleCustomName(ctx, u1Shared, "com.example.a", "Янтарь"); err != nil {
		t.Fatal(err)
	}

	if p, err := s.Library(ctx, u1Shared, Query{Sort: "name", Search: "альфа", Page: paging.Page{Limit: 10}}); err != nil || len(p.Items) != 0 {
		t.Fatalf("expected overridden root name not matched for u1, got %+v err=%v", p.Items, err)
	}
	if p, err := s.Library(ctx, u1Shared, Query{Sort: "name", Search: "янтарь", Page: paging.Page{Limit: 10}}); err != nil || len(p.Items) != 1 || p.Items[0].Name != "Янтарь" {
		t.Fatalf("expected personal override matched for u1, got %+v err=%v", p.Items, err)
	}
	if p, err := s.Library(ctx, u2Shared, Query{Sort: "name", Search: "альфа", Page: paging.Page{Limit: 10}}); err != nil || len(p.Items) != 1 || p.Items[0].Name != "Альфа" {
		t.Fatalf("expected root default matched for u2, got %+v err=%v", p.Items, err)
	}
	if p, err := s.Library(ctx, u1Shared, Query{Sort: "name", Search: "омега", Page: paging.Page{Limit: 10}}); err != nil || len(p.Items) != 1 || p.Items[0].Name != "Омега" {
		t.Fatalf("expected root default inherited for unoverridden bundle, got %+v err=%v", p.Items, err)
	}

	// Multi-package hosting ordering uses each hosting owner's effective display name:
	// u1 sees Омега before Янтарь, while u2 sees Альфа before Омега.
	h1 := NewId()
	h2 := NewId()
	if _, err := s.CreateHosting(ctx, Scope{}, NewHosting{Id: h1, SessionId: "s1", Owner: "account:u1", Name: "u1", Packages: []string{pkgA, pkgB}, Limit: 8}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateHosting(ctx, Scope{}, NewHosting{Id: h2, SessionId: "s1", Owner: "account:u2", Name: "u2", Packages: []string{pkgA, pkgB}, Limit: 8}); err != nil {
		t.Fatal(err)
	}
	u1HostingScope := Scope{Owner: "account:u1", Public: true, SharedLibrary: true}
	u2HostingScope := Scope{Owner: "account:u2", Public: true, SharedLibrary: true}
	item1, err := s.Hosting(ctx, u1HostingScope, h1)
	if err != nil || item1.Name != "Омега" {
		t.Fatalf("expected u1 hosting title 'Омега', got %+v err=%v", item1, err)
	}
	item2, err := s.Hosting(ctx, u2HostingScope, h2)
	if err != nil || item2.Name != "Альфа" {
		t.Fatalf("expected u2 hosting title 'Альфа', got %+v err=%v", item2, err)
	}
	if pkgs1, err := s.HostingPackages(ctx, []string{h1}, true); err != nil || len(pkgs1[h1]) != 2 || pkgs1[h1][0].DisplayName != "Омега" || pkgs1[h1][1].DisplayName != "Янтарь" {
		t.Fatalf("unexpected u1 HostingPackages order: %+v err=%v", pkgs1[h1], err)
	}
	if pkgs2, err := s.HostingPackages(ctx, []string{h2}, true); err != nil || len(pkgs2[h2]) != 2 || pkgs2[h2][0].DisplayName != "Альфа" || pkgs2[h2][1].DisplayName != "Омега" {
		t.Fatalf("unexpected u2 HostingPackages order: %+v err=%v", pkgs2[h2], err)
	}
	if rootSearch, err := s.Hostings(ctx, rootScope, Query{Sort: "name", Search: "альфа", Page: paging.Page{Limit: 10}}); err != nil || len(rootSearch.Items) != 1 || rootSearch.Items[0].Id != h2 {
		t.Fatalf("expected hosting search 'альфа' to match only u2 hosting, got %+v err=%v", rootSearch.Items, err)
	}
}

func TestMigration008To009MigratesBundleMetaToRoot(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	rawDb, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db")+connectionPragmas)
	if err != nil {
		t.Fatal(err)
	}
	for v := 1; v <= 8; v++ {
		script, err := migrations.ReadFile("migrations/00" + string(rune('0'+v)) + ".sql")
		if err != nil {
			rawDb.Close()
			t.Fatal(err)
		}
		if _, err := rawDb.Exec(string(script)); err != nil {
			rawDb.Close()
			t.Fatalf("migration %d: %v", v, err)
		}
	}
	if _, err := rawDb.Exec(`INSERT INTO bundle_meta(bundle_id,custom_name,search_norm,search_compact) VALUES('com.example.old','Старое','старое','старое')`); err != nil {
		rawDb.Close()
		t.Fatal(err)
	}
	if err := rawDb.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	var version int
	if err := s.conn.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("user_version = %d (%v), want %d", version, err, schemaVersion)
	}
	rootName, err := s.BundleRootCustomName(context.Background(), "com.example.old")
	if err != nil || rootName != "Старое" {
		t.Fatalf("migrated root name = %q (%v), want 'Старое'", rootName, err)
	}
}

func TestBundleMetaStandaloneStoreBundleVsStoreProduct(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.conn.Exec("INSERT INTO accounts(id) VALUES('local')"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.conn.Exec("INSERT INTO sessions(id,scope,csrf) VALUES('s1','local','csrf')"); err != nil {
		t.Fatal(err)
	}

	localScope := Scope{Owner: "local"}
	importPkg := NewId()
	storeStandalonePkg := NewId()
	storeProductPkg := NewId()
	for _, p := range []struct {
		id, bundle, name, ver, releasedAt, source, storeId string
		appId                                              int64
	}{
		{importPkg, "ru.vk.admin", "VK Admin", "1.0", "2026-12-01T10:00:00Z", "import", "", 1_219_369_741},
		{storeStandalonePkg, "ru.vk.admin", "VK Admin", "2.0", "2026-12-12T10:00:00Z", "store", "org/repo", 1_219_369_741},
		{storeProductPkg, "io.lithiclabs.strata", "Strata Archeology", "1.4.1", "2026-12-10T10:00:00Z", "store", "org/repo", 6_736_723_640},
	} {
		if _, err := s.conn.Exec(
			`INSERT INTO packages(id,account_id,app_id,name,created_at,released_at,bundle,version,display_version,minimum_os,size,source,source_store,blob_sha256)
 VALUES(?,'local',?,?,?,?,?,?,?, '15.0', 1024, ?, ?, ?)`,
			p.id, p.appId, p.name, p.releasedAt, p.releasedAt, p.bundle, p.ver, p.ver, p.source, p.storeId, p.id,
		); err != nil {
			t.Fatal(err)
		}
	}

	s.SetDefaultStore("org/repo")
	vkDoc := searchnorm.PrepareDoc("VK Admin")
	tbankDoc := searchnorm.PrepareDoc("Т-Банк")
	if err := s.ReplaceStoreProjection(ctx, "org/repo", []StoreBundleProjection{
		{
			BundleId:      "ru.vk.admin",
			ProductId:     "",
			DisplayName:   "VK Admin",
			SearchNorm:    vkDoc.IndexNorm(),
			SearchCompact: vkDoc.IndexCompact(),
		},
		{
			BundleId:      "io.lithiclabs.strata",
			ProductId:     "prod-tbank",
			DisplayName:   "Т-Банк",
			SearchNorm:    tbankDoc.IndexNorm(),
			SearchCompact: tbankDoc.IndexCompact(),
		},
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.SetBundleCustomName(ctx, localScope, "ru.vk.admin", "VK Админ"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetBundleCustomName(ctx, localScope, "io.lithiclabs.strata", "Ignored"); err != nil {
		t.Fatal(err)
	}

	standaloneDetail, err := s.PackageDetailRecord(ctx, localScope, storeStandalonePkg)
	if err != nil {
		t.Fatal(err)
	}
	if !standaloneDetail.CanRename || standaloneDetail.ProductId != "" || standaloneDetail.CustomName != "VK Админ" {
		t.Fatalf("unexpected standalone store bundle detail: %+v", standaloneDetail)
	}

	productDetail, err := s.PackageDetailRecord(ctx, localScope, storeProductPkg)
	if err != nil {
		t.Fatal(err)
	}
	if productDetail.CanRename || productDetail.ProductId != "prod-tbank" || productDetail.CustomName != "" {
		t.Fatalf("unexpected store product detail: %+v", productDetail)
	}

	page, err := s.Library(ctx, localScope, Query{Sort: "name", Search: "админ", Page: paging.Page{Limit: 10}, Mine: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Id != storeStandalonePkg || page.Items[0].Name != "VK Админ" || page.Items[0].ProductId != "" {
		t.Fatalf("unexpected grouped library result for mixed bundle: %+v", page.Items)
	}

	exports, err := s.ExportRecords(ctx, localScope, []string{storeStandalonePkg, storeProductPkg})
	if err != nil || len(exports) != 2 {
		t.Fatalf("ExportRecords: %+v err=%v", exports, err)
	}
	byId := map[string]ExportRecord{}
	for _, rec := range exports {
		byId[rec.Id] = rec
	}
	if byId[storeStandalonePkg].CustomName != "VK Админ" || byId[storeStandalonePkg].ProductName != "" {
		t.Fatalf("unexpected export record for standalone store bundle: %+v", byId[storeStandalonePkg])
	}
	if byId[storeProductPkg].ProductName != "Т-Банк" || byId[storeProductPkg].CustomName != "" {
		t.Fatalf("unexpected export record for store product: %+v", byId[storeProductPkg])
	}

	standaloneHostingId := NewId()
	if _, err := s.CreateHosting(ctx, Scope{}, NewHosting{Id: standaloneHostingId, SessionId: "s1", Owner: "local", Name: "local", Packages: []string{storeStandalonePkg}, Limit: 8}); err != nil {
		t.Fatal(err)
	}
	hostings, err := s.Hostings(ctx, localScope, Query{Sort: "name", Search: "админ", Page: paging.Page{Limit: 10}})
	if err != nil || len(hostings.Items) != 1 || hostings.Items[0].Id != standaloneHostingId || hostings.Items[0].Name != "VK Админ" {
		t.Fatalf("unexpected standalone hosting search result: %+v err=%v", hostings.Items, err)
	}
	standaloneHosted, err := s.HostedFiles(ctx, standaloneHostingId, false)
	if err != nil || len(standaloneHosted) != 1 || standaloneHosted[0].DisplayName != "VK Админ" || standaloneHosted[0].ProductId != "" {
		t.Fatalf("unexpected standalone hosted file: %+v err=%v", standaloneHosted, err)
	}

	productHostingId := NewId()
	if _, err := s.CreateHosting(ctx, Scope{}, NewHosting{Id: productHostingId, SessionId: "s1", Owner: "local", Name: "local", Packages: []string{storeProductPkg}, Limit: 8}); err != nil {
		t.Fatal(err)
	}
	productHosted, err := s.HostedFiles(ctx, productHostingId, false)
	if err != nil || len(productHosted) != 1 || productHosted[0].DisplayName != "Т-Банк" || productHosted[0].ProductId != "prod-tbank" {
		t.Fatalf("unexpected product hosted file: %+v err=%v", productHosted, err)
	}
}
