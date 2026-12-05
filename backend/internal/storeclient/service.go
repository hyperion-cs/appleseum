// Package storeclient fetches published appleseum-store indexes, caches icons, and downloads store IPAs.
package storeclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"appleseum/backend/internal/db"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/library"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/storeindex"
	"appleseum/backend/internal/wire"
)

const (
	defStoreIndexUrl     = "https://github.com/hyperion-cs/appleseum-store/releases/latest/download/index.zip"
	storesCacheDirName   = "stores"
	indexCacheFilename   = "index.yaml"
	metaCacheFilename    = "meta.json"
	iconsCacheDirName    = "icons"
	storeUserAgent       = "Appleseum-StoreClient"
	maxRedirects         = 10
	maxIndexZipBytes     = 16_777_216
	maxIconsZipBytes     = 67_108_864
	syncMetaTimeout      = 30 * time.Second
	syncTtl              = 15 * time.Minute
)

var errHttpNotFound = errors.New("storeclient: http 404")

// StoreConfig describes one configured appleseum-store repository source.
type StoreConfig struct {
	Id          string
	Name        string
	Description string
	Homepage    string
	IndexUrl    string
}

// Config configures the store client and background downloader.
type Config struct {
	DataDir    string
	Stores     []StoreConfig
	HttpClient *http.Client
	Now        func() time.Time
	Report     func(string, error)
}

type storeMetaCache struct {
	ReleaseId   string `json:"releaseId"`
	SyncedAt    string `json:"syncedAt"`
	IconsSha256 string `json:"iconsSha256"`
}

type storeEntry struct {
	cfg             StoreConfig
	dir             string
	mu              sync.RWMutex
	syncMu          sync.Mutex
	index           *storeindex.Index
	tagById         map[string]storeindex.Tag
	meta            storeMetaCache
	syncedAt        time.Time
	syncing         bool
	bgSyncScheduled bool
	lastErr         fault.Code
}

// Service manages cached store indexes, icons, and the store download worker pool.
type Service struct {
	db     *db.Db
	lib    *library.Service
	http   *http.Client
	now    func() time.Time
	report func(string, error)

	defStoreId string
	order      []string
	stores     map[string]*storeEntry

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	wake   chan struct{}
}

// New initializes the store client from disk cache and starts its download workers.
func New(ctx context.Context, cfg Config, s *db.Db, lib *library.Service) (*Service, error) {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	report := cfg.Report
	if report == nil {
		report = func(string, error) {}
	}
	sources := cfg.Stores
	if len(sources) == 0 {
		sources = []StoreConfig{{
			Id:          storeindex.DefStoreId,
			Name:        storeindex.DefStoreName,
			Description: storeindex.DefStoreDescription,
			Homepage:    storeindex.DefStoreHomepage,
			IndexUrl:    defStoreIndexUrl,
		}}
	}
	svcCtx, cancel := context.WithCancel(ctx)
	svc := &Service{
		db:     s,
		lib:    lib,
		http:   buildHttpClient(cfg.HttpClient),
		now:    now,
		report: report,
		stores: make(map[string]*storeEntry, len(sources)),
		ctx:    svcCtx,
		cancel: cancel,
		wake:   make(chan struct{}, 1),
	}
	for i, src := range sources {
		if !wire.ValidStoreId(src.Id) || src.IndexUrl == "" {
			cancel()
			return nil, fmt.Errorf("storeclient: invalid store source %q", src.Id)
		}
		if _, dup := svc.stores[src.Id]; dup {
			continue
		}
		owner, repo, _ := strings.Cut(src.Id, "/")
		dir := filepath.Join(cfg.DataDir, storesCacheDirName, owner+"__"+repo)
		if err := os.MkdirAll(filepath.Join(dir, iconsCacheDirName), 0o700); err != nil {
			cancel()
			return nil, err
		}
		entry := &storeEntry{cfg: src, dir: dir}
		entry.loadFromDisk(report)
		svc.stores[src.Id] = entry
		svc.order = append(svc.order, src.Id)
		if i == 0 {
			svc.defStoreId = src.Id
		}
	}
	for range library.AccountTransfers {
		svc.wg.Go(svc.work)
	}
	if queued, err := s.HasQueuedStoreDownloads(svcCtx); err == nil && queued {
		svc.Wake()
	}
	return svc, nil
}

// Close stops background store workers and waits for active transfers to finish.
func (s *Service) Close() {
	s.cancel()
	s.wg.Wait()
}

// Wake notifies the store download workers that queued tasks are ready.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func buildHttpClient(base *http.Client) *http.Client {
	var transport http.RoundTripper
	if base != nil && base.Transport != nil {
		transport = base.Transport
	}
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects")
			}
			scheme := strings.ToLower(req.URL.Scheme)
			if scheme != "http" && scheme != "https" {
				return errors.New("unsupported redirect scheme")
			}
			crossOrigin := len(via) > 0 && (!strings.EqualFold(req.URL.Scheme, via[0].URL.Scheme) || !strings.EqualFold(req.URL.Host, via[0].URL.Host))
			rawlog.Log("store redirect hops=%d host=%s cross_origin=%t", len(via), req.URL.Host, crossOrigin)
			if crossOrigin {
				req.Header.Del("Authorization")
				req.Header.Del("Cookie")
			}
			return nil
		},
	}
}

func (e *storeEntry) loadFromDisk(report func(string, error)) {
	var meta storeMetaCache
	var syncedAt time.Time
	metaRaw, err := os.ReadFile(filepath.Join(e.dir, metaCacheFilename))
	if err == nil {
		if jsonErr := json.Unmarshal(metaRaw, &meta); jsonErr != nil {
			report("store_cache_meta", jsonErr)
		} else if meta.SyncedAt != "" {
			if parsed, parseErr := time.Parse(time.RFC3339, meta.SyncedAt); parseErr != nil {
				report("store_cache_meta_time", parseErr)
			} else {
				syncedAt = parsed
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		report("store_cache_meta_read", err)
	}
	indexRaw, err := os.ReadFile(filepath.Join(e.dir, indexCacheFilename))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			report("store_cache_index_read", err)
		}
		e.mu.Lock()
		e.meta = meta
		e.syncedAt = syncedAt
		e.mu.Unlock()
		return
	}
	idx, err := storeindex.DecodeYaml(indexRaw)
	if err != nil {
		report("store_cache_index_decode", err)
		return
	}
	e.setIndex(&idx, meta, syncedAt, "")
}

func (e *storeEntry) setIndex(idx *storeindex.Index, meta storeMetaCache, syncedAt time.Time, lastErr fault.Code) {
	tags := make(map[string]storeindex.Tag, len(idx.Tags))
	for _, tag := range idx.Tags {
		tags[tag.Id] = tag
	}
	e.mu.Lock()
	e.index = idx
	e.tagById = tags
	e.meta = meta
	e.syncedAt = syncedAt
	e.lastErr = lastErr
	e.mu.Unlock()
}

func (e *storeEntry) snapshot() (*storeindex.Index, map[string]storeindex.Tag, wire.StoreSourceInfo) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	info := wire.StoreSourceInfo{
		Id:          e.cfg.Id,
		Name:        e.cfg.Name,
		Description: e.cfg.Description,
		Homepage:    e.cfg.Homepage,
		ReleaseId:   e.meta.ReleaseId,
		SyncedAt:    e.meta.SyncedAt,
		Syncing:     e.syncing,
		Error:       e.lastErr,
	}
	if e.index != nil {
		if e.index.Store.Name != "" {
			info.Name = e.index.Store.Name
		}
		if e.index.Store.Description != "" {
			info.Description = e.index.Store.Description
		}
		if e.index.Store.Homepage != "" {
			info.Homepage = e.index.Store.Homepage
		}
		if e.index.ReleaseId != "" {
			info.ReleaseId = e.index.ReleaseId
		}
		info.AppCount = len(e.index.Apps)
	}
	return e.index, e.tagById, info
}

func (s *Service) resolveEntry(storeId string) (*storeEntry, error) {
	if storeId == "" {
		storeId = s.defStoreId
	}
	entry, ok := s.stores[storeId]
	if !ok {
		return nil, fault.NotFound
	}
	return entry, nil
}

// EnsureSynced makes sure the store index is loaded, syncing from upstream if absent or stale.
func (s *Service) EnsureSynced(ctx context.Context, storeId string) (*storeindex.Index, map[string]storeindex.Tag, error) {
	entry, err := s.resolveEntry(storeId)
	if err != nil {
		return nil, nil, err
	}
	entry.mu.Lock()
	idx := entry.index
	tags := entry.tagById
	stale := idx == nil || entry.syncedAt.IsZero() || s.now().Sub(entry.syncedAt) >= syncTtl
	shouldBgSync := idx != nil && stale && !entry.syncing && !entry.bgSyncScheduled
	if shouldBgSync {
		entry.bgSyncScheduled = true
	}
	entry.mu.Unlock()

	if idx != nil && !stale {
		return idx, tags, nil
	}
	if idx != nil && stale {
		// Serve the cached index immediately while refreshing in the background.
		if shouldBgSync {
			s.wg.Go(func() {
				defer func() {
					entry.mu.Lock()
					entry.bgSyncScheduled = false
					entry.mu.Unlock()
				}()
				bgCtx, cancel := context.WithTimeout(s.ctx, syncMetaTimeout*2)
				defer cancel()
				_ = s.syncEntry(bgCtx, entry, false)
			})
		}
		return idx, tags, nil
	}
	if err := s.syncEntry(ctx, entry, false); err != nil {
		return nil, nil, err
	}
	idx, tags, _ = entry.snapshot()
	if idx == nil {
		return nil, nil, fault.StoreUnavailable
	}
	return idx, tags, nil
}

// Refresh forces an immediate index and icons sync for storeId.
func (s *Service) Refresh(ctx context.Context, storeId string) (wire.StoreSourceInfo, error) {
	entry, err := s.resolveEntry(storeId)
	if err != nil {
		return wire.StoreSourceInfo{}, err
	}
	if err := s.syncEntry(ctx, entry, true); err != nil {
		return wire.StoreSourceInfo{}, err
	}
	_, _, info := entry.snapshot()
	return info, nil
}

func (s *Service) syncEntry(ctx context.Context, entry *storeEntry, force bool) error {
	entry.syncMu.Lock()
	defer entry.syncMu.Unlock()

	entry.mu.RLock()
	hasIndex := entry.index != nil
	fresh := hasIndex && !entry.syncedAt.IsZero() && s.now().Sub(entry.syncedAt) < syncTtl
	prevMeta := entry.meta
	entry.mu.RUnlock()
	if !force && fresh {
		return nil
	}

	entry.mu.Lock()
	entry.syncing = true
	entry.mu.Unlock()
	defer func() {
		entry.mu.Lock()
		entry.syncing = false
		entry.mu.Unlock()
	}()

	idx, err := s.fetchIndex(ctx, entry.cfg.IndexUrl)
	if err != nil {
		if errors.Is(err, errHttpNotFound) {
			_ = os.Remove(filepath.Join(entry.dir, indexCacheFilename))
			if pruneErr := pruneIconsDir(filepath.Join(entry.dir, iconsCacheDirName), nil); pruneErr != nil && !errors.Is(pruneErr, os.ErrNotExist) {
				s.report("store_sync_prune_icons", pruneErr)
			}
			emptyIdx := storeindex.Index{
				Version: storeindex.FormatVersion,
				Store: storeindex.StoreMeta{
					Id:          entry.cfg.Id,
					Name:        entry.cfg.Name,
					Description: entry.cfg.Description,
					Homepage:    entry.cfg.Homepage,
				},
				Apps: []storeindex.App{},
			}
			nowUtc := s.now().UTC()
			nextMeta := storeMetaCache{
				SyncedAt: nowUtc.Format(time.RFC3339),
			}
			if metaBytes, metaErr := json.Marshal(nextMeta); metaErr == nil {
				if writeErr := writeFileAtomic(filepath.Join(entry.dir, metaCacheFilename), metaBytes); writeErr != nil {
					s.report("store_sync_write_meta", writeErr)
				}
			}
			entry.setIndex(&emptyIdx, nextMeta, nowUtc, "")
			return nil
		}
		entry.mu.Lock()
		entry.lastErr = fault.StoreUnavailable
		entry.mu.Unlock()
		s.report("store_sync_index", err)
		return fault.StoreUnavailable
	}

	iconsSha := prevMeta.IconsSha256
	if idx.Icons != nil && idx.Icons.Path != "" {
		needIcons := idx.Icons.Sha256 != prevMeta.IconsSha256 || !iconsPresent(entry.dir, idx)
		if needIcons {
			iconsUrl := strings.TrimRight(idx.Store.FilesUrl, "/") + "/" + strings.TrimLeft(idx.Icons.Path, "/")
			if err := s.fetchAndInstallIcons(ctx, entry.dir, iconsUrl, idx.Icons.Sha256); err != nil {
				entry.mu.Lock()
				entry.lastErr = fault.StoreUnavailable
				entry.mu.Unlock()
				s.report("store_sync_icons", err)
				return fault.StoreUnavailable
			}
			iconsSha = idx.Icons.Sha256
		}
	} else {
		iconsSha = ""
		if err := pruneIconsDir(filepath.Join(entry.dir, iconsCacheDirName), nil); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.report("store_sync_prune_icons", err)
		}
	}

	failCache := func(op string, err error) error {
		code := fault.Of(err)
		entry.mu.Lock()
		entry.lastErr = code
		entry.mu.Unlock()
		s.report(op, err)
		return err
	}

	yamlBytes, err := storeindex.EncodeYaml(idx)
	if err != nil {
		return failCache("store_sync_encode_index", err)
	}
	nowUtc := s.now().UTC()
	nextMeta := storeMetaCache{
		ReleaseId:   idx.ReleaseId,
		SyncedAt:    nowUtc.Format(time.RFC3339),
		IconsSha256: iconsSha,
	}
	if err := writeFileAtomic(filepath.Join(entry.dir, indexCacheFilename), yamlBytes); err != nil {
		return failCache("store_sync_write_index", err)
	}
	metaBytes, err := json.Marshal(nextMeta)
	if err != nil {
		return failCache("store_sync_encode_meta", err)
	}
	if err := writeFileAtomic(filepath.Join(entry.dir, metaCacheFilename), metaBytes); err != nil {
		return failCache("store_sync_write_meta", err)
	}

	entry.setIndex(&idx, nextMeta, nowUtc, "")
	return nil
}

func (s *Service) fetchIndex(ctx context.Context, rawUrl string) (storeindex.Index, error) {
	raw, err := s.fetchBytes(ctx, rawUrl, maxIndexZipBytes)
	if err != nil {
		return storeindex.Index{}, err
	}
	return storeindex.ReadIndexZip(raw)
}

func (s *Service) fetchAndInstallIcons(ctx context.Context, storeDir, rawUrl, expectedSha256 string) error {
	raw, err := s.fetchBytes(ctx, rawUrl, maxIconsZipBytes)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), expectedSha256) {
		return fmt.Errorf("storeclient: icons.zip sha256 mismatch")
	}
	icons, err := storeindex.ReadIconsZip(raw)
	if err != nil {
		return err
	}
	iconsDir := filepath.Join(storeDir, iconsCacheDirName)
	for name, data := range icons {
		if err := writeFileAtomic(filepath.Join(iconsDir, name), data); err != nil {
			return err
		}
	}
	return pruneIconsDir(iconsDir, icons)
}

func (s *Service) fetchBytes(ctx context.Context, rawUrl string, limit int64) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, syncMetaTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawUrl, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", storeUserAgent)
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("storeclient: GET %s returned %d: %w", rawUrl, resp.StatusCode, errHttpNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("storeclient: GET %s returned %d", rawUrl, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("storeclient: response exceeds limit %d", limit)
	}
	return raw, nil
}

func iconsPresent(storeDir string, idx storeindex.Index) bool {
	iconsDir := filepath.Join(storeDir, iconsCacheDirName)
	for _, name := range storeindex.ReferencedIcons(idx) {
		if info, err := os.Stat(filepath.Join(iconsDir, name)); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

func pruneIconsDir(iconsDir string, keep map[string][]byte) error {
	entries, err := os.ReadDir(iconsDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if keep == nil || keep[entry.Name()] == nil {
			if err := os.Remove(filepath.Join(iconsDir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) {
		return nil
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
