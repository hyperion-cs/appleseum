// Package storeindex implements the appleseum-store v1 index, icon archive, and release metadata codecs.
package storeindex

import (
	"fmt"
	"slices"
)

const (
	FormatVersion        = uint64(1)
	IndexFilename        = "index.yaml"
	IndexArchiveFilename = "index.zip"
	IconsArchiveFilename = "icons.zip"
	ChecksumsFilename    = "SHA256SUMS"

	DefStoreId          = "hyperion-cs/appleseum-store"
	DefStoreName        = "Appleseum Store"
	DefStoreDescription = "Curated Apple-signed iOS/iPadOS apps in Appleseum format"
	DefStoreHomepage    = "https://github.com/hyperion-cs/appleseum-store"
	DefStoreFilesUrl    = "https://github.com/hyperion-cs/appleseum-store/releases/download"

	DuplicateCdHash  DuplicateKind = "cd_hash"
	DuplicateVersion DuplicateKind = "version"

	TagColorBlue   TagColor = "blue"
	TagColorPurple TagColor = "purple"
	TagColorGreen  TagColor = "green"
	TagColorAmber  TagColor = "amber"
	TagColorRed    TagColor = "red"
	TagColorGray   TagColor = "gray"
)

const (
	iconHashHexLen     = 16
	tagIdLen           = 36
	maxTagColorLen     = 32
	cdHashHexLen       = 40
	sha256HexLen       = 64
	assetHashPrefixLen = 8
	maxIndexYamlBytes  = 33_554_432
	maxIconFileBytes   = 2_097_152
	maxIconsEntries    = 50_000
	maxIconsTotalBytes = 134_217_728
	deterministicYear  = 1_980
)

// DuplicateKind classifies why a candidate IPA collides with an existing store version.
type DuplicateKind string

// TagColor names a theme-aware visual badge color token for public store tags.
type TagColor string

// TagColors enumerates all supported public tag colors in palette order.
var TagColors = []TagColor{
	TagColorBlue,
	TagColorPurple,
	TagColorGreen,
	TagColorAmber,
	TagColorRed,
	TagColorGray,
}

// ValidTagColor reports whether color is empty or one of the supported TagColors.
func ValidTagColor(color TagColor) bool {
	if color == "" {
		return true
	}
	return slices.Contains(TagColors, color)
}

// NormalizeTagColor returns a supported TagColor, defaulting empty or unknown values to TagColorBlue.
func NormalizeTagColor(color TagColor) TagColor {
	if slices.Contains(TagColors, color) {
		return color
	}
	return TagColorBlue
}

// Index is the root structure of index.yaml (version 1).
type Index struct {
	Version   uint64     `yaml:"version" json:"version"`
	Store     StoreMeta  `yaml:"store" json:"store"`
	ReleaseId string     `yaml:"releaseId" json:"releaseId"`
	Icons     *AssetFile `yaml:"icons,omitempty" json:"icons,omitempty"`
	Tags      []Tag      `yaml:"tags,omitempty" json:"tags,omitempty"`
	Apps      []App      `yaml:"apps" json:"apps"`
}

// StoreMeta describes the store identity and file download root.
type StoreMeta struct {
	Id          string `yaml:"id" json:"id"`
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Homepage    string `yaml:"homepage,omitempty" json:"homepage,omitempty"`
	FilesUrl    string `yaml:"filesUrl" json:"filesUrl"`
}

// AssetFile describes one downloadable release asset relative to store.filesUrl.
type AssetFile struct {
	Path   string `yaml:"path" json:"path"`
	Size   uint64 `yaml:"size" json:"size"`
	Sha256 string `yaml:"sha256" json:"sha256"`
}

// Tag describes a public user-visible tag with an optional palette color, sort weight, and hidden search aliases.
type Tag struct {
	Id      string   `yaml:"id" json:"id"`
	Name    string   `yaml:"name" json:"name"`
	Color   TagColor `yaml:"color,omitempty" json:"color,omitempty"`
	Weight  int      `yaml:"weight,omitempty" json:"weight,omitempty"`
	Aliases []string `yaml:"aliases,omitempty" json:"aliases,omitempty"`
}

// App describes one bundle identifier, its public tags, private aliases, and available versions.
type App struct {
	BundleId   string    `yaml:"bundleId" json:"bundleId"`
	AppId      uint64    `yaml:"appId,omitempty" json:"appId,omitempty"`
	Name       string    `yaml:"name" json:"name"`
	ArtistName string    `yaml:"artistName,omitempty" json:"artistName,omitempty"`
	ArtistId   uint64    `yaml:"artistId,omitempty" json:"artistId,omitempty"`
	Icon       string    `yaml:"icon,omitempty" json:"icon,omitempty"`
	Tags       []string  `yaml:"tags,omitempty" json:"tags,omitempty"`
	Aliases    []string  `yaml:"aliases,omitempty" json:"aliases,omitempty"`
	Versions   []Version `yaml:"versions" json:"versions"`
}

// Version describes one Apple-signed IPA build of an App.
type Version struct {
	Version    string    `yaml:"version" json:"version"`
	Build      string    `yaml:"build" json:"build"`
	MinOs      string    `yaml:"minOs,omitempty" json:"minOs,omitempty"`
	ReleasedAt string    `yaml:"releasedAt,omitempty" json:"releasedAt,omitempty"`
	CdHash     string    `yaml:"cdHash" json:"cdHash"`
	File       AssetFile `yaml:"file" json:"file"`
}

// VersionRef identifies an app version in release notes.
type VersionRef struct {
	BundleId string `json:"bundleId"`
	Version  string `json:"version"`
	Build    string `json:"build"`
}

// ReleaseDiff summarizes changes included in a draft or published release.
type ReleaseDiff struct {
	Added       []VersionRef `json:"added,omitempty"`
	Removed     []VersionRef `json:"removed,omitempty"`
	TagsUpdated []string     `json:"tagsUpdated,omitempty"`
	AppsUpdated []string     `json:"appsUpdated,omitempty"`
}

// DuplicateError reports that a candidate IPA duplicates an existing store version.
type DuplicateError struct {
	Kind     DuplicateKind
	BundleId string
	Existing Version
}

// ValidCdHash reports whether s is a lowercase 40-character hex CodeDirectory hash.
func ValidCdHash(s string) bool {
	return isLowerHex(s, cdHashHexLen)
}

// Clone returns a deep copy of idx so callers can mutate apps, versions, and tags safely.
func (idx Index) Clone() Index {
	out := idx
	if idx.Icons != nil {
		icons := *idx.Icons
		out.Icons = &icons
	}
	if idx.Tags != nil {
		out.Tags = make([]Tag, len(idx.Tags))
		for i, tag := range idx.Tags {
			tag.Aliases = slices.Clone(tag.Aliases)
			out.Tags[i] = tag
		}
	}
	if idx.Apps != nil {
		out.Apps = make([]App, len(idx.Apps))
		for i, a := range idx.Apps {
			a.Tags = slices.Clone(a.Tags)
			a.Aliases = slices.Clone(a.Aliases)
			a.Versions = slices.Clone(a.Versions)
			out.Apps[i] = a
		}
	}
	return out
}

// Error returns a concise description of the version collision.
func (e *DuplicateError) Error() string {
	return fmt.Sprintf("duplicate %s for %s: existing %s (%s), cdHash %s", e.Kind, e.BundleId, e.Existing.Version, e.Existing.Build, e.Existing.CdHash)
}
