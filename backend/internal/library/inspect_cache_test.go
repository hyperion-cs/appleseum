package library

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit/ipa"

	"appleseum/backend/internal/db"
	"appleseum/backend/internal/wire"
)

func openTestLibrary(t *testing.T) (string, *db.Db, *Service) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return dir, store, New(store, nil, func(string, error) {}, false)
}

func makeMinimalUnnormalizedIpa(t *testing.T, bundle, version string, withAccountMeta bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	info := fmt.Sprintf(`<plist><dict><key>CFBundleIdentifier</key><string>%s</string><key>CFBundleVersion</key><string>%s</string><key>CFBundleShortVersionString</key><string>%s</string><key>CFBundleExecutable</key><string>App</string></dict></plist>`, bundle, version, version)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "Payload/App.app/Info.plist", Method: zip.Deflate, CreatorVersion: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(info)); err != nil {
		t.Fatal(err)
	}
	macho := make([]byte, 32)
	macho[0], macho[1], macho[2], macho[3] = 0xcf, 0xfa, 0xed, 0xfe
	macho[4], macho[5], macho[6], macho[7] = 0x0c, 0x00, 0x00, 0x01
	macho[12] = 2
	execW, err := zw.CreateHeader(&zip.FileHeader{Name: "Payload/App.app/App", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execW.Write(macho); err != nil {
		t.Fatal(err)
	}
	if withAccountMeta {
		meta := `<plist><dict><key>appleId</key><string>user@example.com</string><key>itemName</key><string>App</string></dict></plist>`
		mw, err := zw.Create("iTunesMetadata.plist")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mw.Write([]byte(meta)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestInspectCacheHitsMemoryAndSqliteAcrossRestart(t *testing.T) {
	ctx := context.Background()
	dir, store, svc := openTestLibrary(t)
	if err := store.EnsureLocalSession(ctx, "csrf"); err != nil {
		t.Fatal(err)
	}
	pkgId := db.NewId()
	blobSha := strings.Repeat("b", 64)
	blobPath := store.BlobPath(blobSha)
	tmpPath := filepath.Join(dir, "packages", "cached.tmp")
	if err := os.WriteFile(tmpPath, []byte("not a zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.BeginImport(ctx, db.Import{Id: pkgId, Owner: "", SessionId: "local", Name: "Cached", AppId: -1, Total: 9}); err != nil {
		t.Fatal(err)
	}
	if err := store.PublishImport(ctx, pkgId, "", -1, tmpPath, ipa.Metadata{Bundle: "com.example.cached", Version: "12", Name: "Cached App"}, 9, "", blobSha); err != nil {
		t.Fatal(err)
	}

	seeded := ipa.Details{
		Metadata: ipa.Metadata{
			Bundle:  "com.example.cached",
			Version: "12",
			Name:    "Cached App",
		},
		Platforms: []string{"iPhoneOS"},
		CodeSign: ipa.CodeSignDetails{
			Status:        ipa.CodeSignAppleAppStore,
			CertExpiresAt: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
			CertExpired:   false,
		},
		Sinfs: []ipa.SinfDetails{{
			Path: "Payload/App.app/SC_Info/App.sinf",
			Raw:  []byte{1, 2, 3},
		}},
		NeedsZipNormalization: false,
	}

	// Partial verification (verifyFull=false) must never be stored as verified.
	svc.SaveInspection(ctx, pkgId, blobPath, seeded, ipa.FairPlayVerifyVerified, false)
	partial, err := svc.InspectPackage(ctx, pkgId, blobSha, blobPath)
	if err != nil {
		t.Fatalf("InspectPackage partial hit: %v", err)
	}
	if partial.VerifyFull || partial.Verify != ipa.FairPlayVerifyNone {
		t.Fatalf("expected partial verification suppressed, got verify=%q full=%v", partial.Verify, partial.VerifyFull)
	}

	// Full verification stays cached in memory and refreshes expiry flags.
	svc.SaveInspection(ctx, pkgId, blobPath, seeded, ipa.FairPlayVerifyVerified, true)

	got, err := svc.InspectPackage(ctx, pkgId, blobSha, blobPath)
	if err != nil {
		t.Fatalf("InspectPackage memory hit: %v", err)
	}
	if !got.VerifyFull || got.Verify != ipa.FairPlayVerifyVerified || got.Details.Metadata.Bundle != "com.example.cached" || !got.Details.CodeSign.CertExpired {
		t.Fatalf("unexpected memory-cached details: %+v", got)
	}

	// Mutating returned slices must not corrupt the cached entry.
	got.Details.Platforms[0] = "mutated"
	got.Details.Sinfs[0].Raw[0] = 99
	gotAgain, err := svc.InspectPackage(ctx, pkgId, blobSha, blobPath)
	if err != nil {
		t.Fatalf("InspectPackage after caller mutation: %v", err)
	}
	if gotAgain.Details.Platforms[0] != "iPhoneOS" || gotAgain.Details.Sinfs[0].Raw[0] != 1 {
		t.Fatalf("caller mutation leaked into cache: %+v", gotAgain.Details)
	}

	// Partial update with matching file metadata must not downgrade a verified entry.
	svc.SaveInspection(ctx, pkgId, blobPath, seeded, ipa.FairPlayVerifyNone, false)
	afterPartial, err := svc.InspectPackage(ctx, pkgId, blobSha, blobPath)
	if err != nil || !afterPartial.VerifyFull || afterPartial.Verify != ipa.FairPlayVerifyVerified {
		t.Fatalf("expected memory cache to preserve verified status, got err=%v bi=%+v", err, afterPartial)
	}

	// Cold restart: a brand-new Service sharing the same SQLite DB must serve from SQLite without reading the ZIP.
	svc2 := New(store, nil, func(string, error) {}, false)
	coldHit, err := svc2.InspectPackage(ctx, pkgId, blobSha, blobPath)
	if err != nil {
		t.Fatalf("cold restart InspectPackage failed: %v", err)
	}
	if !coldHit.VerifyFull || coldHit.Verify != ipa.FairPlayVerifyVerified || coldHit.Details.Metadata.Bundle != "com.example.cached" || !coldHit.Details.CodeSign.CertExpired {
		t.Fatalf("unexpected cold SQLite hit: %+v", coldHit)
	}
	// Fallback lookup by blobSha256 when packageId is empty also hits SQLite.
	blobHit, err := svc2.InspectPackage(ctx, "", blobSha, blobPath)
	if err != nil || blobHit.Details.Metadata.Bundle != "com.example.cached" {
		t.Fatalf("expected blob fallback SQLite hit, got err=%v bi=%+v", err, blobHit)
	}
	// PackageNeedsNormalization hits SQLite without opening the ZIP.
	needsNorm, err := svc2.PackageNeedsNormalization(ctx, pkgId, blobSha, blobPath)
	if err != nil || needsNorm {
		t.Fatalf("PackageNeedsNormalization = (%v, %v), want (false, nil)", needsNorm, err)
	}

	// Rewriting the file in place (changing size and/or mtime) must miss both RAM and SQLite caches.
	if err := os.WriteFile(blobPath, []byte("still not a zip, changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := svc2.InspectPackage(ctx, pkgId, blobSha, blobPath); err == nil {
		t.Fatal("expected cache miss error after in-place file modification")
	}

	// Changing only mtime must also miss both RAM and SQLite caches.
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(blobPath, future, future); err != nil {
		t.Fatal(err)
	}
	svc2.SaveInspection(ctx, pkgId, blobPath, seeded, ipa.FairPlayVerifyVerified, true)
	past := time.Now().Add(-time.Minute)
	if err := os.Chtimes(blobPath, past, past); err != nil {
		t.Fatal(err)
	}
	if _, err := svc2.InspectPackage(ctx, pkgId, blobSha, blobPath); err == nil {
		t.Fatal("expected cache miss error after mtime change")
	}

	// Also verify the store dir helper stays unused/clean.
	_ = dir
}

func TestInspectCacheEvictsAtCapacity(t *testing.T) {
	var cache inspectCacheStore
	for i := range inspectCacheMaxEntries + 10 {
		key := fmt.Sprintf("/tmp/pkg-%d.ipa", i)
		cache.set(key, cachedInspection{fileSize: int64(i)})
	}
	if got := cache.len(); got != inspectCacheMaxEntries {
		t.Fatalf("cache.len() = %d, want %d", got, inspectCacheMaxEntries)
	}
}

func TestApplyRepackToDetailsMovesExistingManifestToTail(t *testing.T) {
	d := ipa.Details{
		PortableManifest:       ipa.PortableValid,
		PortableManifestAtTail: false,
		NeedsZipNormalization:  true,
	}
	updated := applyRepackToDetails(d, ipa.RepackOptions{NormalizeZip: true})
	if !updated.PortableManifestAtTail || updated.NeedsZipNormalization {
		t.Fatalf("unexpected details after NormalizeZip repack: %+v", updated)
	}
}

func TestServiceDeleteEvictsInspectCacheAndCascadesSqlite(t *testing.T) {
	ctx := context.Background()
	_, store, svc := openTestLibrary(t)

	pkgId := db.NewId()
	blobSha := strings.Repeat("c", 64)
	blobPath := store.BlobPath(blobSha)
	tmpPath := filepath.Join(filepath.Dir(blobPath), "upload.tmp")
	if err := os.WriteFile(tmpPath, []byte("ipa"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureLocalSession(ctx, "csrf"); err != nil {
		t.Fatal(err)
	}
	if err := store.BeginImport(ctx, db.Import{Id: pkgId, Owner: "", SessionId: "local", Name: "Demo", AppId: -1, Total: 3}); err != nil {
		t.Fatal(err)
	}
	if err := store.PublishImport(ctx, pkgId, "", -1, tmpPath, ipa.Metadata{Bundle: "com.example.del", Version: "1", Name: "Demo"}, 3, "", blobSha); err != nil {
		t.Fatal(err)
	}
	svc.SaveInspection(ctx, pkgId, blobPath, ipa.Details{Metadata: ipa.Metadata{Bundle: "com.example.del"}}, ipa.FairPlayVerifyNone, false)
	if _, ok := svc.inspectCache.get(blobPath); !ok {
		t.Fatal("expected cached entry before delete")
	}
	if err := svc.Delete(ctx, db.Scope{}, db.Scope{}, wire.Selection{Ids: []string{pkgId}}, false); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := svc.inspectCache.get(blobPath); ok {
		t.Fatal("expected cached entry evicted from memory on Delete")
	}
	if _, ok, err := store.LoadPackageInspection(ctx, pkgId, ""); err != nil || ok {
		t.Fatalf("expected SQLite inspection cascaded on Delete, got ok=%v err=%v", ok, err)
	}
}

func TestIshModeImportUnbindAndNormalizeSkipSha256(t *testing.T) {
	ctx := context.Background()
	_, store, svc := openTestLibrary(t)
	svc.SetIsh(true)
	if err := store.EnsureLocalSession(ctx, "csrf"); err != nil {
		t.Fatal(err)
	}

	// 1. Import stores at packages/<id>.ipa with empty blob_sha256.
	raw := makeMinimalUnnormalizedIpa(t, "com.example.ish", "1.0", true)
	importId := db.NewId()
	upload, err := svc.BeginUpload(ctx, func() {}, importId, "", "local", "ish.ipa", int64(len(raw)))
	if err != nil {
		t.Fatalf("BeginUpload: %v", err)
	}
	if _, err := upload.Write(raw); err != nil {
		t.Fatalf("upload.Write: %v", err)
	}
	if err := upload.Publish(ctx); err != nil {
		upload.Close(ctx, err)
		t.Fatalf("upload.Publish: %v", err)
	}
	upload.Close(ctx, nil)

	row, err := store.PackageDetailRecord(ctx, db.Scope{}, importId)
	if err != nil {
		t.Fatalf("PackageDetailRecord: %v", err)
	}
	if row.BlobSha256 != "" {
		t.Fatalf("expected empty BlobSha256 in iSH mode, got %q", row.BlobSha256)
	}
	pkgPath := store.PackagePath(importId)
	if _, err := os.Stat(pkgPath); err != nil {
		t.Fatalf("expected package file at %s: %v", pkgPath, err)
	}

	// 2. Unbind (metadata clean) atomically replaces packages/<id>.ipa without deleting it.
	if _, err := svc.Unbind(ctx, db.Scope{}, false, importId, DetailsAuth{}); err != nil {
		t.Fatalf("Unbind: %v", err)
	}
	row, err = store.PackageDetailRecord(ctx, db.Scope{}, importId)
	if err != nil {
		t.Fatalf("PackageDetailRecord after Unbind: %v", err)
	}
	if row.BlobSha256 != "" {
		t.Fatalf("expected empty BlobSha256 after Unbind in iSH mode, got %q", row.BlobSha256)
	}
	if _, err := os.Stat(pkgPath); err != nil {
		t.Fatalf("expected package file at %s after Unbind: %v", pkgPath, err)
	}
	det, err := ipa.InspectDetails(pkgPath)
	if err != nil {
		t.Fatalf("InspectDetails after Unbind: %v", err)
	}
	if det.MetadataPrivacy != ipa.MetadataCatalog {
		t.Fatalf("expected cleaned metadata privacy %q, got %q", ipa.MetadataCatalog, det.MetadataPrivacy)
	}

	// 3. EnsureNormalized on an unnormalized legacy package/<id>.ipa replaces it in place under empty blob_sha256.
	normId := db.NewId()
	rawUnnorm := makeMinimalUnnormalizedIpa(t, "com.example.norm", "1.0", false)
	tmpNorm := filepath.Join(store.Directory(), "packages", normId+".tmp")
	if err := os.WriteFile(tmpNorm, rawUnnorm, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.BeginImport(ctx, db.Import{Id: normId, Owner: "", SessionId: "local", Name: "Norm", AppId: -2, Total: int64(len(rawUnnorm))}); err != nil {
		t.Fatal(err)
	}
	if err := store.PublishImport(ctx, normId, "", -2, tmpNorm, ipa.Metadata{Bundle: "com.example.norm", Version: "1.0", Name: "Norm"}, int64(len(rawUnnorm)), "", ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureNormalized(ctx, db.Scope{}, wire.Selection{Ids: []string{normId}}); err != nil {
		t.Fatalf("EnsureNormalized: %v", err)
	}
	normPath := store.PackagePath(normId)
	if needs, err := ipa.NeedsZipNormalization(normPath); err != nil || needs {
		t.Fatalf("expected normalized after EnsureNormalized, got (%v, %v)", needs, err)
	}
	normRow, err := store.PackageDetailRecord(ctx, db.Scope{}, normId)
	if err != nil || normRow.BlobSha256 != "" {
		t.Fatalf("expected empty BlobSha256 after EnsureNormalized in iSH mode, got row=%+v err=%v", normRow, err)
	}
}

func TestTvosMetadataNormalizationCacheAndApplyRepack(t *testing.T) {
	ctx := context.Background()
	dir, store, svc := openTestLibrary(t)
	if err := store.EnsureLocalSession(ctx, "csrf"); err != nil {
		t.Fatal(err)
	}

	// Build a normalized tvOS IPA containing softwareSupportedDeviceIds.
	pkgId := db.NewId()
	pkgPath := filepath.Join(dir, "packages", pkgId+".ipa")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	info := `<plist><dict><key>CFBundleIdentifier</key><string>com.example.tvcache</string><key>CFBundleVersion</key><string>1</string><key>CFBundleExecutable</key><string>App</string><key>CFBundleSupportedPlatforms</key><array><string>AppleTVOS</string></array><key>UIDeviceFamily</key><array><integer>3</integer></array></dict></plist>`
	for _, e := range []struct {
		name string
		body []byte
	}{
		{"Payload/App.app/Info.plist", []byte(info)},
		{"Payload/App.app/App", func() []byte {
			m := make([]byte, 32)
			m[0], m[1], m[2], m[3] = 0xcf, 0xfa, 0xed, 0xfe
			m[4], m[5], m[6], m[7] = 0x0c, 0x00, 0x00, 0x01
			m[12] = 2
			return m
		}()},
		{"iTunesMetadata.plist", []byte(`<plist><dict><key>itemId</key><integer>1</integer><key>softwareSupportedDeviceIds</key><array><integer>9</integer><integer>13</integer></array></dict></plist>`)},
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
	if err := os.WriteFile(pkgPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// Cold miss detects tvOS softwareSupportedDeviceIds directly from disk.
	if needs, err := svc.PackageNeedsNormalization(ctx, pkgId, "", pkgPath); err != nil || !needs {
		t.Fatalf("cold PackageNeedsNormalization = (%v, %v), want (true, nil)", needs, err)
	}

	// Warm cache hit returns true based on NeedsTvosMetadataFix even when NeedsZipNormalization is false.
	d := ipa.Details{NeedsZipNormalization: false, NeedsTvosMetadataFix: true}
	svc.SaveInspection(ctx, pkgId, pkgPath, d, ipa.FairPlayVerifyNone, false)
	if needs, err := svc.PackageNeedsNormalization(ctx, pkgId, "", pkgPath); err != nil || !needs {
		t.Fatalf("cached PackageNeedsNormalization = (%v, %v), want (true, nil)", needs, err)
	}

	// applyRepackToDetails clears NeedsTvosMetadataFix only when NormalizeZip is set.
	if kept := applyRepackToDetails(d, ipa.RepackOptions{CleanMetadata: true}); !kept.NeedsTvosMetadataFix {
		t.Fatal("expected NeedsTvosMetadataFix preserved when NormalizeZip is false")
	}
	if cleared := applyRepackToDetails(d, ipa.RepackOptions{NormalizeZip: true}); cleared.NeedsZipNormalization || cleared.NeedsTvosMetadataFix {
		t.Fatalf("expected normalization flags cleared when NormalizeZip is true, got %+v", cleared)
	}
}
