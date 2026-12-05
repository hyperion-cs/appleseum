package storeadmin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"appleseum/backend/internal/db"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/storeindex"
	"appleseum/backend/internal/wire"
)

// Sync refreshes index.yaml, icons, and draft/latest state from GitHub Releases.
func (s *Service) Sync(ctx context.Context, owner, repo string) (wire.StoreOverview, error) {
	end := rawlog.Begin("store-admin sync")
	defer end()
	if err := validateRepo(owner, repo); err != nil {
		return wire.StoreOverview{}, err
	}
	lk := s.repoLock(owner + "/" + repo)
	lk.mut.Lock()
	defer lk.mut.Unlock()

	lk.rw.RLock()
	storeDb, token, err := s.requireWriteContext(ctx, owner, repo)
	lk.rw.RUnlock()
	if err != nil {
		rawlog.Log("store-admin sync error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	defer func() { token = "" }()

	if _, err := s.syncWithReleases(ctx, lk, storeDb, token, owner, repo, nil); err != nil {
		rawlog.Log("store-admin sync error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	clearStagedIpas(storeDb.IpaDir())
	rawlog.Log("store-admin sync error=none")
	lk.rw.RLock()
	defer lk.rw.RUnlock()
	return s.overviewLocked(ctx, storeDb, owner, repo)
}

// PushDraft uploads staged local IPAs and syncs pending removals, groups, icons, index.zip, SHA256SUMS, and Release Notes to GitHub Draft Release.
func (s *Service) PushDraft(ctx context.Context, owner, repo string) (wire.StoreOverview, error) {
	return s.PushDraftWithProgress(ctx, owner, repo, nil)
}

// PushDraftWithProgress behaves like PushDraft while streaming stage and multi-file upload byte progress.
func (s *Service) PushDraftWithProgress(ctx context.Context, owner, repo string, progress func(wire.StoreAddEvent)) (wire.StoreOverview, error) {
	end := rawlog.Begin("store-admin push draft")
	defer end()
	emit := func(ev wire.StoreAddEvent) {
		if progress != nil {
			progress(ev)
		}
	}
	if err := validateRepo(owner, repo); err != nil {
		return wire.StoreOverview{}, err
	}
	lk := s.repoLock(owner + "/" + repo)
	lk.mut.Lock()
	defer lk.mut.Unlock()

	lk.rw.RLock()
	storeDb, token, err := s.requireWriteContext(ctx, owner, repo)
	if err != nil {
		lk.rw.RUnlock()
		rawlog.Log("store-admin push draft error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	defer func() { token = "" }()

	st, err := storeDb.LoadState(ctx)
	lk.rw.RUnlock()
	if err != nil {
		rawlog.Log("store-admin push draft error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	if !st.LocalDirty {
		rawlog.Log("store-admin push draft dirty=false noop=true")
		lk.rw.RLock()
		defer lk.rw.RUnlock()
		return s.overviewLocked(ctx, storeDb, owner, repo)
	}
	idx, err := s.currentIndexOrEmpty(st, owner, repo)
	if err != nil {
		rawlog.Log("store-admin push draft error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	var diff storeindex.ReleaseDiff
	if len(st.DiffJson) > 0 {
		if err := json.Unmarshal(st.DiffJson, &diff); err != nil {
			return wire.StoreOverview{}, fmt.Errorf("storeadmin: decode diff: %w", err)
		}
	}
	pending, err := decodePending(st.PendingJson)
	if err != nil {
		return wire.StoreOverview{}, err
	}

	assetsToUpload := slices.Clone(pending.UploadAssets)
	stagedSizes := make([]int64, len(assetsToUpload))
	for i, assetName := range assetsToUpload {
		info, statErr := os.Stat(filepath.Join(storeDb.IpaDir(), assetName))
		if statErr != nil || !info.Mode().IsRegular() {
			rawlog.Log("store-admin push draft missing_staged=%d error=%s", i, fault.MissingPackage)
			return wire.StoreOverview{}, fault.MissingPackage
		}
		stagedSizes[i] = info.Size()
	}

	emit(wire.StoreAddEvent{Stage: wire.StoreAddSyncing})
	releases, err := s.gh.listReleases(ctx, token, owner, repo)
	if err != nil {
		rawlog.Log("store-admin push draft stage=list error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	draftRel, latestRel, publishedTags := classifyReleases(releases)
	var remoteDraftId int64
	var remoteDraftTag, remoteLatestTag, remoteLatestUrl string
	if draftRel != nil {
		remoteDraftId = draftRel.Id
		remoteDraftTag = draftRel.TagName
	}
	if latestRel != nil {
		remoteLatestTag = latestRel.TagName
		remoteLatestUrl = latestRel.HtmlUrl
	}

	uninitialized := st.SyncedAt == "" && st.DraftReleaseId == 0
	if (!uninitialized && (remoteDraftId != st.DraftReleaseId || remoteDraftTag != st.DraftTag || remoteLatestTag != st.LatestTag)) ||
		(uninitialized && (remoteDraftId != 0 || remoteLatestTag != "")) {
		rawlog.Log("store-admin push draft error=%s", fault.StoreSyncConflict)
		return wire.StoreOverview{}, fault.StoreSyncConflict
	}

	if draftRel == nil && len(pending.UploadAssets) == 0 && len(pending.DeleteAssets) == 0 &&
		len(diff.Added) == 0 && len(diff.Removed) == 0 && len(diff.TagsUpdated) == 0 && len(diff.AppsUpdated) == 0 && !pending.IconsChanged {
		yamlBytes, err := storeindex.EncodeYaml(idx)
		if err != nil {
			return wire.StoreOverview{}, err
		}
		lk.rw.Lock()
		err = storeDb.SaveSyncState(ctx, 0, "", "", remoteLatestTag, remoteLatestUrl, yamlBytes, nil, s.now().UTC().Format(time.RFC3339))
		lk.rw.Unlock()
		if err != nil {
			return wire.StoreOverview{}, err
		}
		clearStagedIpas(storeDb.IpaDir())
		lk.rw.RLock()
		defer lk.rw.RUnlock()
		return s.overviewLocked(ctx, storeDb, owner, repo)
	}

	nextTag := storeindex.NextReleaseId(s.now(), publishedTags)
	oldLocalTag := ""
	if idx.ReleaseId != "" && idx.ReleaseId != remoteLatestTag {
		oldLocalTag = idx.ReleaseId
	}
	storeindex.RetagDraft(&idx, oldLocalTag, nextTag)
	if st.DraftTag != "" && st.DraftTag != oldLocalTag && st.DraftTag != nextTag {
		storeindex.RetagDraft(&idx, st.DraftTag, nextTag)
	}

	if draftRel == nil {
		created, err := s.gh.createDraftRelease(ctx, token, owner, repo, nextTag, nextTag, storeindex.FormatReleaseNotes(idx, diff))
		if err != nil {
			rawlog.Log("store-admin push draft stage=create-draft error=%s", faultOrError(err))
			return wire.StoreOverview{}, err
		}
		draftRel = &created
		lk.rw.Lock()
		ptrErr := storeDb.SaveDraftPointer(ctx, created.Id, created.TagName, created.HtmlUrl)
		if ptrErr == nil && (oldLocalTag != nextTag || st.DraftTag != "" && st.DraftTag != nextTag) {
			ptrErr = saveLocalWorkingState(ctx, storeDb, idx, diff, pending)
		}
		lk.rw.Unlock()
		if ptrErr != nil {
			return wire.StoreOverview{}, ptrErr
		}
	}

	totalFiles := len(assetsToUpload)
	for i, assetName := range assetsToUpload {
		fileIdx := i + 1
		totalSize := stagedSizes[i]
		assetPath := filepath.Join(storeDb.IpaDir(), assetName)
		emit(wire.StoreAddEvent{
			Stage:     wire.StoreAddUploading,
			Progress:  0,
			Sent:      0,
			Total:     totalSize,
			FileIndex: fileIdx,
			FileCount: totalFiles,
		})
		upEnd := rawlog.Begin("store-admin upload ipa asset")
		upErr := s.replaceDraftAssetWithProgress(ctx, token, owner, repo, draftRel, assetName, "application/octet-stream", assetPath, func(sent, total int64) {
			pct := 0
			if total > 0 {
				pct = min(99, int(sent*100/total))
			}
			emit(wire.StoreAddEvent{
				Stage:     wire.StoreAddUploading,
				Progress:  pct,
				Sent:      sent,
				Total:     total,
				FileIndex: fileIdx,
				FileCount: totalFiles,
			})
		})
		upEnd()
		rawlog.Log("store-admin upload ipa asset file=%d/%d size=%d error=%s", fileIdx, totalFiles, totalSize, faultOrError(upErr))
		if upErr != nil {
			return wire.StoreOverview{}, upErr
		}

		pending.UploadAssets = removeStringItem(pending.UploadAssets, assetName)
		lk.rw.Lock()
		saveErr := saveLocalWorkingState(ctx, storeDb, idx, diff, pending)
		lk.rw.Unlock()
		if saveErr != nil {
			return wire.StoreOverview{}, saveErr
		}
		_ = os.Remove(assetPath)
	}

	emit(wire.StoreAddEvent{Stage: wire.StoreAddUpdating})
	for _, assetName := range slices.Clone(pending.DeleteAssets) {
		if err := s.deleteAssetByName(ctx, token, owner, repo, draftRel, assetName); err != nil {
			rawlog.Log("store-admin push draft stage=delete-asset error=%s", faultOrError(err))
			return wire.StoreOverview{}, err
		}
		pending.DeleteAssets = removeStringItem(pending.DeleteAssets, assetName)
		lk.rw.Lock()
		saveErr := saveLocalWorkingState(ctx, storeDb, idx, diff, pending)
		lk.rw.Unlock()
		if saveErr != nil {
			return wire.StoreOverview{}, saveErr
		}
	}

	if err := s.commitDraftLocked(ctx, lk, storeDb, token, owner, repo, draftRel, remoteLatestTag, remoteLatestUrl, nextTag, &idx, diff, pending.IconsChanged); err != nil {
		rawlog.Log("store-admin push draft stage=commit error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	clearStagedIpas(storeDb.IpaDir())
	rawlog.Log("store-admin push draft release_id=%q uploaded=%d deleted=%d error=none", nextTag, totalFiles, len(pending.DeleteAssets))
	lk.rw.RLock()
	defer lk.rw.RUnlock()
	return s.overviewLocked(ctx, storeDb, owner, repo)
}

// Publish updates the draft release tag/index to today's YYYY-MM-DD-NNN and publishes it as latest.
func (s *Service) Publish(ctx context.Context, owner, repo string) (wire.StorePublishResult, error) {
	end := rawlog.Begin("store-admin publish")
	defer end()
	if err := validateRepo(owner, repo); err != nil {
		return wire.StorePublishResult{}, err
	}
	lk := s.repoLock(owner + "/" + repo)
	lk.mut.Lock()
	defer lk.mut.Unlock()

	lk.rw.RLock()
	storeDb, token, err := s.requireWriteContext(ctx, owner, repo)
	if err != nil {
		lk.rw.RUnlock()
		rawlog.Log("store-admin publish error=%s", faultOrError(err))
		return wire.StorePublishResult{}, err
	}
	defer func() { token = "" }()

	st, err := storeDb.LoadState(ctx)
	lk.rw.RUnlock()
	if err != nil {
		rawlog.Log("store-admin publish error=%s", faultOrError(err))
		return wire.StorePublishResult{}, err
	}
	if st.LocalDirty {
		rawlog.Log("store-admin publish error=%s", fault.StoreLocalChanges)
		return wire.StorePublishResult{}, fault.StoreLocalChanges
	}

	releases, err := s.gh.listReleases(ctx, token, owner, repo)
	if err != nil {
		rawlog.Log("store-admin publish error=%s", faultOrError(err))
		return wire.StorePublishResult{}, err
	}
	draftRel, latestRel, publishedTags := classifyReleases(releases)
	if draftRel == nil {
		rawlog.Log("store-admin publish error=%s", fault.StoreNoDraft)
		return wire.StorePublishResult{}, fault.StoreNoDraft
	}
	var remoteLatestTag string
	if latestRel != nil {
		remoteLatestTag = latestRel.TagName
	}
	if st.SyncedAt == "" || draftRel.Id != st.DraftReleaseId || draftRel.TagName != st.DraftTag || remoteLatestTag != st.LatestTag {
		if _, err := s.syncWithReleases(ctx, lk, storeDb, token, owner, repo, releases); err != nil {
			rawlog.Log("store-admin publish error=%s", faultOrError(err))
			return wire.StorePublishResult{}, err
		}
		lk.rw.RLock()
		st, err = storeDb.LoadState(ctx)
		lk.rw.RUnlock()
		if err != nil {
			return wire.StorePublishResult{}, err
		}
	}
	idx, err := s.currentIndexOrEmpty(st, owner, repo)
	if err != nil {
		rawlog.Log("store-admin publish error=%s", faultOrError(err))
		return wire.StorePublishResult{}, err
	}
	var diff storeindex.ReleaseDiff
	if len(st.DiffJson) > 0 {
		if err := json.Unmarshal(st.DiffJson, &diff); err != nil {
			return wire.StorePublishResult{}, fmt.Errorf("storeadmin: decode diff: %w", err)
		}
	}

	nextTag := storeindex.NextReleaseId(s.now(), publishedTags)
	notes := storeindex.FormatReleaseNotes(idx, diff)
	retagged := false
	needMetaRefresh := draftRel.TagName != nextTag ||
		findAsset(draftRel.Assets, storeindex.IndexArchiveFilename) == nil ||
		findAsset(draftRel.Assets, storeindex.ChecksumsFilename) == nil
	if needMetaRefresh {
		if draftRel.TagName != nextTag {
			retagged = true
			storeindex.RetagDraft(&idx, draftRel.TagName, nextTag)
			notes = storeindex.FormatReleaseNotes(idx, diff)
			draftTrue := true
			retaggedDraft, err := s.gh.updateRelease(ctx, token, owner, repo, draftRel.Id, nextTag, nextTag, notes, &draftTrue)
			if err != nil {
				rawlog.Log("store-admin publish release_id=%q retagged=%t error=%s", nextTag, retagged, faultOrError(err))
				return wire.StorePublishResult{}, s.classifyPublishError(ctx, token, owner, repo, err)
			}
			retaggedDraft.Assets = draftRel.Assets
			draftRel = &retaggedDraft
		}
		if err := s.commitDraftMetaOnly(ctx, token, owner, repo, draftRel, nextTag, &idx); err != nil {
			rawlog.Log("store-admin publish release_id=%q retagged=%t error=%s", nextTag, retagged, faultOrError(err))
			return wire.StorePublishResult{}, err
		}
	}

	publishFlag := false
	published, err := s.gh.updateRelease(ctx, token, owner, repo, draftRel.Id, nextTag, nextTag, notes, &publishFlag)
	if err != nil {
		err = s.classifyPublishError(ctx, token, owner, repo, err)
		rawlog.Log("store-admin publish release_id=%q retagged=%t error=%s", nextTag, retagged, faultOrError(err))
		return wire.StorePublishResult{}, err
	}
	yamlBytes, err := storeindex.EncodeYaml(idx)
	if err != nil {
		rawlog.Log("store-admin publish release_id=%q retagged=%t error=%s", nextTag, retagged, faultOrError(err))
		return wire.StorePublishResult{}, err
	}
	lk.rw.Lock()
	err = storeDb.SaveSyncState(ctx, 0, "", "", nextTag, published.HtmlUrl, yamlBytes, nil, s.now().UTC().Format(time.RFC3339))
	lk.rw.Unlock()
	if err != nil {
		rawlog.Log("store-admin publish release_id=%q retagged=%t error=%s", nextTag, retagged, faultOrError(err))
		return wire.StorePublishResult{}, err
	}
	rawlog.Log("store-admin publish release_id=%q retagged=%t apps=%d error=none", nextTag, retagged, len(idx.Apps))
	return wire.StorePublishResult{
		ReleaseId: nextTag,
		Url:       published.HtmlUrl,
	}, nil
}

func (s *Service) classifyPublishError(ctx context.Context, token, owner, repo string, err error) error {
	var apiErr *githubApiError
	if errors.As(err, &apiErr) && (apiErr.Status == http.StatusUnprocessableEntity || apiErr.Status == http.StatusConflict) {
		if empty, checkErr := s.gh.repoIsEmpty(ctx, token, owner, repo); checkErr == nil && empty {
			return fmt.Errorf("%w: %v", fault.StoreRepoEmpty, err)
		}
	}
	return err
}

func (s *Service) syncWithReleases(ctx context.Context, lk *repoMutex, storeDb *db.StoreAdminDb, token, owner, repo string, releases []githubRelease) ([]githubRelease, error) {
	if releases == nil {
		var err error
		releases, err = s.gh.listReleases(ctx, token, owner, repo)
		if err != nil {
			return nil, err
		}
	}
	draftRel, latestRel, publishedTags := classifyReleases(releases)

	var latestIdx *storeindex.Index
	if latestRel != nil {
		if idxAsset := findAsset(latestRel.Assets, storeindex.IndexArchiveFilename); idxAsset != nil {
			zipRaw, err := s.gh.downloadAsset(ctx, token, *idxAsset)
			if err != nil {
				return nil, err
			}
			parsed, err := storeindex.ReadIndexZip(zipRaw)
			if err != nil {
				return nil, err
			}
			latestIdx = &parsed
		}
	}

	var activeRel *githubRelease
	var activeIdx storeindex.Index
	switch {
	case draftRel != nil && findAsset(draftRel.Assets, storeindex.IndexArchiveFilename) != nil:
		activeRel = draftRel
		idxAsset := findAsset(draftRel.Assets, storeindex.IndexArchiveFilename)
		zipRaw, err := s.gh.downloadAsset(ctx, token, *idxAsset)
		if err != nil {
			return nil, err
		}
		activeIdx, err = storeindex.ReadIndexZip(zipRaw)
		if err != nil {
			return nil, err
		}
	case latestIdx != nil:
		activeRel = latestRel
		activeIdx = *latestIdx
	default:
		nextTag := storeindex.NextReleaseId(s.now(), publishedTags)
		activeIdx = newEmptyIndex(owner, repo, nextTag)
	}

	var iconsMap map[string][]byte
	if activeRel != nil {
		if iconsAsset := findAsset(activeRel.Assets, storeindex.IconsArchiveFilename); iconsAsset != nil {
			iconsRaw, err := s.gh.downloadAsset(ctx, token, *iconsAsset)
			if err != nil {
				return nil, err
			}
			iconsMap, err = storeindex.ReadIconsZip(iconsRaw)
			if err != nil {
				return nil, err
			}
		}
	}

	var diff storeindex.ReleaseDiff
	if draftRel != nil {
		diff = computeDraftDiff(draftRel.TagName, latestIdx, activeIdx)
	}
	yamlBytes, err := storeindex.EncodeYaml(activeIdx)
	if err != nil {
		return nil, err
	}
	diffJson, err := json.Marshal(diff)
	if err != nil {
		return nil, err
	}
	var draftId int64
	var draftTag, draftUrl, latestTag, latestUrl string
	if draftRel != nil {
		draftId = draftRel.Id
		draftTag = draftRel.TagName
		draftUrl = draftRel.HtmlUrl
	}
	if latestRel != nil {
		latestTag = latestRel.TagName
		latestUrl = latestRel.HtmlUrl
	}

	lk.rw.Lock()
	defer lk.rw.Unlock()
	cachedIcons := 0
	for name, pngBytes := range iconsMap {
		if err := writeFileAtomic(filepath.Join(storeDb.IconsDir(), name), pngBytes); err != nil {
			return nil, err
		}
		cachedIcons++
	}
	for _, app := range activeIdx.Apps {
		for _, ver := range app.Versions {
			if err := storeDb.UpsertVersionMeta(ctx, db.StoreVersionMeta{
				BundleId:   app.BundleId,
				CdHash:     ver.CdHash,
				AppId:      app.AppId,
				Name:       app.Name,
				ArtistName: app.ArtistName,
				ArtistId:   app.ArtistId,
				Icon:       app.Icon,
			}); err != nil {
				return nil, err
			}
		}
	}
	rawlog.Log("store-admin sync state apps=%d tags=%d icons_cached=%d has_draft=%t draft=%q latest=%q",
		len(activeIdx.Apps), len(activeIdx.Tags), cachedIcons, draftRel != nil, draftTag, latestTag)
	if err := storeDb.SaveSyncState(ctx, draftId, draftTag, draftUrl, latestTag, latestUrl, yamlBytes, diffJson, s.now().UTC().Format(time.RFC3339)); err != nil {
		return nil, err
	}
	return releases, nil
}

func (s *Service) commitDraftLocked(ctx context.Context, lk *repoMutex, storeDb *db.StoreAdminDb, token, owner, repo string, draftRel *githubRelease, latestTag, latestUrl, releaseId string, idx *storeindex.Index, diff storeindex.ReleaseDiff, iconsMayHaveChanged bool) error {
	end := rawlog.Begin("store-admin commit draft")
	defer end()

	referenced := storeindex.ReferencedIcons(*idx)
	iconsAsset := findAsset(draftRel.Assets, storeindex.IconsArchiveFilename)
	needIconsUpload := len(referenced) > 0 && (iconsMayHaveChanged || iconsAsset == nil || idx.Icons == nil)
	iconsUploaded := false

	if len(referenced) == 0 {
		idx.Icons = nil
		if iconsAsset != nil {
			if err := s.gh.deleteAsset(ctx, token, owner, repo, iconsAsset.Id); err != nil {
				rawlog.Log("store-admin commit draft release_id=%q error=%s", releaseId, faultOrError(err))
				return err
			}
			removeAssetFromSlice(draftRel, storeindex.IconsArchiveFilename)
		}
	} else if needIconsUpload {
		lk.rw.RLock()
		iconsMap, err := loadIconsMap(storeDb.IconsDir(), referenced)
		lk.rw.RUnlock()
		if err != nil {
			rawlog.Log("store-admin commit draft release_id=%q error=%s", releaseId, faultOrError(err))
			return err
		}
		iconsZip, af, err := storeindex.BuildIconsZip(iconsMap, referenced)
		if err != nil {
			rawlog.Log("store-admin commit draft release_id=%q error=%s", releaseId, faultOrError(err))
			return err
		}
		af.Path = releaseId + "/" + storeindex.IconsArchiveFilename
		if idx.Icons == nil || idx.Icons.Sha256 != af.Sha256 || iconsAsset == nil {
			if err := s.replaceDraftAssetBytes(ctx, token, owner, repo, draftRel, storeindex.IconsArchiveFilename, "application/zip", iconsZip); err != nil {
				rawlog.Log("store-admin commit draft release_id=%q error=%s", releaseId, faultOrError(err))
				return err
			}
			iconsUploaded = true
		}
		idx.Icons = &af
	} else if idx.Icons != nil {
		idx.Icons.Path = releaseId + "/" + storeindex.IconsArchiveFilename
	}

	indexZip, yamlBytes, err := storeindex.BuildIndexZip(*idx)
	if err != nil {
		rawlog.Log("store-admin commit draft release_id=%q error=%s", releaseId, faultOrError(err))
		return err
	}
	if err := s.replaceDraftAssetBytes(ctx, token, owner, repo, draftRel, storeindex.IndexArchiveFilename, "application/zip", indexZip); err != nil {
		rawlog.Log("store-admin commit draft release_id=%q error=%s", releaseId, faultOrError(err))
		return err
	}

	sumsBytes := storeindex.FormatChecksums(collectDraftChecksums(*idx, releaseId, indexZip))
	if err := s.replaceDraftAssetBytes(ctx, token, owner, repo, draftRel, storeindex.ChecksumsFilename, "text/plain; charset=utf-8", sumsBytes); err != nil {
		rawlog.Log("store-admin commit draft release_id=%q error=%s", releaseId, faultOrError(err))
		return err
	}

	notes := storeindex.FormatReleaseNotes(*idx, diff)
	updated, err := s.gh.updateRelease(ctx, token, owner, repo, draftRel.Id, releaseId, releaseId, notes, nil)
	if err != nil {
		rawlog.Log("store-admin commit draft release_id=%q error=%s", releaseId, faultOrError(err))
		return err
	}
	diffJson, err := json.Marshal(diff)
	if err != nil {
		rawlog.Log("store-admin commit draft release_id=%q error=%s", releaseId, faultOrError(err))
		return err
	}
	lk.rw.Lock()
	err = storeDb.SaveSyncState(ctx, updated.Id, updated.TagName, updated.HtmlUrl, latestTag, latestUrl, yamlBytes, diffJson, s.now().UTC().Format(time.RFC3339))
	lk.rw.Unlock()
	rawlog.Log("store-admin commit draft release_id=%q icons_uploaded=%t apps=%d error=%s", releaseId, iconsUploaded, len(idx.Apps), faultOrError(err))
	return err
}

func (s *Service) commitDraftMetaOnly(ctx context.Context, token, owner, repo string, draftRel *githubRelease, releaseId string, idx *storeindex.Index) error {
	indexZip, _, err := storeindex.BuildIndexZip(*idx)
	if err != nil {
		return err
	}
	if err := s.replaceDraftAssetBytes(ctx, token, owner, repo, draftRel, storeindex.IndexArchiveFilename, "application/zip", indexZip); err != nil {
		return err
	}
	sumsBytes := storeindex.FormatChecksums(collectDraftChecksums(*idx, releaseId, indexZip))
	return s.replaceDraftAssetBytes(ctx, token, owner, repo, draftRel, storeindex.ChecksumsFilename, "text/plain; charset=utf-8", sumsBytes)
}

func (s *Service) replaceDraftAssetWithProgress(ctx context.Context, token, owner, repo string, draftRel *githubRelease, name, contentType, filePath string, onProgress func(sent, total int64)) error {
	if err := s.deleteAssetByName(ctx, token, owner, repo, draftRel, name); err != nil {
		return err
	}
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	uploaded, err := s.gh.uploadAssetWithProgress(ctx, token, draftRel.UploadUrl, name, contentType, f, info.Size(), onProgress)
	if err != nil {
		return err
	}
	draftRel.Assets = append(draftRel.Assets, uploaded)
	return nil
}

func (s *Service) replaceDraftAssetBytes(ctx context.Context, token, owner, repo string, draftRel *githubRelease, name, contentType string, data []byte) error {
	if err := s.deleteAssetByName(ctx, token, owner, repo, draftRel, name); err != nil {
		return err
	}
	uploaded, err := s.gh.uploadAsset(ctx, token, draftRel.UploadUrl, name, contentType, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	draftRel.Assets = append(draftRel.Assets, uploaded)
	return nil
}

func (s *Service) deleteAssetByName(ctx context.Context, token, owner, repo string, rel *githubRelease, name string) error {
	for i := len(rel.Assets) - 1; i >= 0; i-- {
		if rel.Assets[i].Name != name {
			continue
		}
		if err := s.gh.deleteAsset(ctx, token, owner, repo, rel.Assets[i].Id); err != nil {
			return err
		}
		rel.Assets = slices.Delete(rel.Assets, i, i+1)
	}
	return nil
}

func newEmptyIndex(owner, repo, releaseId string) storeindex.Index {
	slug := owner + "/" + repo
	meta := storeindex.StoreMeta{
		Id:       slug,
		Name:     repo,
		Homepage: "https://github.com/" + slug,
		FilesUrl: "https://github.com/" + slug + "/releases/download",
	}
	if slug == storeindex.DefStoreId {
		meta.Name = storeindex.DefStoreName
		meta.Description = storeindex.DefStoreDescription
		meta.Homepage = storeindex.DefStoreHomepage
		meta.FilesUrl = storeindex.DefStoreFilesUrl
	}
	return storeindex.Index{
		Version:   storeindex.FormatVersion,
		Store:     meta,
		ReleaseId: releaseId,
		Apps:      []storeindex.App{},
	}
}

func classifyReleases(releases []githubRelease) (draft *githubRelease, latest *githubRelease, publishedTags []string) {
	for i := range releases {
		r := &releases[i]
		if r.Draft {
			if draft == nil {
				draft = r
			}
			continue
		}
		publishedTags = append(publishedTags, r.TagName)
		if !r.Prerelease && latest == nil {
			latest = r
		}
	}
	if latest == nil {
		for i := range releases {
			if !releases[i].Draft {
				latest = &releases[i]
				break
			}
		}
	}
	return draft, latest, publishedTags
}

func findAsset(assets []githubAsset, name string) *githubAsset {
	for i := range assets {
		if assets[i].Name == name {
			return &assets[i]
		}
	}
	return nil
}

func removeAssetFromSlice(rel *githubRelease, name string) {
	kept := rel.Assets[:0]
	for _, a := range rel.Assets {
		if a.Name != name {
			kept = append(kept, a)
		}
	}
	rel.Assets = kept
}

func loadIconsMap(iconsDir string, names []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(names))
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(iconsDir, name))
		if err != nil {
			return nil, fmt.Errorf("missing cached icon %s (run Sync first): %w", name, err)
		}
		out[name] = raw
	}
	return out, nil
}

func collectDraftChecksums(idx storeindex.Index, releaseId string, indexZip []byte) map[string]string {
	sums := map[string]string{
		storeindex.IndexArchiveFilename: sha256Hex(indexZip),
	}
	if idx.Icons != nil {
		sums[storeindex.IconsArchiveFilename] = idx.Icons.Sha256
	}
	prefix := releaseId + "/"
	for _, app := range idx.Apps {
		for _, ver := range app.Versions {
			if name, ok := strings.CutPrefix(ver.File.Path, prefix); ok {
				sums[name] = ver.File.Sha256
			}
		}
	}
	return sums
}

func computeDraftDiff(draftTag string, latest *storeindex.Index, active storeindex.Index) storeindex.ReleaseDiff {
	var diff storeindex.ReleaseDiff
	prefix := draftTag + "/"
	for _, app := range active.Apps {
		for _, ver := range app.Versions {
			if strings.HasPrefix(ver.File.Path, prefix) {
				diff.Added = append(diff.Added, storeindex.VersionRef{
					BundleId: app.BundleId,
					Version:  ver.Version,
					Build:    ver.Build,
				})
			}
		}
	}
	if latest == nil {
		for _, tag := range active.Tags {
			diff.TagsUpdated = append(diff.TagsUpdated, tag.Name)
		}
		return diff
	}
	activeSet := make(map[string]bool)
	activeApps := make(map[string]storeindex.App, len(active.Apps))
	for _, app := range active.Apps {
		activeApps[app.BundleId] = app
		for _, ver := range app.Versions {
			activeSet[app.BundleId+":"+ver.CdHash] = true
		}
	}
	latestApps := make(map[string]storeindex.App, len(latest.Apps))
	for _, app := range latest.Apps {
		latestApps[app.BundleId] = app
		for _, ver := range app.Versions {
			if !activeSet[app.BundleId+":"+ver.CdHash] {
				diff.Removed = append(diff.Removed, storeindex.VersionRef{
					BundleId: app.BundleId,
					Version:  ver.Version,
					Build:    ver.Build,
				})
			}
		}
	}

	latestTags := make(map[string]storeindex.Tag, len(latest.Tags))
	for _, tag := range latest.Tags {
		latestTags[tag.Id] = tag
	}
	activeTagIds := make(map[string]bool, len(active.Tags))
	for _, tag := range active.Tags {
		activeTagIds[tag.Id] = true
		prev, exists := latestTags[tag.Id]
		if !exists || prev.Name != tag.Name || prev.Color != tag.Color || prev.Weight != tag.Weight || !slices.Equal(prev.Aliases, tag.Aliases) {
			diff.TagsUpdated = append(diff.TagsUpdated, tag.Name)
		}
	}
	for _, tag := range latest.Tags {
		if !activeTagIds[tag.Id] {
			diff.TagsUpdated = append(diff.TagsUpdated, tag.Name)
		}
	}

	for _, app := range active.Apps {
		prev, exists := latestApps[app.BundleId]
		if !exists {
			continue
		}
		if prev.Name != app.Name || !slices.Equal(prev.Tags, app.Tags) || !slices.Equal(prev.Aliases, app.Aliases) {
			diff.AppsUpdated = append(diff.AppsUpdated, app.BundleId)
		}
	}
	return diff
}
