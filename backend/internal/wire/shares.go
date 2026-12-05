package wire

type Share struct {
	Cursor        string `json:"cursor"`
	Owner         string `json:"owner"`
	TargetAccount string `json:"targetAccount"`
	CreatedAt     string `json:"createdAt"`
	Name          string `json:"name"`
	Icon          string `json:"icon"`
	Id            string `json:"id"`
	Url           string `json:"url"`
	Count         int    `json:"count"`
}

type SharePage = Page[Share]

type ShareRequest struct {
	Ids        []string `json:"ids"`
	Filter     *Filter  `json:"filter"`
	TargetDsid string   `json:"targetDsid"`
}

func (r ShareRequest) Selection() Selection {
	return Selection{Ids: r.Ids, Filter: r.Filter}
}

type SharePreflightItem struct {
	Id                string             `json:"id"`
	Name              string             `json:"name"`
	Icon              string             `json:"icon"`
	CanManage         bool               `json:"canManage"`
	FairPlay          PreflightFairPlay  `json:"fairPlay"`
	SinfUserHex       string             `json:"sinfUserHex"`
	AccountHint       string             `json:"accountHint"`
	CanUnbind         bool               `json:"canUnbind"`
	Signature         PreflightSignature `json:"signature"`
	CodeSignStatus    CodeSignStatus     `json:"codeSignStatus"`
	CodeSignIntegrity CodeSignIntegrity  `json:"codeSignIntegrity"`
}

type SharePreflight struct {
	Items                 []SharePreflightItem `json:"items"`
	Keys                  []DrmKeySummary      `json:"keys"`
	CurrentAccountUserHex string               `json:"currentAccountUserHex"`
}

// InstallationProgress reports delivery observed by the server, not iOS installation.
// Percent weighs every package of the share by its size.
type InstallationProgress struct {
	Stage   InstallationStage `json:"stage"`
	Percent int               `json:"percent"`
	// Skipped counts the share's apps the device never requested once delivery
	// is complete; iOS does not download an app that is already installed.
	Skipped int `json:"skipped"`
}
