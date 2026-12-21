package wire

type HostingItem struct {
	Id         string `json:"id"`
	Name       string `json:"name"`
	Icon       string `json:"icon"`
	ProductId  string `json:"productId"`
	BundleName string `json:"bundleName"`
	BundleIcon string `json:"bundleIcon"`
	Version    string `json:"version"`
	MinimumOs  string `json:"minimumOs"`
	ReleasedAt string `json:"releasedAt"`
}

type Hosting struct {
	Cursor        string        `json:"cursor"`
	Owner         string        `json:"owner"`
	TargetDsid    string        `json:"targetDsid"`
	TargetAccount string        `json:"targetAccount"`
	AutoStop      bool          `json:"autoStop"`
	CreatedAt     string        `json:"createdAt"`
	Name          string        `json:"name"`
	Icon          string        `json:"icon"`
	Id            string        `json:"id"`
	Url           string        `json:"url"`
	QrUrl         string        `json:"qrUrl,omitempty"`
	ResolveWebrtc bool          `json:"resolveWebrtc"`
	Count         int           `json:"count"`
	Items         []HostingItem `json:"items"`
}

type HostingPrepared struct {
	Url string `json:"url"`
}

type HostingPage = Page[Hosting]

type HostingRequest struct {
	Ids        []string `json:"ids"`
	Filter     *Filter  `json:"filter"`
	TargetDsid string   `json:"targetDsid"`
	AutoStop   *bool    `json:"autoStop,omitempty"`
	ReplaceId  string   `json:"replaceId,omitempty"`
}

type HostingUpdateRequest struct {
	AutoStop bool `json:"autoStop"`
}

func (r HostingRequest) Selection() Selection {
	return Selection{Ids: r.Ids, Filter: r.Filter}
}

type HostingPreflightItem struct {
	Id                     string                  `json:"id"`
	Name                   string                  `json:"name"`
	Icon                   string                  `json:"icon"`
	ProductId              string                  `json:"productId"`
	BundleName             string                  `json:"bundleName"`
	CanManage              bool                    `json:"canManage"`
	FairPlay               PreflightFairPlay       `json:"fairPlay"`
	SinfUserHex            string                  `json:"sinfUserHex"`
	AccountHint            string                  `json:"accountHint"`
	CanUnbind              bool                    `json:"canUnbind"`
	Signature              PreflightSignature      `json:"signature"`
	CodeSignStatus         CodeSignStatus          `json:"codeSignStatus"`
	CodeSignIntegrity      CodeSignIntegrity       `json:"codeSignIntegrity"`
	HasProvisioningProfile bool                    `json:"hasProvisioningProfile"`
	ProfileType            ProvisioningProfileType `json:"profileType"`
	ProfileDeviceCount     int                     `json:"profileDeviceCount"`
	ProfileExpired         bool                    `json:"profileExpired"`
	CertExpired            bool                    `json:"certExpired"`
}

type HostingPreflight struct {
	Items                 []HostingPreflightItem `json:"items"`
	Keys                  []DrmKeySummary        `json:"keys"`
	CurrentAccountUserHex string                 `json:"currentAccountUserHex"`
}

// InstallDevice identifies the device reported in the installer request User-Agent.
type InstallDevice struct {
	Name      string `json:"name,omitempty"`
	OsName    string `json:"osName,omitempty"`
	OsVersion string `json:"osVersion,omitempty"`
}

// InstallationProgress reports delivery observed by the server, not iOS installation.
// Percent weighs every package of the hosting session by its size.
type InstallationProgress struct {
	Stage   InstallationStage `json:"stage"`
	Percent int               `json:"percent"`
	// Skipped counts the hosting session's apps the device never requested once delivery
	// is complete; iOS does not download an app that is already installed.
	Skipped     int            `json:"skipped"`
	AutoStopped bool           `json:"autoStopped,omitempty"`
	Device      *InstallDevice `json:"device,omitempty"`
	Trace       string         `json:"trace,omitempty"`
	Ambiguous   bool           `json:"ambiguous,omitempty"`
}
