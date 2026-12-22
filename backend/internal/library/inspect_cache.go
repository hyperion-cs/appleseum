package library

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"time"

	"github.com/hyperion-cs/appleseum/applekit/ipa"

	"appleseum/backend/internal/db"
)

const (
	inspectCacheMaxEntries = 128
)

// BlobInspection is the cached inspection result for one IPA package file on disk.
type BlobInspection struct {
	Details    ipa.Details
	Verify     ipa.FairPlayVerifyStatus
	VerifyFull bool
}

type cachedInspection struct {
	details    ipa.Details
	verify     ipa.FairPlayVerifyStatus
	verifyFull bool
	fileSize   int64
	mtimeNs    int64
}

type inspectCacheStore struct {
	mu      sync.Mutex
	entries map[string]cachedInspection
}

func (c *inspectCacheStore) get(path string) (cachedInspection, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[path]
	if !ok {
		return cachedInspection{}, false
	}
	entry.details = entry.details.Clone()
	return entry, true
}

func (c *inspectCacheStore) set(path string, entry cachedInspection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]cachedInspection)
	}
	entry.details = entry.details.Clone()
	if prev, ok := c.entries[path]; ok {
		if !entry.verifyFull && prev.verifyFull && prev.fileSize == entry.fileSize && prev.mtimeNs == entry.mtimeNs {
			entry.verify = prev.verify
			entry.verifyFull = true
		}
		c.entries[path] = entry
		return
	}
	if len(c.entries) >= inspectCacheMaxEntries {
		for k := range c.entries {
			delete(c.entries, k)
			break
		}
	}
	c.entries[path] = entry
}

func (c *inspectCacheStore) delete(path string) {
	c.mu.Lock()
	delete(c.entries, path)
	c.mu.Unlock()
}

func (c *inspectCacheStore) len() int {
	c.mu.Lock()
	n := len(c.entries)
	c.mu.Unlock()
	return n
}

func statRegularFile(path string) (size, mtimeNs int64, ok bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return 0, 0, false
	}
	return info.Size(), info.ModTime().UnixNano(), true
}

// InspectPackage returns cached inspection metadata for path from RAM or SQLite when matching
// the file's current size and mtime, recomputing time-dependent expiry flags against now.
// On a miss it runs ipa.InspectDetails(path), persists a deep clone without probe buffers,
// and returns the live inspected Details so callers can reuse its mainProbe.
func (s *Service) InspectPackage(ctx context.Context, packageId, blobSha256, path string) (BlobInspection, error) {
	if cached, ok := s.loadCachedInspection(ctx, packageId, blobSha256, path); ok {
		cached.details.RefreshExpiry(time.Now())
		return BlobInspection{
			Details:    cached.details,
			Verify:     cached.verify,
			VerifyFull: cached.verifyFull,
		}, nil
	}
	inspected, err := ipa.InspectDetails(path)
	if err != nil {
		return BlobInspection{}, err
	}
	s.SaveInspection(ctx, packageId, path, inspected, ipa.FairPlayVerifyNone, false)
	return BlobInspection{
		Details:    inspected,
		Verify:     ipa.FairPlayVerifyNone,
		VerifyFull: false,
	}, nil
}

// SaveInspection stores inspected details in the RAM cache and SQLite, tagged with path's
// current size and mtime so replacements invalidate stale entries automatically.
// Portable FairPlay verification status is stored only when verifyFull is true and never
// downgrades an already-verified entry matching the same file metadata.
func (s *Service) SaveInspection(ctx context.Context, packageId, path string, d ipa.Details, verify ipa.FairPlayVerifyStatus, verifyFull bool) {
	fileSize, mtimeNs, ok := statRegularFile(path)
	if !ok {
		return
	}
	if !verifyFull {
		verify = ipa.FairPlayVerifyNone
	}
	s.inspectCache.set(path, cachedInspection{
		details:    d,
		verify:     verify,
		verifyFull: verifyFull,
		fileSize:   fileSize,
		mtimeNs:    mtimeNs,
	})
	if s.db == nil || packageId == "" {
		return
	}
	encoded, err := json.Marshal(d.Clone())
	if err != nil {
		return
	}
	_ = s.db.SavePackageInspection(context.WithoutCancel(ctx), packageId, db.StoredInspection{
		FileSize:     fileSize,
		MtimeNs:      mtimeNs,
		VerifyStatus: string(verify),
		VerifyFull:   verifyFull,
		DetailsJson:  string(encoded),
	})
}

func (s *Service) evictInspectCache(paths ...string) {
	for _, p := range paths {
		if p != "" {
			s.inspectCache.delete(p)
		}
	}
}

// PackageNeedsNormalization reports whether the archive requires ZIP header normalization
// or tvOS softwareSupportedDeviceIds removal, consulting the RAM and SQLite inspection caches
// before opening the ZIP on disk.
func (s *Service) PackageNeedsNormalization(ctx context.Context, packageId, blobSha256, path string) (bool, error) {
	if cached, ok := s.loadCachedInspection(ctx, packageId, blobSha256, path); ok {
		return cached.details.NeedsZipNormalization || cached.details.NeedsTvosMetadataFix, nil
	}
	return ipa.NeedsPackageNormalization(path)
}

func (s *Service) loadCachedInspection(ctx context.Context, packageId, blobSha256, path string) (cachedInspection, bool) {
	fileSize, mtimeNs, ok := statRegularFile(path)
	if !ok {
		return cachedInspection{}, false
	}
	if entry, found := s.inspectCache.get(path); found && entry.fileSize == fileSize && entry.mtimeNs == mtimeNs {
		return entry, true
	}
	if s.db == nil || (packageId == "" && !db.ValidBlobSha256(blobSha256)) {
		return cachedInspection{}, false
	}
	stored, found, err := s.db.LoadPackageInspection(ctx, packageId, blobSha256)
	if err != nil || !found || stored.FileSize != fileSize || stored.MtimeNs != mtimeNs {
		return cachedInspection{}, false
	}
	var details ipa.Details
	if err := json.Unmarshal([]byte(stored.DetailsJson), &details); err != nil {
		return cachedInspection{}, false
	}
	entry := cachedInspection{
		details:    details,
		verify:     ipa.FairPlayVerifyStatus(stored.VerifyStatus),
		verifyFull: stored.VerifyFull,
		fileSize:   stored.FileSize,
		mtimeNs:    stored.MtimeNs,
	}
	s.inspectCache.set(path, entry)
	return entry, true
}

func applyRepackToDetails(d ipa.Details, opts ipa.RepackOptions) ipa.Details {
	if opts.CleanMetadata && d.MetadataPrivacy == ipa.MetadataAccount {
		d.MetadataPrivacy = ipa.MetadataCatalog
	}
	if opts.RemoveSinfs {
		d.Sinfs = nil
	}
	if opts.RemovePortable {
		d.PortableManifest = ipa.PortableAbsent
		d.PortableManifestAtTail = false
		d.PortableRecipeCount = 0
	} else if len(opts.PortableManifest) > 0 {
		d.PortableManifest = ipa.PortableValid
		d.PortableManifestAtTail = true
		if count, ok := ipa.ValidatePortableManifest(opts.PortableManifest); ok {
			d.PortableRecipeCount = count
		}
	} else if d.PortableManifest == ipa.PortableValid {
		// planRepack always re-appends an existing portable manifest as the tail entry on rewrite.
		d.PortableManifestAtTail = true
	}
	if opts.NormalizeZip {
		d.NeedsZipNormalization = false
		d.NeedsTvosMetadataFix = false
	}
	switch {
	case d.MetadataPrivacy == ipa.MetadataAccount:
		d.Privacy = ipa.FilePrivacyAccountData
	case len(d.Sinfs) > 0:
		d.Privacy = ipa.FilePrivacySinfTraces
	default:
		d.Privacy = ipa.FilePrivacyClean
		d.AccountHint = ""
	}
	return d
}
