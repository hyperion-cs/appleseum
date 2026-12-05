package storeadmin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type localPendingState struct {
	UploadAssets []string `json:"uploadAssets,omitempty"`
	DeleteAssets []string `json:"deleteAssets,omitempty"`
	IconsChanged bool     `json:"iconsChanged,omitempty"`
}

// CheckIpa validates ipaPath against store security requirements and current store deduplication.
func (s *Service) CheckIpa(ctx context.Context, owner, repo, ipaPath string, allowSameVersion bool) (wire.StoreCheckResult, error) {
	end := rawlog.Begin("store-admin check ipa")
	defer end()
	if err := validateRepo(owner, repo); err != nil {
		return wire.StoreCheckResult{}, err
	}
	lk := s.repoLock(owner + "/" + repo)
	lk.rw.RLock()
	storeDb, err := s.openExistingDb(owner, repo)
	if err != nil {
		lk.rw.RUnlock()
		rawlog.Log("store-admin check ipa error=%s", faultOrError(err))
		return wire.StoreCheckResult{}, err
	}
	st, err := storeDb.LoadState(ctx)
	lk.rw.RUnlock()
	if err != nil {
		rawlog.Log("store-admin check ipa error=%s", faultOrError(err))
		return wire.StoreCheckResult{}, err
	}
	idx, err := s.currentIndexOrEmpty(st, owner, repo)
	if err != nil {
		rawlog.Log("store-admin check ipa error=%s", faultOrError(err))
		return wire.StoreCheckResult{}, err
	}
	checkRes, _, err := inspectCandidate(ipaPath, idx, allowSameVersion, s.inspectFn)
	if err != nil {
		rawlog.Log("store-admin check ipa error=%s", faultOrError(err))
	} else {
		rawlog.Log("store-admin check ipa valid=%t needs_repack=%t errors=%d warnings=%d dup=%q size=%d",
			checkRes.Valid, checkRes.NeedsRepack, len(checkRes.Errors), len(checkRes.Warnings), checkRes.DuplicateKind, checkRes.Size)
	}
	return checkRes, err
}

// AddIpa validates, cleans if needed, and stages an IPA in the local draft without writing to GitHub.
func (s *Service) AddIpa(ctx context.Context, owner, repo, ipaPath string, opts wire.StoreAddOptions) (wire.StoreOverview, error) {
	return s.AddIpaWithProgress(ctx, owner, repo, ipaPath, opts, nil)
}

// AddIpaWithProgress behaves like AddIpa while streaming stage events for local inspection and preparation.
func (s *Service) AddIpaWithProgress(ctx context.Context, owner, repo, ipaPath string, opts wire.StoreAddOptions, progress func(wire.StoreAddEvent)) (wire.StoreOverview, error) {
	end := rawlog.Begin("store-admin add ipa")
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
	storeDb, err := s.openExistingDb(owner, repo)
	if err != nil {
		lk.rw.RUnlock()
		rawlog.Log("store-admin add ipa error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	st, err := storeDb.LoadState(ctx)
	lk.rw.RUnlock()
	if err != nil {
		rawlog.Log("store-admin add ipa error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	idx, diff, pending, targetTag, err := s.loadLocalWorkingState(st, owner, repo)
	if err != nil {
		rawlog.Log("store-admin add ipa error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}

	emit(wire.StoreAddEvent{Stage: wire.StoreAddPreparing})
	prepEnd := rawlog.Begin("store-admin prepare ipa")
	prep, err := prepareCandidate(ctx, ipaPath, storeDb.IpaDir(), targetTag, idx, opts.AllowSameVersion, s.inspectFn)
	prepEnd()
	rawlog.Log("store-admin prepare ipa repacked=%t size=%d error=%s", prep.repacked, prep.version.File.Size, faultOrError(err))
	if err != nil {
		return wire.StoreOverview{}, err
	}
	keepStaged := false
	defer func() {
		if !keepStaged {
			_ = os.Remove(prep.filePath)
		}
	}()

	nextIdx := idx.Clone()
	storeindex.UpsertVersion(&nextIdx, prep.appMeta, prep.version)
	diff.Added = append(diff.Added, storeindex.VersionRef{
		BundleId: prep.appMeta.BundleId,
		Version:  prep.version.Version,
		Build:    prep.version.Build,
	})
	if len(opts.TagIds) > 0 {
		if err := storeindex.AttachAppTags(&nextIdx, prep.appMeta.BundleId, opts.TagIds); err != nil {
			rawlog.Log("store-admin add ipa error=%s", fault.StoreInvalidTag)
			return wire.StoreOverview{}, fmt.Errorf("%w: %v", fault.StoreInvalidTag, err)
		}
		if appHasPublishedVersion(nextIdx, targetTag, prep.appMeta.BundleId) {
			diff.AppsUpdated = appendUniqueName(diff.AppsUpdated, prep.appMeta.BundleId)
		}
	}

	lk.rw.Lock()
	defer lk.rw.Unlock()
	if prep.iconName != "" && len(prep.iconPng) > 0 {
		iconPath := filepath.Join(storeDb.IconsDir(), prep.iconName)
		if _, statErr := os.Stat(iconPath); errors.Is(statErr, os.ErrNotExist) {
			if err := writeFileAtomic(iconPath, prep.iconPng); err != nil {
				return wire.StoreOverview{}, err
			}
			pending.IconsChanged = true
		}
	}

	if err := storeDb.UpsertVersionMeta(ctx, db.StoreVersionMeta{
		BundleId:   prep.appMeta.BundleId,
		CdHash:     prep.version.CdHash,
		AppId:      prep.appMeta.AppId,
		Name:       prep.appMeta.Name,
		ArtistName: prep.appMeta.ArtistName,
		ArtistId:   prep.appMeta.ArtistId,
		Icon:       prep.appMeta.Icon,
	}); err != nil {
		return wire.StoreOverview{}, err
	}

	pending.UploadAssets = appendUniqueName(pending.UploadAssets, prep.assetName)
	pending.DeleteAssets = removeStringItem(pending.DeleteAssets, prep.assetName)
	if err := saveLocalWorkingState(ctx, storeDb, nextIdx, diff, pending); err != nil {
		rawlog.Log("store-admin add ipa error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	keepStaged = true
	rawlog.Log("store-admin add ipa staged=true apps=%d pending_uploads=%d error=none", len(nextIdx.Apps), len(pending.UploadAssets))
	return s.overviewLocked(ctx, storeDb, owner, repo)
}

// RemoveVersion removes a version locally (deleting any staged .ipa or marking the remote asset for removal on PushDraft).
func (s *Service) RemoveVersion(ctx context.Context, owner, repo, bundleId, cdHash string) (wire.StoreOverview, error) {
	end := rawlog.Begin("store-admin remove version")
	defer end()
	if err := validateRepo(owner, repo); err != nil {
		return wire.StoreOverview{}, err
	}
	lk := s.repoLock(owner + "/" + repo)
	lk.mut.Lock()
	defer lk.mut.Unlock()
	lk.rw.Lock()
	defer lk.rw.Unlock()

	storeDb, err := s.openExistingDb(owner, repo)
	if err != nil {
		rawlog.Log("store-admin remove version error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	st, err := storeDb.LoadState(ctx)
	if err != nil {
		rawlog.Log("store-admin remove version error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	idx, diff, pending, _, err := s.loadLocalWorkingState(st, owner, repo)
	if err != nil {
		rawlog.Log("store-admin remove version error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}

	prevApp, _, hadPrevApp := storeindex.FindApp(idx, bundleId)

	var lookupErr error
	removed, ok := storeindex.RemoveVersion(&idx, bundleId, cdHash, func(v storeindex.Version) *storeindex.App {
		meta, found, err := storeDb.LookupVersionMeta(ctx, bundleId, v.CdHash)
		if err != nil {
			lookupErr = err
			return nil
		}
		if !found {
			return nil
		}
		return &storeindex.App{
			BundleId:   meta.BundleId,
			AppId:      meta.AppId,
			Name:       meta.Name,
			ArtistName: meta.ArtistName,
			ArtistId:   meta.ArtistId,
			Icon:       meta.Icon,
		}
	})
	if lookupErr != nil {
		rawlog.Log("store-admin remove version error=%s", faultOrError(lookupErr))
		return wire.StoreOverview{}, lookupErr
	}
	if !ok {
		rawlog.Log("store-admin remove version error=%s", fault.NotFound)
		return wire.StoreOverview{}, fault.NotFound
	}
	if hadPrevApp && prevApp.Icon != "" && !slices.Contains(storeindex.ReferencedIcons(idx), prevApp.Icon) {
		pending.IconsChanged = true
	}

	_, assetName, _ := strings.Cut(removed.File.Path, "/")
	isLocalStaged := assetName != "" && slices.Contains(pending.UploadAssets, assetName)
	isRemoteDraft := !isLocalStaged && st.DraftTag != "" && strings.HasPrefix(removed.File.Path, st.DraftTag+"/")
	switch {
	case isLocalStaged:
		pending.UploadAssets = removeStringItem(pending.UploadAssets, assetName)
		_ = os.Remove(filepath.Join(storeDb.IpaDir(), assetName))
		diff.Added = removeVersionRef(diff.Added, bundleId, removed.Version, removed.Build)
	case isRemoteDraft:
		if assetName != "" {
			pending.DeleteAssets = appendUniqueName(pending.DeleteAssets, assetName)
		}
		diff.Added = removeVersionRef(diff.Added, bundleId, removed.Version, removed.Build)
	default:
		diff.Removed = append(diff.Removed, storeindex.VersionRef{
			BundleId: bundleId,
			Version:  removed.Version,
			Build:    removed.Build,
		})
	}

	if err := saveLocalWorkingState(ctx, storeDb, idx, diff, pending); err != nil {
		rawlog.Log("store-admin remove version error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	rawlog.Log("store-admin remove version staged=true local=%t draft_asset=%t apps=%d error=none", isLocalStaged, isRemoteDraft, len(idx.Apps))
	return s.overviewLocked(ctx, storeDb, owner, repo)
}

// SaveTag creates or updates a public store tag and its app attachments in the current draft index.yaml.
func (s *Service) SaveTag(ctx context.Context, owner, repo string, req wire.StoreTagSaveRequest) (wire.StoreOverview, error) {
	end := rawlog.Begin("store-admin save tag")
	defer end()
	if err := validateRepo(owner, repo); err != nil {
		return wire.StoreOverview{}, err
	}
	lk := s.repoLock(owner + "/" + repo)
	lk.mut.Lock()
	defer lk.mut.Unlock()
	lk.rw.Lock()
	defer lk.rw.Unlock()

	storeDb, err := s.openExistingDb(owner, repo)
	if err != nil {
		rawlog.Log("store-admin save tag error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	st, err := storeDb.LoadState(ctx)
	if err != nil {
		rawlog.Log("store-admin save tag error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	idx, diff, pending, _, err := s.loadLocalWorkingState(st, owner, repo)
	if err != nil {
		rawlog.Log("store-admin save tag error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}

	var prevTag storeindex.Tag
	var hadPrev bool
	if strings.TrimSpace(req.Id) != "" {
		prevTag, _, hadPrev = storeindex.FindTag(idx, req.Id, "")
	}
	saved, err := storeindex.SaveTag(&idx, req.Id, req.Name, req.Color, req.Weight, req.Aliases, req.Apps)
	if err != nil {
		rawlog.Log("store-admin save tag error=%s", fault.StoreInvalidTag)
		return wire.StoreOverview{}, fmt.Errorf("%w: %v", fault.StoreInvalidTag, err)
	}
	if hadPrev && prevTag.Name != saved.Name {
		diff.TagsUpdated = removeStringItem(diff.TagsUpdated, prevTag.Name)
	}
	diff.TagsUpdated = appendUniqueName(diff.TagsUpdated, saved.Name)

	if err := saveLocalWorkingState(ctx, storeDb, idx, diff, pending); err != nil {
		rawlog.Log("store-admin save tag error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	rawlog.Log("store-admin save tag staged=true count=%d error=none", len(idx.Tags))
	return s.overviewLocked(ctx, storeDb, owner, repo)
}

// DeleteTag deletes a public tag from the draft index.yaml and strips it from all apps.
func (s *Service) DeleteTag(ctx context.Context, owner, repo, tagId string) (wire.StoreOverview, error) {
	end := rawlog.Begin("store-admin delete tag")
	defer end()
	if err := validateRepo(owner, repo); err != nil {
		return wire.StoreOverview{}, err
	}
	lk := s.repoLock(owner + "/" + repo)
	lk.mut.Lock()
	defer lk.mut.Unlock()
	lk.rw.Lock()
	defer lk.rw.Unlock()

	storeDb, err := s.openExistingDb(owner, repo)
	if err != nil {
		rawlog.Log("store-admin delete tag error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	st, err := storeDb.LoadState(ctx)
	if err != nil {
		rawlog.Log("store-admin delete tag error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	idx, diff, pending, _, err := s.loadLocalWorkingState(st, owner, repo)
	if err != nil {
		rawlog.Log("store-admin delete tag error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}

	removed, err := storeindex.DeleteTag(&idx, tagId)
	if err != nil {
		rawlog.Log("store-admin delete tag error=%s", fault.StoreInvalidTag)
		return wire.StoreOverview{}, fmt.Errorf("%w: %v", fault.StoreInvalidTag, err)
	}
	if st.LatestTag == "" {
		diff.TagsUpdated = removeStringItem(diff.TagsUpdated, removed.Name)
	} else {
		diff.TagsUpdated = appendUniqueName(diff.TagsUpdated, removed.Name)
	}

	if err := saveLocalWorkingState(ctx, storeDb, idx, diff, pending); err != nil {
		rawlog.Log("store-admin delete tag error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	rawlog.Log("store-admin delete tag staged=true count=%d error=none", len(idx.Tags))
	return s.overviewLocked(ctx, storeDb, owner, repo)
}

// UpdateApp updates manual display name (when non-empty), public tags, and private aliases for one app in the draft index.yaml.
func (s *Service) UpdateApp(ctx context.Context, owner, repo, bundleId string, req wire.StoreAppUpdateRequest) (wire.StoreOverview, error) {
	end := rawlog.Begin("store-admin update app")
	defer end()
	if err := validateRepo(owner, repo); err != nil {
		return wire.StoreOverview{}, err
	}
	lk := s.repoLock(owner + "/" + repo)
	lk.mut.Lock()
	defer lk.mut.Unlock()
	lk.rw.Lock()
	defer lk.rw.Unlock()

	storeDb, err := s.openExistingDb(owner, repo)
	if err != nil {
		rawlog.Log("store-admin update app error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	st, err := storeDb.LoadState(ctx)
	if err != nil {
		rawlog.Log("store-admin update app error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	idx, diff, pending, targetTag, err := s.loadLocalWorkingState(st, owner, repo)
	if err != nil {
		rawlog.Log("store-admin update app error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}

	if err := storeindex.UpdateAppMeta(&idx, bundleId, req.Name, req.Tags, req.Aliases); err != nil {
		rawlog.Log("store-admin update app error=%s", fault.StoreInvalidTag)
		return wire.StoreOverview{}, fmt.Errorf("%w: %v", fault.StoreInvalidTag, err)
	}
	if appHasPublishedVersion(idx, targetTag, bundleId) {
		diff.AppsUpdated = appendUniqueName(diff.AppsUpdated, bundleId)
	}

	if err := saveLocalWorkingState(ctx, storeDb, idx, diff, pending); err != nil {
		rawlog.Log("store-admin update app error=%s", faultOrError(err))
		return wire.StoreOverview{}, err
	}
	rawlog.Log("store-admin update app staged=true error=none")
	return s.overviewLocked(ctx, storeDb, owner, repo)
}

func decodePending(raw []byte) (localPendingState, error) {
	if len(raw) == 0 {
		return localPendingState{}, nil
	}
	var out localPendingState
	if err := json.Unmarshal(raw, &out); err != nil {
		return localPendingState{}, fmt.Errorf("storeadmin: decode pending state: %w", err)
	}
	return out, nil
}

func (s *Service) loadLocalWorkingState(st db.StoreAdminState, owner, repo string) (storeindex.Index, storeindex.ReleaseDiff, localPendingState, string, error) {
	idx, err := s.currentIndexOrEmpty(st, owner, repo)
	if err != nil {
		return storeindex.Index{}, storeindex.ReleaseDiff{}, localPendingState{}, "", err
	}
	var diff storeindex.ReleaseDiff
	if len(st.DiffJson) > 0 {
		if err := json.Unmarshal(st.DiffJson, &diff); err != nil {
			return storeindex.Index{}, storeindex.ReleaseDiff{}, localPendingState{}, "", fmt.Errorf("storeadmin: decode diff: %w", err)
		}
	}
	pending, err := decodePending(st.PendingJson)
	if err != nil {
		return storeindex.Index{}, storeindex.ReleaseDiff{}, localPendingState{}, "", err
	}

	targetTag := localWorkingTag(st, idx, s.now())
	oldDraft := ""
	switch {
	case st.DraftTag != "":
		oldDraft = st.DraftTag
	case st.LocalDirty && idx.ReleaseId != "" && idx.ReleaseId != st.LatestTag:
		oldDraft = idx.ReleaseId
	}
	storeindex.RetagDraft(&idx, oldDraft, targetTag)
	return idx, diff, pending, targetTag, nil
}

func saveLocalWorkingState(ctx context.Context, storeDb *db.StoreAdminDb, idx storeindex.Index, diff storeindex.ReleaseDiff, pending localPendingState) error {
	yamlBytes, err := storeindex.EncodeYaml(idx)
	if err != nil {
		return err
	}
	diffJson, err := json.Marshal(diff)
	if err != nil {
		return err
	}
	pendingJson, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	return storeDb.SaveLocalState(ctx, yamlBytes, diffJson, pendingJson, true)
}

func localWorkingTag(st db.StoreAdminState, idx storeindex.Index, now time.Time) string {
	if st.DraftTag != "" {
		return st.DraftTag
	}
	if st.LocalDirty && idx.ReleaseId != "" && idx.ReleaseId != st.LatestTag {
		return idx.ReleaseId
	}
	var published []string
	if st.LatestTag != "" {
		published = append(published, st.LatestTag)
	}
	return storeindex.NextReleaseId(now, published)
}

func clearStagedIpas(ipaDir string) {
	entries, err := os.ReadDir(ipaDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			_ = os.Remove(filepath.Join(ipaDir, entry.Name()))
		}
	}
}

func removeStringItem(items []string, target string) []string {
	for i, item := range items {
		if item == target {
			return slices.Delete(items, i, i+1)
		}
	}
	return items
}

func removeVersionRef(refs []storeindex.VersionRef, bundleId, version, build string) []storeindex.VersionRef {
	for i, r := range refs {
		if r.BundleId == bundleId && r.Version == version && r.Build == build {
			return slices.Delete(refs, i, i+1)
		}
	}
	return refs
}

func appendUniqueName(dst []string, name string) []string {
	if name == "" || slices.Contains(dst, name) {
		return dst
	}
	return append(dst, name)
}

func appHasPublishedVersion(idx storeindex.Index, draftTag, bundleId string) bool {
	app, _, found := storeindex.FindApp(idx, bundleId)
	if !found || draftTag == "" {
		return false
	}
	prefix := draftTag + "/"
	for _, ver := range app.Versions {
		if !strings.HasPrefix(ver.File.Path, prefix) {
			return true
		}
	}
	return false
}
