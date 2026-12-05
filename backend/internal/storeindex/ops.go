package storeindex

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// FindApp locates bundleId in a sorted idx.Apps slice using binary search.
func FindApp(idx Index, bundleId string) (App, int, bool) {
	pos, found := slices.BinarySearchFunc(idx.Apps, bundleId, func(a App, target string) int {
		return strings.Compare(a.BundleId, target)
	})
	if !found {
		return App{}, -1, false
	}
	return idx.Apps[pos], pos, true
}

// NextReleaseId returns the next YYYY-MM-DD-NNN tag for now.UTC() after publishedTags.
func NextReleaseId(now time.Time, publishedTags []string) string {
	prefix := now.UTC().Format("2006-01-02") + "-"
	maxSeq := 0
	for _, tag := range publishedTags {
		suffix, ok := strings.CutPrefix(tag, prefix)
		if !ok || len(suffix) == 0 {
			continue
		}
		n, err := strconv.Atoi(suffix)
		if err == nil && n > maxSeq {
			maxSeq = n
		}
	}
	return fmt.Sprintf("%s%03d", prefix, maxSeq+1)
}

// CanonicalAssetName returns the GitHub-safe IPA asset name <bundleId>-<version>-<build>-<sha256[:8]>.ipa,
// omitting <build> when it is empty or matches <version>.
func CanonicalAssetName(bundleId, version, build, sha256Hex string) string {
	prefix := sha256Hex
	if len(prefix) > assetHashPrefixLen {
		prefix = prefix[:assetHashPrefixLen]
	}
	bundleSeg := sanitizeAssetSegment(bundleId)
	verSeg := sanitizeAssetSegment(version)
	hashSeg := sanitizeAssetSegment(prefix)
	if strings.TrimSpace(build) == "" {
		return fmt.Sprintf("%s-%s-%s.ipa", bundleSeg, verSeg, hashSeg)
	}
	buildSeg := sanitizeAssetSegment(build)
	if buildSeg == verSeg {
		return fmt.Sprintf("%s-%s-%s.ipa", bundleSeg, verSeg, hashSeg)
	}
	return fmt.Sprintf("%s-%s-%s-%s.ipa", bundleSeg, verSeg, buildSeg, hashSeg)
}

// RetagDraft updates idx.ReleaseId, idx.Icons.Path, and draft version paths from oldReleaseId to newReleaseId.
func RetagDraft(idx *Index, oldReleaseId, newReleaseId string) {
	if idx == nil || newReleaseId == "" {
		return
	}
	idx.ReleaseId = newReleaseId
	if idx.Icons != nil {
		idx.Icons.Path = newReleaseId + "/" + IconsArchiveFilename
	}
	if oldReleaseId == "" || oldReleaseId == newReleaseId {
		return
	}
	oldPrefix := oldReleaseId + "/"
	newPrefix := newReleaseId + "/"
	for i := range idx.Apps {
		for j := range idx.Apps[i].Versions {
			if rest, ok := strings.CutPrefix(idx.Apps[i].Versions[j].File.Path, oldPrefix); ok {
				idx.Apps[i].Versions[j].File.Path = newPrefix + rest
			}
		}
	}
}

// CheckDuplicate checks whether a candidate build collides with idx by cdHash or (bundleId, version, build).
func CheckDuplicate(idx Index, bundleId, version, build, cdHash string, allowSameVersion bool) error {
	for _, app := range idx.Apps {
		for _, ver := range app.Versions {
			if ver.CdHash == cdHash {
				return &DuplicateError{
					Kind:     DuplicateCdHash,
					BundleId: app.BundleId,
					Existing: ver,
				}
			}
		}
	}
	if allowSameVersion {
		return nil
	}
	if app, _, found := FindApp(idx, bundleId); found {
		for _, ver := range app.Versions {
			if ver.Version == version && ver.Build == build {
				return &DuplicateError{
					Kind:     DuplicateVersion,
					BundleId: bundleId,
					Existing: ver,
				}
			}
		}
	}
	return nil
}

// UpsertVersion inserts ver into idx and keeps app-level metadata anchored to the newest version.
func UpsertVersion(idx *Index, appMeta App, ver Version) {
	if idx == nil {
		return
	}
	for i := range idx.Apps {
		if idx.Apps[i].BundleId != appMeta.BundleId {
			continue
		}
		app := &idx.Apps[i]
		app.Versions = append(app.Versions, ver)
		slices.SortFunc(app.Versions, compareVersionsNewestFirst)
		if app.Versions[0].CdHash == ver.CdHash {
			mergeAppMetadata(app, appMeta, true)
		} else {
			mergeAppMetadata(app, appMeta, false)
		}
		Canonicalize(idx)
		return
	}
	appMeta.Versions = []Version{ver}
	idx.Apps = append(idx.Apps, appMeta)
	Canonicalize(idx)
}

// RemoveVersion removes the version identified by (bundleId, cdHash), prunes empty apps,
// and refreshes app-level metadata via metaLookup when the newest version is removed.
func RemoveVersion(idx *Index, bundleId, cdHash string, metaLookup func(Version) *App) (removed Version, ok bool) {
	if idx == nil {
		return Version{}, false
	}
	for i := range idx.Apps {
		if idx.Apps[i].BundleId != bundleId {
			continue
		}
		app := &idx.Apps[i]
		verIdx := -1
		for j, v := range app.Versions {
			if v.CdHash == cdHash {
				verIdx = j
				removed = v
				break
			}
		}
		if verIdx < 0 {
			return Version{}, false
		}
		app.Versions = slices.Delete(app.Versions, verIdx, verIdx+1)
		if len(app.Versions) == 0 {
			idx.Apps = slices.Delete(idx.Apps, i, i+1)
			return removed, true
		}
		if verIdx == 0 && metaLookup != nil {
			if nextMeta := metaLookup(app.Versions[0]); nextMeta != nil {
				mergeAppMetadata(app, *nextMeta, true)
			}
		}
		return removed, true
	}
	return Version{}, false
}

// FindTag locates a public tag by UUID id (when non-empty) or by exact name.
func FindTag(idx Index, id, name string) (Tag, int, bool) {
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	for i, tag := range idx.Tags {
		if id != "" {
			if tag.Id == id {
				return tag, i, true
			}
			continue
		}
		if name != "" && tag.Name == name {
			return tag, i, true
		}
	}
	return Tag{}, -1, false
}

// SaveTag creates or updates a public store tag and syncs its membership across idx.Apps.
func SaveTag(idx *Index, id, name string, color TagColor, weight int, aliases []string, appBundleIds []string) (Tag, error) {
	if idx == nil {
		return Tag{}, nil
	}
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	if name == "" {
		return Tag{}, fmt.Errorf("storeindex: tag name is required")
	}
	if !ValidTagColor(color) {
		return Tag{}, fmt.Errorf("storeindex: invalid tag color %q", color)
	}
	if color == "" {
		color = TagColorBlue
	}

	targetIdx := -1
	if id != "" {
		_, pos, found := FindTag(*idx, id, "")
		if !found {
			return Tag{}, fmt.Errorf("storeindex: tag %q not found", id)
		}
		targetIdx = pos
	}
	for i, existing := range idx.Tags {
		if i != targetIdx && existing.Name == name {
			return Tag{}, fmt.Errorf("storeindex: tag %q already exists", name)
		}
	}

	appSet := make(map[string]bool, len(idx.Apps))
	for _, app := range idx.Apps {
		appSet[app.BundleId] = true
	}
	wantApps := make(map[string]bool, len(appBundleIds))
	for _, rawBid := range appBundleIds {
		bid := strings.TrimSpace(rawBid)
		if bid == "" {
			continue
		}
		if !appSet[bid] {
			return Tag{}, fmt.Errorf("storeindex: unknown bundleId %q", bid)
		}
		wantApps[bid] = true
	}

	var savedId string
	if targetIdx < 0 {
		savedId = NewTagId()
		idx.Tags = append(idx.Tags, Tag{
			Id:      savedId,
			Name:    name,
			Color:   color,
			Weight:  weight,
			Aliases: uniqueNonEmpty(aliases),
		})
	} else {
		tag := &idx.Tags[targetIdx]
		savedId = tag.Id
		tag.Name = name
		tag.Color = color
		tag.Weight = weight
		tag.Aliases = uniqueNonEmpty(aliases)
	}

	for i := range idx.Apps {
		app := &idx.Apps[i]
		hasTag := slices.Contains(app.Tags, savedId)
		if wantApps[app.BundleId] {
			if !hasTag {
				app.Tags = append(app.Tags, savedId)
			}
		} else if hasTag {
			app.Tags = removeExactString(app.Tags, savedId)
		}
	}

	Canonicalize(idx)
	saved, _, _ := FindTag(*idx, savedId, "")
	return saved, nil
}

// DeleteTag removes a public tag from idx.Tags and strips its id from every app.
func DeleteTag(idx *Index, id string) (Tag, error) {
	if idx == nil {
		return Tag{}, nil
	}
	id = strings.TrimSpace(id)
	removed, pos, found := FindTag(*idx, id, "")
	if !found {
		return Tag{}, fmt.Errorf("storeindex: tag %q not found", id)
	}
	idx.Tags = slices.Delete(idx.Tags, pos, pos+1)
	for i := range idx.Apps {
		idx.Apps[i].Tags = removeExactString(idx.Apps[i].Tags, removed.Id)
	}
	Canonicalize(idx)
	return removed, nil
}

// UpdateAppMeta updates an app's manual display name (when non-empty), public tags, and private search aliases.
func UpdateAppMeta(idx *Index, bundleId, name string, tagIds []string, aliases []string) error {
	if idx == nil {
		return nil
	}
	_, pos, found := FindApp(*idx, bundleId)
	if !found {
		return fmt.Errorf("storeindex: app %q not found", bundleId)
	}
	tagSet := make(map[string]bool, len(idx.Tags))
	for _, tag := range idx.Tags {
		tagSet[tag.Id] = true
	}
	cleanTags := uniqueNonEmpty(tagIds)
	for _, tid := range cleanTags {
		if !tagSet[tid] {
			return fmt.Errorf("storeindex: unknown tag id %q", tid)
		}
	}
	if trimmedName := strings.TrimSpace(name); trimmedName != "" {
		idx.Apps[pos].Name = trimmedName
	}
	idx.Apps[pos].Tags = cleanTags
	idx.Apps[pos].Aliases = uniqueNonEmpty(aliases)
	Canonicalize(idx)
	return nil
}

// AttachAppTags attaches one or more existing public tag IDs to bundleId without removing existing tags.
func AttachAppTags(idx *Index, bundleId string, tagIds []string) error {
	if idx == nil || len(tagIds) == 0 {
		return nil
	}
	_, pos, found := FindApp(*idx, bundleId)
	if !found {
		return fmt.Errorf("storeindex: app %q not found", bundleId)
	}
	tagSet := make(map[string]bool, len(idx.Tags))
	for _, tag := range idx.Tags {
		tagSet[tag.Id] = true
	}
	cleanTags := uniqueNonEmpty(tagIds)
	for _, tid := range cleanTags {
		if !tagSet[tid] {
			return fmt.Errorf("storeindex: unknown tag id %q", tid)
		}
	}
	idx.Apps[pos].Tags = appendUniqueStrings(idx.Apps[pos].Tags, cleanTags)
	Canonicalize(idx)
	return nil
}

// FormatChecksums formats standard SHA256SUMS lines sorted by filename.
func FormatChecksums(entries map[string]string) []byte {
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	slices.Sort(names)

	var b strings.Builder
	for _, name := range names {
		fmt.Fprintf(&b, "%s  %s\n", entries[name], name)
	}
	return []byte(b.String())
}

// FormatReleaseNotes formats concise technical English release notes for a draft or published release.
func FormatReleaseNotes(idx Index, diff ReleaseDiff) string {
	totalVersions := 0
	tagById := make(map[string]Tag, len(idx.Tags))
	for _, tag := range idx.Tags {
		tagById[tag.Id] = tag
	}
	tagsByBundle := make(map[string]string, len(idx.Apps))
	for _, app := range idx.Apps {
		totalVersions += len(app.Versions)
		if len(app.Tags) == 0 {
			continue
		}
		resolved := make([]Tag, 0, len(app.Tags))
		for _, tid := range app.Tags {
			if tag, ok := tagById[tid]; ok && tag.Name != "" {
				resolved = append(resolved, tag)
			}
		}
		if len(resolved) > 0 {
			slices.SortFunc(resolved, func(a, b Tag) int {
				if a.Weight != b.Weight {
					if b.Weight > a.Weight {
						return 1
					}
					return -1
				}
				return compareStringsFold(a.Name, b.Name)
			})
			names := make([]string, len(resolved))
			for i, tag := range resolved {
				names[i] = tag.Name
			}
			tagsByBundle[app.BundleId] = strings.Join(names, ", ")
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Release `%s` — %s (%s total).\n",
		idx.ReleaseId,
		pluralCount(len(idx.Apps), "app", "apps"),
		pluralCount(totalVersions, "version", "versions"),
	)
	if len(diff.Added) > 0 {
		b.WriteString("\n### Added\n")
		for _, line := range formatReleaseSectionLines(diff.Added, tagsByBundle) {
			fmt.Fprintf(&b, "- %s\n", line)
		}
	}
	if len(diff.Removed) > 0 {
		b.WriteString("\n### Removed\n")
		for _, line := range formatReleaseSectionLines(diff.Removed, tagsByBundle) {
			fmt.Fprintf(&b, "- %s\n", line)
		}
	}
	if len(diff.TagsUpdated) > 0 {
		b.WriteString("\n### Tags updated\n")
		tags := slices.Clone(diff.TagsUpdated)
		slices.SortFunc(tags, compareStringsFold)
		for _, name := range tags {
			fmt.Fprintf(&b, "- %s\n", name)
		}
	}
	if len(diff.AppsUpdated) > 0 {
		b.WriteString("\n### Apps updated\n")
		apps := slices.Clone(diff.AppsUpdated)
		slices.SortFunc(apps, compareStringsFold)
		for _, bundleId := range apps {
			fmt.Fprintf(&b, "- `%s`\n", bundleId)
		}
	}
	return b.String()
}

func pluralCount(count int, singular, plural string) string {
	if count == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", count, plural)
}

func formatReleaseSectionLines(refs []VersionRef, tagsByBundle map[string]string) []string {
	byBundle := make(map[string][]VersionRef)
	bundleIds := make([]string, 0)
	for _, ref := range refs {
		if _, exists := byBundle[ref.BundleId]; !exists {
			bundleIds = append(bundleIds, ref.BundleId)
		}
		byBundle[ref.BundleId] = append(byBundle[ref.BundleId], ref)
	}
	slices.SortFunc(bundleIds, func(a, b string) int {
		ta, tb := tagsByBundle[a], tagsByBundle[b]
		if (ta == "") != (tb == "") {
			if ta != "" {
				return -1
			}
			return 1
		}
		if c := compareStringsFold(ta, tb); c != 0 {
			return c
		}
		return compareStringsFold(a, b)
	})

	lines := make([]string, 0, len(bundleIds))
	for _, bundleId := range bundleIds {
		vers := slices.Clone(byBundle[bundleId])
		slices.SortFunc(vers, func(a, b VersionRef) int {
			if cmp := compareNatural(a.Version, b.Version); cmp != 0 {
				return cmp
			}
			return compareNatural(a.Build, b.Build)
		})
		parts := make([]string, len(vers))
		for i, ref := range vers {
			parts[i] = formatVersionTag(ref)
		}
		joined := strings.Join(parts, "; ")
		if tagLabel := tagsByBundle[bundleId]; tagLabel != "" {
			lines = append(lines, fmt.Sprintf("[%s]: `%s` %s", tagLabel, bundleId, joined))
		} else {
			lines = append(lines, fmt.Sprintf("`%s` %s", bundleId, joined))
		}
	}
	return lines
}

func formatVersionTag(ref VersionRef) string {
	ver := ref.Version
	if ver != "" && !strings.HasPrefix(ver, "v") && !strings.HasPrefix(ver, "V") {
		ver = "v" + ver
	}
	if ref.Build != "" && ref.Build != ref.Version {
		return fmt.Sprintf("%s (`%s`)", ver, ref.Build)
	}
	return ver
}

func compareStringsFold(a, b string) int {
	if c := strings.Compare(strings.ToLower(a), strings.ToLower(b)); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

func mergeAppMetadata(dst *App, src App, preferSrc bool) {
	if preferSrc {
		if src.Name != "" {
			dst.Name = src.Name
		}
		if src.AppId > 0 {
			dst.AppId = src.AppId
		}
		if src.ArtistName != "" {
			dst.ArtistName = src.ArtistName
		}
		if src.ArtistId > 0 {
			dst.ArtistId = src.ArtistId
		}
		if src.Icon != "" {
			dst.Icon = src.Icon
		}
		return
	}
	if dst.Name == "" && src.Name != "" {
		dst.Name = src.Name
	}
	if dst.AppId == 0 && src.AppId > 0 {
		dst.AppId = src.AppId
	}
	if dst.ArtistName == "" && src.ArtistName != "" {
		dst.ArtistName = src.ArtistName
	}
	if dst.ArtistId == 0 && src.ArtistId > 0 {
		dst.ArtistId = src.ArtistId
	}
	if dst.Icon == "" && src.Icon != "" {
		dst.Icon = src.Icon
	}
}

func removeExactString(items []string, target string) []string {
	var kept []string
	for _, item := range items {
		if item != target {
			kept = append(kept, item)
		}
	}
	return kept
}

func sanitizeAssetSegment(s string) string {
	var b strings.Builder
	prevDot := false
	for i := range len(s) {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
		if ok {
			b.WriteByte(c)
			prevDot = false
			continue
		}
		if !prevDot {
			b.WriteByte('.')
			prevDot = true
		}
	}
	out := strings.Trim(b.String(), ".-")
	if out == "" {
		return "unknown"
	}
	return out
}

func uniqueNonEmpty(items []string) []string {
	return appendUniqueStrings(nil, items)
}

func appendUniqueStrings(dst []string, items []string) []string {
	seen := make(map[string]bool, len(dst)+len(items))
	for _, item := range dst {
		seen[item] = true
	}
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		dst = append(dst, trimmed)
	}
	return dst
}
