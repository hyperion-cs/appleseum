package wire

import (
	"strings"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/storeindex"
)

// StoreSourceInfo describes one configured store catalog source and its sync status.
type StoreSourceInfo struct {
	Id          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Homepage    string     `json:"homepage"`
	ReleaseId   string     `json:"releaseId"`
	SyncedAt    string     `json:"syncedAt"`
	Syncing     bool       `json:"syncing"`
	Error       fault.Code `json:"error"`
	AppCount    int        `json:"appCount"`
}

// StoreListResult lists configured store sources and the default store identifier.
type StoreListResult struct {
	Stores   []StoreSourceInfo `json:"stores"`
	DefStore string            `json:"defStore"`
}

// StoreTag describes one public tag attached to a store catalog item or detail view.
type StoreTag struct {
	Id     string              `json:"id"`
	Name   string              `json:"name"`
	Color  storeindex.TagColor `json:"color"`
	Weight int                 `json:"weight"`
}

// StoreCatalogItem describes one app entry in a store catalog page.
type StoreCatalogItem struct {
	Cursor       string     `json:"cursor"`
	Id           string     `json:"id"`
	BundleId     string     `json:"bundleId"`
	AppId        string     `json:"appId"`
	Name         string     `json:"name"`
	ArtistName   string     `json:"artistName"`
	Icon         string     `json:"icon"`
	Tags         []StoreTag `json:"tags"`
	Version      string     `json:"version"`
	Build        string     `json:"build"`
	MinimumOs    string     `json:"minimumOs"`
	ReleasedAt   string     `json:"releasedAt"`
	Size         int64      `json:"size"`
	VersionCount int        `json:"versionCount"`
	InLibrary    bool       `json:"inLibrary"`
}

// StoreCatalogPage is one cursor page of store catalog items.
type StoreCatalogPage = Page[StoreCatalogItem]

// StoreVersionOption describes one downloadable build of a store app.
type StoreVersionOption struct {
	Version    string `json:"version"`
	Build      string `json:"build"`
	MinimumOs  string `json:"minimumOs"`
	ReleasedAt string `json:"releasedAt"`
	CdHash     string `json:"cdHash"`
	Sha256     string `json:"sha256"`
	FilePath   string `json:"filePath"`
	Size       int64  `json:"size"`
	InLibrary  bool   `json:"inLibrary"`
	Latest     bool   `json:"latest"`
}

// StoreAppVersions lists all available versions of one store app.
type StoreAppVersions struct {
	BundleId     string               `json:"bundleId"`
	AppId        string               `json:"appId"`
	Name         string               `json:"name"`
	ArtistName   string               `json:"artistName"`
	DeveloperUrl string               `json:"developerUrl"`
	Icon         string               `json:"icon"`
	Tags         []StoreTag           `json:"tags"`
	Aliases      []string             `json:"aliases"`
	Versions     []StoreVersionOption `json:"versions"`
}

// StoreVersionsRequest asks for available versions of selected bundle identifiers.
type StoreVersionsRequest struct {
	StoreId string   `json:"storeId"`
	Ids     []string `json:"ids"`
}

// Validate checks the store identifier and distinct bundle identifiers.
func (r StoreVersionsRequest) Validate() error {
	if !validOptionalStoreId(r.StoreId) || len(r.Ids) == 0 || !distinctBundleIds(r.Ids) {
		return fault.InvalidRequest
	}
	return nil
}

// StoreVersionsResult returns versions for the requested store apps.
type StoreVersionsResult struct {
	Apps []StoreAppVersions `json:"apps"`
}

// StoreDownloadVersion selects a specific build by CdHash for one app.
type StoreDownloadVersion struct {
	BundleId string `json:"bundleId"`
	CdHash   string `json:"cdHash"`
}

// StoreDownloadRequest queues selected store apps (optionally pinning specific builds).
type StoreDownloadRequest struct {
	StoreId   string                 `json:"storeId"`
	Selection Selection              `json:"selection"`
	Versions  []StoreDownloadVersion `json:"versions"`
}

// Validate checks the store identifier, selection, and optional version overrides.
func (r StoreDownloadRequest) Validate() error {
	if !validOptionalStoreId(r.StoreId) {
		return fault.InvalidRequest
	}
	if err := r.Selection.For(StoreTable); err != nil {
		return err
	}
	if len(r.Versions) > MaxSelectionSize || r.Selection.Filter != nil && len(r.Versions) > 0 {
		return fault.InvalidRequest
	}
	seen := make(map[string]bool, len(r.Versions))
	for _, v := range r.Versions {
		if !validBundleId(v.BundleId) || !validCdHash(v.CdHash) || seen[v.BundleId] {
			return fault.InvalidRequest
		}
		seen[v.BundleId] = true
	}
	return nil
}

// StoreRefreshRequest forces an index refresh for the selected store (or the default store when empty).
type StoreRefreshRequest struct {
	StoreId string `json:"storeId"`
}

// Validate checks the optional store identifier.
func (r StoreRefreshRequest) Validate() error {
	return invalid(validOptionalStoreId(r.StoreId))
}

// ValidStoreId reports whether value is a canonical owner/repo store identifier.
func ValidStoreId(value string) bool {
	owner, repo, ok := strings.Cut(value, "/")
	return ok && ValidRepoPart(owner) && ValidRepoPart(repo)
}

func validOptionalStoreId(value string) bool {
	return value == "" || ValidStoreId(value)
}

func validCdHash(value string) bool {
	return storeindex.ValidCdHash(value)
}
