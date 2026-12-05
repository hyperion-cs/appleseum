package wire

import (
	"strings"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/storeindex"
)

const (
	StoreTokenNone StoreTokenSource = "none"
	StoreTokenDb   StoreTokenSource = "db"
	StoreTokenEnv  StoreTokenSource = "env"

	StoreAddSyncing   StoreAddStage = "syncing"
	StoreAddPreparing StoreAddStage = "preparing"
	StoreAddUploading StoreAddStage = "uploading"
	StoreAddUpdating  StoreAddStage = "updating"
	StoreAddDone      StoreAddStage = "done"
)

const (
	maxStoreTokenInputBytes = 4_096
	maxStoreRepoPartBytes   = 100
	maxTagAliasesCount      = 64
	maxTagAppsCount         = 512
	maxTagWeight            = 1_000_000
	maxAppTagsCount         = 32
	maxAppAliasesCount      = 64
)

// StoreTokenSource identifies where the active GitHub token for a store comes from.
type StoreTokenSource string

// StoreTokenSources enumerates valid StoreTokenSource values for schema generation.
var StoreTokenSources = []StoreTokenSource{StoreTokenNone, StoreTokenDb, StoreTokenEnv}

// StoreRepoRef identifies a GitHub repository in owner/repo form.
type StoreRepoRef struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
}

// Validate checks owner and repo path segments.
func (r StoreRepoRef) Validate() error {
	if !ValidRepoPart(r.Owner) || !ValidRepoPart(r.Repo) {
		return fault.InvalidRequest
	}
	return nil
}

// ValidRepoPart reports whether s is a safe single GitHub owner or repository name segment.
func ValidRepoPart(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > maxStoreRepoPartBytes {
		return false
	}
	for i := range len(s) {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

// StoreRepoSummary summarizes one configured store workspace.
type StoreRepoSummary struct {
	Owner           string           `json:"owner"`
	Repo            string           `json:"repo"`
	Id              string           `json:"id"`
	HasToken        bool             `json:"hasToken"`
	TokenSource     StoreTokenSource `json:"tokenSource"`
	ReleaseId       string           `json:"releaseId"`
	HasDraft        bool             `json:"hasDraft"`
	HasLocalChanges bool             `json:"hasLocalChanges"`
	PendingUploads  int              `json:"pendingUploads"`
	SyncedAt        string           `json:"syncedAt"`
}

// StoreList lists configured store workspaces and the default repository slug.
type StoreList struct {
	Stores  []StoreRepoSummary `json:"stores"`
	DefRepo string             `json:"defRepo"`
}

// StoreTokenRequest submits a GitHub Fine-grained PAT to store encrypted for a repo.
type StoreTokenRequest struct {
	Token string `json:"token"`
}

// Validate checks the submitted token length and absence of control characters.
func (r StoreTokenRequest) Validate() error {
	trimmed := strings.TrimSpace(r.Token)
	if trimmed == "" || !Text(trimmed, maxStoreTokenInputBytes) {
		return fault.InvalidRequest
	}
	return nil
}

// StoreTokenCheckResult reports token authentication and write-permission status for a repo.
type StoreTokenCheckResult struct {
	Ok       bool   `json:"ok"`
	CanWrite bool   `json:"canWrite"`
	Login    string `json:"login"`
	Error    string `json:"error,omitempty"`
}

// StoreOverview represents the synced store state for the admin UI without ever exposing secrets.
type StoreOverview struct {
	Owner             string                 `json:"owner"`
	Repo              string                 `json:"repo"`
	HasToken          bool                   `json:"hasToken"`
	TokenSource       StoreTokenSource       `json:"tokenSource"`
	HasDraft          bool                   `json:"hasDraft"`
	HasLocalChanges   bool                   `json:"hasLocalChanges"`
	PendingUploads    int                    `json:"pendingUploads"`
	DraftReleaseId    string                 `json:"draftReleaseId"`
	DraftTag          string                 `json:"draftTag"`
	DraftUrl          string                 `json:"draftUrl,omitempty"`
	LatestTag         string                 `json:"latestTag"`
	LatestUrl         string                 `json:"latestUrl,omitempty"`
	SyncedAt          string                 `json:"syncedAt"`
	ReleaseNotes      string                 `json:"releaseNotes"`
	Diff              storeindex.ReleaseDiff `json:"diff"`
	Index             *storeindex.Index      `json:"index"`
	DraftVersionPaths []string               `json:"draftVersionPaths"`
}

// StoreCheckResult summarizes validation checks for a candidate IPA.
type StoreCheckResult struct {
	Valid         bool                     `json:"valid"`
	BundleId      string                   `json:"bundleId"`
	AppId         uint64                   `json:"appId"`
	Name          string                   `json:"name"`
	ArtistName    string                   `json:"artistName"`
	DeveloperUrl  string                   `json:"developerUrl,omitempty"`
	Version       string                   `json:"version"`
	Build         string                   `json:"build"`
	MinOs         string                   `json:"minOs"`
	ReleasedAt    string                   `json:"releasedAt,omitempty"`
	CdHash        string                   `json:"cdHash"`
	Size          uint64                   `json:"size"`
	Errors        []string                 `json:"errors"`
	Warnings      []string                 `json:"warnings"`
	DuplicateKind storeindex.DuplicateKind `json:"duplicateKind,omitempty"`
	NeedsRepack   bool                     `json:"needsRepack"`
}

// StoreAddOptions configures adding a candidate IPA to the store draft release.
type StoreAddOptions struct {
	TagIds           []string `json:"tagIds,omitempty"`
	AllowSameVersion bool     `json:"allowSameVersion,omitempty"`
}

// Validate checks optional attached tag identifiers.
func (o StoreAddOptions) Validate() error {
	if len(o.TagIds) > maxAppTagsCount {
		return fault.InvalidRequest
	}
	for _, tid := range o.TagIds {
		if !storeindex.ValidTagId(tid) {
			return fault.InvalidRequest
		}
	}
	return nil
}

// StoreTagSaveRequest creates or updates a public tag and its attached apps.
type StoreTagSaveRequest struct {
	Id      string              `json:"id,omitempty"`
	Name    string              `json:"name"`
	Color   storeindex.TagColor `json:"color"`
	Weight  int                 `json:"weight"`
	Aliases []string            `json:"aliases"`
	Apps    []string            `json:"apps"`
}

// Validate checks tag identifier/name, palette color, weight bounds, bundle identifiers, and alias bounds.
func (r StoreTagSaveRequest) Validate() error {
	name := strings.TrimSpace(r.Name)
	if (r.Id != "" && !storeindex.ValidTagId(r.Id)) ||
		name == "" || !Text(name, maxNameLength) ||
		!storeindex.ValidTagColor(r.Color) ||
		r.Weight < -maxTagWeight || r.Weight > maxTagWeight ||
		len(r.Apps) > maxTagAppsCount || len(r.Aliases) > maxTagAliasesCount {
		return fault.InvalidRequest
	}
	for _, bid := range r.Apps {
		if !validBundleId(bid) {
			return fault.InvalidRequest
		}
	}
	for _, alias := range r.Aliases {
		if !Text(alias, maxNameLength) {
			return fault.InvalidRequest
		}
	}
	return nil
}

// StoreAppUpdateRequest updates manual display name (when non-empty), public tag references, and private search aliases for one app.
type StoreAppUpdateRequest struct {
	Name    string   `json:"name,omitempty"`
	Tags    []string `json:"tags"`
	Aliases []string `json:"aliases"`
}

// Validate checks app display name (if provided), public tag identifiers, and private alias bounds.
func (r StoreAppUpdateRequest) Validate() error {
	if r.Name != "" {
		trimmed := strings.TrimSpace(r.Name)
		if trimmed == "" || !Text(trimmed, maxNameLength) {
			return fault.InvalidRequest
		}
	}
	if len(r.Tags) > maxAppTagsCount || len(r.Aliases) > maxAppAliasesCount {
		return fault.InvalidRequest
	}
	for _, tid := range r.Tags {
		if !storeindex.ValidTagId(tid) {
			return fault.InvalidRequest
		}
	}
	for _, alias := range r.Aliases {
		if !Text(alias, maxNameLength) {
			return fault.InvalidRequest
		}
	}
	return nil
}

// StorePublishResult summarizes the newly published GitHub release.
type StorePublishResult struct {
	ReleaseId string `json:"releaseId"`
	Url       string `json:"url"`
}

// StoreAddStage identifies the server-side phase while adding an IPA to a store draft release.
type StoreAddStage string

// StoreAddStages enumerates valid StoreAddStage values for schema generation.
var StoreAddStages = []StoreAddStage{StoreAddSyncing, StoreAddPreparing, StoreAddUploading, StoreAddUpdating, StoreAddDone}

// StoreAddEvent streams server-side stage and byte progress while adding or pushing IPAs.
type StoreAddEvent struct {
	Stage     StoreAddStage  `json:"stage"`
	Progress  int            `json:"progress"`
	Sent      int64          `json:"sent,omitempty"`
	Total     int64          `json:"total,omitempty"`
	FileIndex int            `json:"fileIndex,omitempty"`
	FileCount int            `json:"fileCount,omitempty"`
	Overview  *StoreOverview `json:"overview,omitempty"`
	Error     fault.Code     `json:"error,omitempty"`
}
