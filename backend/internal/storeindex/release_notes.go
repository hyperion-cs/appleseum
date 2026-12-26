package storeindex

import (
	"fmt"
	"slices"
	"strings"
)

// FormatReleaseNotes formats concise technical English release notes for a draft or published release.
func FormatReleaseNotes(idx Index, latest *Index, diff ReleaseDiff) string {
	totalVersions := 0
	productById := make(map[string]Product, len(idx.Products))
	if latest != nil {
		for _, prod := range latest.Products {
			productById[prod.Id] = prod
		}
	}
	for _, prod := range idx.Products {
		productById[prod.Id] = prod
	}

	labelsByBundle := make(map[string]string, len(idx.Bundles))
	activeBundles := make(map[string]bool, len(idx.Bundles))
	for _, b := range idx.Bundles {
		totalVersions += len(b.Versions)
		activeBundles[b.Id] = true
		if label := formatBundleContextLabel(b, productById); label != "" {
			labelsByBundle[b.Id] = label
		}
	}
	if latest != nil {
		for _, b := range latest.Bundles {
			if activeBundles[b.Id] {
				continue
			}
			if label := formatBundleContextLabel(b, productById); label != "" {
				labelsByBundle[b.Id] = label
			}
		}
	}

	addedSet := toStringSet(diff.BundlesAdded)
	updatedSet := toStringSet(diff.BundlesUpdated)
	removedSet := toStringSet(diff.BundlesRemoved)
	metaUpdatedSet := updatedBundleMetaSet(idx, latest, updatedSet)

	addedByBundle, updatedAddedByBundle, addedVersionCount, updatedAddedCount := partitionVersionRefs(diff.Added, updatedSet, addedSet)
	removedByBundle, updatedRemovedByBundle, removedVersionCount, updatedRemovedCount := partitionVersionRefs(diff.Removed, updatedSet, removedSet)

	var b strings.Builder
	fmt.Fprintf(&b, "Release `%s` — %s (%s total).\n",
		idx.ReleaseId,
		pluralCount(len(idx.Bundles), "bundle", "bundles"),
		pluralCount(totalVersions, "version", "versions"),
	)
	writeBundleVersionSection(&b, "Bundles added", addedSet, addedByBundle, addedVersionCount, labelsByBundle)
	if len(updatedSet) > 0 {
		bundleIds := sortedSetKeys(updatedSet, labelsByBundle)
		var versionParts []string
		if updatedAddedCount > 0 {
			versionParts = append(versionParts, "+"+pluralCount(updatedAddedCount, "version", "versions"))
		}
		if updatedRemovedCount > 0 {
			versionParts = append(versionParts, "-"+pluralCount(updatedRemovedCount, "version", "versions"))
		}
		if len(versionParts) > 0 {
			fmt.Fprintf(&b, "\n### Bundles updated — %s (%s)\n",
				pluralCount(len(bundleIds), "bundle", "bundles"),
				strings.Join(versionParts, ", "),
			)
		} else {
			fmt.Fprintf(&b, "\n### Bundles updated — %s\n", pluralCount(len(bundleIds), "bundle", "bundles"))
		}
		for _, bundleId := range bundleIds {
			fmt.Fprintf(&b, "- %s\n", formatUpdatedBundleLine(bundleId, updatedAddedByBundle[bundleId], updatedRemovedByBundle[bundleId], metaUpdatedSet[bundleId], labelsByBundle))
		}
	}
	writeBundleVersionSection(&b, "Bundles removed", removedSet, removedByBundle, removedVersionCount, labelsByBundle)
	writeReleaseListSection(&b, "Products added", "product", "products", diff.ProductsAdded)
	writeReleaseListSection(&b, "Products updated", "product", "products", diff.ProductsUpdated)
	writeReleaseListSection(&b, "Products removed", "product", "products", diff.ProductsRemoved)
	writeReleaseListSection(&b, "Categories added", "category", "categories", diff.CategoriesAdded)
	writeReleaseListSection(&b, "Categories updated", "category", "categories", diff.CategoriesUpdated)
	writeReleaseListSection(&b, "Categories removed", "category", "categories", diff.CategoriesRemoved)
	writeReleaseListSection(&b, "Tags added", "tag", "tags", diff.TagsAdded)
	writeReleaseListSection(&b, "Tags updated", "tag", "tags", diff.TagsUpdated)
	writeReleaseListSection(&b, "Tags removed", "tag", "tags", diff.TagsRemoved)
	return b.String()
}

func toStringSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[item] = true
	}
	return out
}

func updatedBundleMetaSet(idx Index, latest *Index, updatedSet map[string]bool) map[string]bool {
	if latest == nil || len(updatedSet) == 0 {
		return nil
	}
	latestBundles := make(map[string]Bundle, len(latest.Bundles))
	for _, b := range latest.Bundles {
		if updatedSet[b.Id] {
			latestBundles[b.Id] = b
		}
	}
	if len(latestBundles) == 0 {
		return nil
	}
	catRenames := detectCategoryRenames(latest, idx)
	out := make(map[string]bool)
	for _, b := range idx.Bundles {
		if prev, ok := latestBundles[b.Id]; ok && bundleMetaChanged(prev, b, catRenames) {
			out[b.Id] = true
		}
	}
	return out
}

func partitionVersionRefs(refs []VersionRef, updatedSet, fallbackSet map[string]bool) (fallbackByBundle, updatedByBundle map[string][]VersionRef, fallbackCount, updatedCount int) {
	fallbackByBundle = make(map[string][]VersionRef)
	updatedByBundle = make(map[string][]VersionRef)
	for _, ref := range refs {
		if updatedSet[ref.BundleId] {
			updatedByBundle[ref.BundleId] = append(updatedByBundle[ref.BundleId], ref)
			updatedCount++
		} else {
			fallbackByBundle[ref.BundleId] = append(fallbackByBundle[ref.BundleId], ref)
			fallbackSet[ref.BundleId] = true
			fallbackCount++
		}
	}
	return fallbackByBundle, updatedByBundle, fallbackCount, updatedCount
}

func writeBundleVersionSection(b *strings.Builder, heading string, bundleSet map[string]bool, refsByBundle map[string][]VersionRef, versionCount int, labelsByBundle map[string]string) {
	if len(bundleSet) == 0 {
		return
	}
	bundleIds := sortedSetKeys(bundleSet, labelsByBundle)
	if versionCount > 0 {
		fmt.Fprintf(b, "\n### %s — %s (%s)\n",
			heading,
			pluralCount(len(bundleIds), "bundle", "bundles"),
			pluralCount(versionCount, "version", "versions"),
		)
	} else {
		fmt.Fprintf(b, "\n### %s — %s\n", heading, pluralCount(len(bundleIds), "bundle", "bundles"))
	}
	for _, bundleId := range bundleIds {
		fmt.Fprintf(b, "- %s\n", formatBundleVersionLine(bundleId, refsByBundle[bundleId], labelsByBundle))
	}
}

func sortedSetKeys(set map[string]bool, labelsByBundle map[string]string) []string {
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sortBundlesByLabel(out, labelsByBundle)
	return out
}

func formatBundlePrefix(bundleId string, labelsByBundle map[string]string) string {
	if label := labelsByBundle[bundleId]; label != "" {
		return fmt.Sprintf("\\[%s]: `%s`", label, bundleId)
	}
	return fmt.Sprintf("`%s`", bundleId)
}

func sortVersionRefs(refs []VersionRef) []VersionRef {
	vers := slices.Clone(refs)
	slices.SortFunc(vers, func(a, b VersionRef) int {
		if cmp := compareNatural(a.Version, b.Version); cmp != 0 {
			return cmp
		}
		return compareNatural(a.Build, b.Build)
	})
	return vers
}

func formatBundleVersionLine(bundleId string, refs []VersionRef, labelsByBundle map[string]string) string {
	prefix := formatBundlePrefix(bundleId, labelsByBundle)
	if len(refs) == 0 {
		return prefix
	}
	vers := sortVersionRefs(refs)
	parts := make([]string, len(vers))
	for i, ref := range vers {
		parts[i] = formatVersionTag(ref)
	}
	return prefix + " " + strings.Join(parts, "; ")
}

func formatUpdatedBundleLine(bundleId string, added, removed []VersionRef, metaChanged bool, labelsByBundle map[string]string) string {
	prefix := formatBundlePrefix(bundleId, labelsByBundle)
	details := make([]string, 0, len(added)+len(removed))
	for _, ref := range sortVersionRefs(added) {
		if tag := formatVersionTag(ref); tag != "" {
			details = append(details, "+"+tag)
		}
	}
	for _, ref := range sortVersionRefs(removed) {
		if tag := formatVersionTag(ref); tag != "" {
			details = append(details, "-"+tag)
		}
	}
	if len(details) == 0 {
		return prefix + " (metadata)"
	}
	if metaChanged {
		return prefix + " " + strings.Join(details, "; ") + "; metadata"
	}
	return prefix + " " + strings.Join(details, "; ")
}

func formatBundleContextLabel(b Bundle, productById map[string]Product) string {
	if prod, ok := productById[b.ProductId]; ok {
		return prod.Name
	}
	return ""
}

func sortBundlesByLabel(bundleIds []string, labelsByBundle map[string]string) {
	slices.SortFunc(bundleIds, func(a, b string) int {
		la, lb := labelsByBundle[a], labelsByBundle[b]
		if (la == "") != (lb == "") {
			if la != "" {
				return -1
			}
			return 1
		}
		if c := compareStringsFold(la, lb); c != 0 {
			return c
		}
		return compareStringsFold(a, b)
	})
}

func uniqueSortedStrings(values []string) []string {
	out := slices.Clone(values)
	slices.SortFunc(out, compareStringsFold)
	return slices.Compact(out)
}

func writeReleaseListSection(b *strings.Builder, heading, singular, plural string, names []string) {
	if len(names) == 0 {
		return
	}
	items := uniqueSortedStrings(names)
	fmt.Fprintf(b, "\n### %s — %s\n", heading, pluralCount(len(items), singular, plural))
	for _, name := range items {
		fmt.Fprintf(b, "- %s\n", name)
	}
}

func pluralCount(count int, singular, plural string) string {
	if count == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", count, plural)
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
