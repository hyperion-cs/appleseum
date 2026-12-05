package storeclient

import (
	"cmp"
	"context"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"appleseum/backend/internal/db"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/library"
	"appleseum/backend/internal/paging"
	"appleseum/backend/internal/storeindex"
	"appleseum/backend/internal/wire"
	"github.com/hyperion-cs/appleseum/applekit/ipa"
)

const (
	maxCursorTextLength = 4_096
)

type storeRow struct {
	app       storeindex.App
	tags      []wire.StoreTag
	inLibrary bool
	latest    storeindex.Version
}

// Stores lists all configured store sources and their cached sync state.
func (s *Service) Stores() wire.StoreListResult {
	out := make([]wire.StoreSourceInfo, 0, len(s.order))
	for _, id := range s.order {
		entry := s.stores[id]
		_, _, info := entry.snapshot()
		out = append(out, info)
	}
	return wire.StoreListResult{
		Stores:   out,
		DefStore: s.defStoreId,
	}
}

// IconFile resolves a cached store icon path after validating storeId and icon filename.
func (s *Service) IconFile(storeId, name string) (string, error) {
	entry, err := s.resolveEntry(storeId)
	if err != nil {
		return "", err
	}
	if !storeindex.ValidIconName(name) {
		return "", fault.NotFound
	}
	path := filepath.Join(entry.dir, iconsCacheDirName, name)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", fault.NotFound
	}
	return path, nil
}

// Catalog returns one cursor page of apps from storeId matching q, enriched with library presence.
func (s *Service) Catalog(ctx context.Context, scope db.Scope, storeId string, q db.Query) (wire.StoreCatalogPage, error) {
	entry, err := s.resolveEntry(storeId)
	if err != nil {
		return wire.StoreCatalogPage{}, err
	}
	idx, tagById, err := s.EnsureSynced(ctx, entry.cfg.Id)
	if err != nil {
		return wire.StoreCatalogPage{}, err
	}
	matcher, err := s.libraryMatcher(ctx, scope)
	if err != nil {
		return wire.StoreCatalogPage{}, err
	}
	rows := filterStoreRows(idx, tagById, matcher, q.Search)
	sortKey, numeric, err := validateStoreSort(q)
	if err != nil {
		return wire.StoreCatalogPage{}, err
	}
	slices.SortFunc(rows, func(a, b storeRow) int {
		c := compareStoreRows(a, b, sortKey)
		if q.Desc != q.Page.Back {
			return -c
		}
		return c
	})
	total := int64(len(rows))
	filtered := rows
	if q.Page.After != nil {
		filtered = filterAfterCursor(rows, sortKey, numeric, q.Desc != q.Page.Back, *q.Page.After)
	}
	if len(filtered) == 0 && q.Page.After != nil {
		// Fall back to the edge page when cursor rows disappeared.
		fallback := paging.Page{Limit: q.Page.Limit, Back: !q.Page.Back}
		rowsDesc := rows
		slices.SortFunc(rowsDesc, func(a, b storeRow) int {
			c := compareStoreRows(a, b, sortKey)
			if q.Desc != fallback.Back {
				return -c
			}
			return c
		})
		filtered = rowsDesc
		q.Page = fallback
	}

	next := len(filtered) > q.Page.Limit
	previous := q.Page.After != nil && len(filtered) > 0
	if next {
		filtered = filtered[:q.Page.Limit]
	}
	if q.Page.Back {
		slices.Reverse(filtered)
		next, previous = previous, next
	}

	items := make([]wire.StoreCatalogItem, len(filtered))
	for i, r := range filtered {
		items[i] = buildCatalogItem(entry.cfg.Id, r, sortKey)
	}
	return wire.StoreCatalogPage{
		Total:    total,
		Items:    items,
		Next:     next,
		Previous: previous,
	}, nil
}

// Select resolves either explicit bundle IDs or a search filter against the store index.
func (s *Service) Select(ctx context.Context, storeId string, input wire.Selection) ([]string, error) {
	entry, err := s.resolveEntry(storeId)
	if err != nil {
		return nil, err
	}
	idx, tagById, err := s.EnsureSynced(ctx, entry.cfg.Id)
	if err != nil {
		return nil, err
	}
	return s.selectFromIndex(idx, tagById, input)
}

// Versions returns available builds for the requested bundle IDs, marking builds already in scope.
func (s *Service) Versions(ctx context.Context, scope db.Scope, req wire.StoreVersionsRequest) (wire.StoreVersionsResult, error) {
	entry, err := s.resolveEntry(req.StoreId)
	if err != nil {
		return wire.StoreVersionsResult{}, err
	}
	idx, tagById, err := s.EnsureSynced(ctx, entry.cfg.Id)
	if err != nil {
		return wire.StoreVersionsResult{}, err
	}
	matcher, err := s.libraryMatcher(ctx, scope)
	if err != nil {
		return wire.StoreVersionsResult{}, err
	}
	apps := make([]wire.StoreAppVersions, 0, len(req.Ids))
	for _, bundleId := range req.Ids {
		app, _, ok := storeindex.FindApp(*idx, bundleId)
		if !ok {
			return wire.StoreVersionsResult{}, fault.NotFound
		}
		versions := make([]wire.StoreVersionOption, len(app.Versions))
		for i, ver := range app.Versions {
			versions[i] = wire.StoreVersionOption{
				Version:    ver.Version,
				Build:      ver.Build,
				MinimumOs:  ver.MinOs,
				ReleasedAt: ver.ReleasedAt,
				CdHash:     ver.CdHash,
				Sha256:     ver.File.Sha256,
				FilePath:   ver.File.Path,
				Size:       int64(ver.File.Size),
				InLibrary:  matcher.hasVersion(app.BundleId, ver),
				Latest:     i == 0,
			}
		}
		appId := ""
		if app.AppId > 0 {
			appId = strconv.FormatUint(app.AppId, 10)
		}
		developerUrl := ""
		if app.ArtistId > 0 && app.ArtistId <= math.MaxInt64 {
			developerUrl = ipa.DeveloperUrl(int64(app.ArtistId))
		}
		apps = append(apps, wire.StoreAppVersions{
			BundleId:     app.BundleId,
			AppId:        appId,
			Name:         app.Name,
			ArtistName:   app.ArtistName,
			DeveloperUrl: developerUrl,
			Icon:         storeIconUrl(entry.cfg.Id, app.Icon),
			Tags:         resolveAppTags(app, tagById),
			Aliases:      collectAppAliases(app, tagById),
			Versions:     versions,
		})
	}
	return wire.StoreVersionsResult{Apps: apps}, nil
}

// QueueDownloads validates selected apps/versions from the store and queues them for HTTP download.
func (s *Service) QueueDownloads(ctx context.Context, scope db.Scope, sessionId string, req wire.StoreDownloadRequest) error {
	entry, err := s.resolveEntry(req.StoreId)
	if err != nil {
		return err
	}
	idx, tagById, err := s.EnsureSynced(ctx, entry.cfg.Id)
	if err != nil {
		return err
	}
	bundleIds, err := s.selectFromIndex(idx, tagById, req.Selection)
	if err != nil {
		return err
	}
	if len(bundleIds) == 0 {
		return fault.NotFound
	}
	selectedSet := make(map[string]bool, len(bundleIds))
	for _, bid := range bundleIds {
		selectedSet[bid] = true
	}
	chosenHash := make(map[string]string, len(req.Versions))
	for _, v := range req.Versions {
		if !selectedSet[v.BundleId] {
			return fault.InvalidRequest
		}
		chosenHash[v.BundleId] = v.CdHash
	}

	filesBase := strings.TrimRight(idx.Store.FilesUrl, "/")
	inputs := make([]db.StoreDownloadInput, 0, len(bundleIds))
	for _, bundleId := range bundleIds {
		app, _, ok := storeindex.FindApp(*idx, bundleId)
		if !ok || len(app.Versions) == 0 {
			return fault.NotFound
		}
		ver := app.Versions[0]
		if wantHash := chosenHash[bundleId]; wantHash != "" {
			matched := false
			for _, candidate := range app.Versions {
				if candidate.CdHash == wantHash {
					ver = candidate
					matched = true
					break
				}
			}
			if !matched {
				return fault.InvalidRequest
			}
		}
		appId := int64(app.AppId)
		if appId <= 0 {
			appId = library.ImportedAppId(app.BundleId)
		}
		var iconPath string
		if storeindex.ValidIconName(app.Icon) {
			iconPath = filepath.Join(entry.dir, iconsCacheDirName, app.Icon)
		}
		inputs = append(inputs, db.StoreDownloadInput{
			Id:         db.NewId(),
			StoreId:    entry.cfg.Id,
			Name:       app.Name,
			Bundle:     app.BundleId,
			Version:    ver.Version,
			Build:      ver.Build,
			MinOs:      ver.MinOs,
			ReleasedAt: ver.ReleasedAt,
			CdHash:     ver.CdHash,
			Url:        filesBase + "/" + strings.TrimLeft(ver.File.Path, "/"),
			Sha256:     ver.File.Sha256,
			IconPath:   iconPath,
			AppId:      appId,
			Size:       int64(ver.File.Size),
		})
	}
	enqueued, err := s.db.EnqueueStoreDownloads(ctx, scope, sessionId, inputs)
	if err != nil {
		return err
	}
	if enqueued > 0 {
		s.Wake()
	}
	return nil
}

func (s *Service) selectFromIndex(idx *storeindex.Index, tagById map[string]storeindex.Tag, input wire.Selection) ([]string, error) {
	if f := input.Filter; f != nil {
		rows := filterStoreRows(idx, tagById, nil, f.Query)
		if len(rows) > wire.MaxSelectionSize {
			return nil, fault.SelectionTooLarge
		}
		ids := make([]string, len(rows))
		for i, r := range rows {
			ids[i] = r.app.BundleId
		}
		return ids, nil
	}
	for _, id := range input.Ids {
		if _, _, ok := storeindex.FindApp(*idx, id); !ok {
			return nil, fault.NotFound
		}
	}
	return slices.Clone(input.Ids), nil
}

type libraryMatcher struct {
	bundles  map[string]bool
	versions map[string][]db.StoreLibraryEntry
}

func (m *libraryMatcher) hasBundle(bundleId string) bool {
	return m != nil && m.bundles[bundleId]
}

func (m *libraryMatcher) hasVersion(bundleId string, ver storeindex.Version) bool {
	if m == nil {
		return false
	}
	for _, entry := range m.versions[bundleId] {
		if entry.CdHash != "" && entry.CdHash == ver.CdHash {
			return true
		}
		if entry.CdHash == "" && entry.ShownVersion == ver.Version && (ver.Build == "" || entry.Version == ver.Build) {
			return true
		}
	}
	return false
}

func (s *Service) libraryMatcher(ctx context.Context, scope db.Scope) (*libraryMatcher, error) {
	entries, err := s.db.StoreLibrarySnapshot(ctx, scope)
	if err != nil {
		return nil, err
	}
	m := &libraryMatcher{
		bundles:  make(map[string]bool, len(entries)),
		versions: make(map[string][]db.StoreLibraryEntry, len(entries)),
	}
	for _, e := range entries {
		m.bundles[e.Bundle] = true
		m.versions[e.Bundle] = append(m.versions[e.Bundle], e)
	}
	return m, nil
}

func filterStoreRows(idx *storeindex.Index, tagById map[string]storeindex.Tag, matcher *libraryMatcher, rawQuery string) []storeRow {
	needle := strings.ToLower(strings.TrimSpace(rawQuery))
	rows := make([]storeRow, 0, len(idx.Apps))
	for _, app := range idx.Apps {
		if needle != "" && !matchesStoreApp(app, tagById, needle) {
			continue
		}
		row := storeRow{
			app:       app,
			tags:      resolveAppTags(app, tagById),
			inLibrary: matcher.hasBundle(app.BundleId),
		}
		if len(app.Versions) > 0 {
			row.latest = app.Versions[0]
		}
		rows = append(rows, row)
	}
	return rows
}

func resolveAppTags(app storeindex.App, tagById map[string]storeindex.Tag) []wire.StoreTag {
	out := make([]wire.StoreTag, 0, len(app.Tags))
	for _, tid := range app.Tags {
		tag, ok := tagById[tid]
		if !ok {
			continue
		}
		out = append(out, wire.StoreTag{
			Id:     tag.Id,
			Name:   tag.Name,
			Color:  storeindex.NormalizeTagColor(tag.Color),
			Weight: tag.Weight,
		})
	}
	slices.SortFunc(out, func(a, b wire.StoreTag) int {
		if a.Weight != b.Weight {
			return cmp.Compare(b.Weight, a.Weight)
		}
		if c := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return cmp.Compare(a.Id, b.Id)
	})
	return out
}

func collectAppAliases(app storeindex.App, tagById map[string]storeindex.Tag) []string {
	out := make([]string, 0, len(app.Aliases))
	seen := make(map[string]bool)
	add := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	for _, alias := range app.Aliases {
		add(alias)
	}
	for _, tid := range app.Tags {
		if tag, ok := tagById[tid]; ok {
			for _, alias := range tag.Aliases {
				add(alias)
			}
		}
	}
	return out
}

func matchesStoreApp(app storeindex.App, tagById map[string]storeindex.Tag, needle string) bool {
	if strings.Contains(strings.ToLower(app.Name), needle) ||
		strings.Contains(strings.ToLower(app.BundleId), needle) ||
		strings.Contains(strings.ToLower(app.ArtistName), needle) ||
		(app.AppId > 0 && strings.Contains(strconv.FormatUint(app.AppId, 10), needle)) {
		return true
	}
	for _, alias := range app.Aliases {
		if strings.Contains(strings.ToLower(alias), needle) {
			return true
		}
	}
	for _, tid := range app.Tags {
		tag, ok := tagById[tid]
		if !ok {
			continue
		}
		if strings.Contains(strings.ToLower(tag.Name), needle) {
			return true
		}
		for _, alias := range tag.Aliases {
			if strings.Contains(strings.ToLower(alias), needle) {
				return true
			}
		}
	}
	return false
}

func validateStoreSort(q db.Query) (sortKey string, numeric bool, err error) {
	sortKey = q.Sort
	switch sortKey {
	case "", "name":
		sortKey, numeric = "name", false
	case "version", "releasedAt":
		numeric = false
	case "status", "size":
		numeric = true
	default:
		return "", false, fault.InvalidRequest
	}
	if after := q.Page.After; after != nil {
		_, isNum := after.Value.(float64)
		text, isText := after.Value.(string)
		if after.Id == "" || !wire.Text(after.Id, wire.MaxBundleIdLength) || numeric != isNum || (!numeric && (!isText || !wire.Text(text, maxCursorTextLength))) {
			return "", false, fault.InvalidRequest
		}
	}
	return sortKey, numeric, nil
}

func storeSortValue(r storeRow, sortKey string) (text string, num float64) {
	switch sortKey {
	case "status":
		if r.inLibrary {
			return "", 1
		}
		return "", 0
	case "size":
		return "", float64(r.latest.File.Size)
	case "version":
		return strings.ToLower(r.latest.Version), 0
	case "releasedAt":
		return r.latest.ReleasedAt, 0
	default:
		return strings.ToLower(r.app.Name), 0
	}
}

func compareStoreRows(a, b storeRow, sortKey string) int {
	aText, aNum := storeSortValue(a, sortKey)
	bText, bNum := storeSortValue(b, sortKey)
	var c int
	if sortKey == "status" || sortKey == "size" {
		c = cmp.Compare(aNum, bNum)
	} else {
		c = cmp.Compare(aText, bText)
	}
	if c != 0 {
		return c
	}
	return cmp.Compare(a.app.BundleId, b.app.BundleId)
}

func filterAfterCursor(rows []storeRow, sortKey string, numeric, desc bool, after paging.Key) []storeRow {
	afterNum, _ := after.Value.(float64)
	afterText, _ := after.Value.(string)
	out := make([]storeRow, 0, len(rows))
	for _, r := range rows {
		rText, rNum := storeSortValue(r, sortKey)
		var c int
		if numeric {
			c = cmp.Compare(rNum, afterNum)
		} else {
			c = cmp.Compare(rText, afterText)
		}
		if c == 0 {
			c = cmp.Compare(r.app.BundleId, after.Id)
		}
		if (desc && c < 0) || (!desc && c > 0) {
			out = append(out, r)
		}
	}
	return out
}

func buildCatalogItem(storeId string, r storeRow, sortKey string) wire.StoreCatalogItem {
	var cursorVal any
	if sortKey == "status" || sortKey == "size" {
		_, num := storeSortValue(r, sortKey)
		cursorVal = num
	} else {
		text, _ := storeSortValue(r, sortKey)
		cursorVal = text
	}
	var appIdStr string
	if r.app.AppId > 0 {
		appIdStr = strconv.FormatUint(r.app.AppId, 10)
	}
	return wire.StoreCatalogItem{
		Cursor:       paging.Token(paging.Key{Id: r.app.BundleId, Value: cursorVal}),
		Id:           r.app.BundleId,
		BundleId:     r.app.BundleId,
		AppId:        appIdStr,
		Name:         r.app.Name,
		ArtistName:   r.app.ArtistName,
		Icon:         storeIconUrl(storeId, r.app.Icon),
		Tags:         r.tags,
		Version:      r.latest.Version,
		Build:        r.latest.Build,
		MinimumOs:    r.latest.MinOs,
		ReleasedAt:   r.latest.ReleasedAt,
		Size:         int64(r.latest.File.Size),
		VersionCount: len(r.app.Versions),
		InLibrary:    r.inLibrary,
	}
}

func storeIconUrl(storeId, icon string) string {
	if !storeindex.ValidIconName(icon) {
		return ""
	}
	return "/api/store/icons/" + storeId + "/" + icon
}
