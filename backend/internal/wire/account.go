package wire

import "appleseum/backend/internal/fault"

type Account struct {
	Email      string `json:"email"`
	Name       string `json:"name"`
	Id         string `json:"id"`
	Country    string `json:"country"`
	Storefront string `json:"storefront"`
	// SignedInAt is when Apple last accepted the password, or "" when unknown.
	SignedInAt string `json:"signedInAt"`
}

type LoginRequest struct {
	Remember bool   `json:"remember"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Code     string `json:"code"`
}

// DeviceSettings: the interface picks one locale; Apple receives its language, locale and region.
type DeviceSettings struct {
	Model     string `json:"model"`
	OsVersion string `json:"osVersion"`
	Locale    string `json:"locale"`
	TimeZone  string `json:"timeZone"`
}

// DeviceSummary describes one virtual device and its status in the current session.
type DeviceSummary struct {
	Id             string             `json:"id"`
	DeviceId       string             `json:"deviceId"`
	Guid           string             `json:"guid"`
	SerialNumber   string             `json:"serialNumber"`
	MachineName    string             `json:"machineName"`
	DefMachineName string             `json:"defMachineName"`
	ModelName      string             `json:"modelName"`
	Settings       DeviceSettings     `json:"settings"`
	UpdatedAt      string             `json:"updatedAt"`
	Current        bool               `json:"current"`
	ModelLocked    bool               `json:"modelLocked"`
	CanRename      bool               `json:"canRename"`
	Provisioning   DeviceProvisioning `json:"provisioning"`
}

// DeviceList returns the session's virtual devices and valid hardware choices.
type DeviceList struct {
	Items      []DeviceSummary `json:"items"`
	Models     []DeviceModel   `json:"models"`
	OsVersions []MacOsVersion  `json:"osVersions"`
}

type DeviceImportRequest struct {
	Data string `json:"data"`
}

type DeviceImportResult struct {
	Items []DeviceSummary `json:"items"`
}

type DeviceIdsRequest struct {
	Ids []string `json:"ids"`
}

type RenameDeviceRequest struct {
	Name string `json:"name"`
}

type DeviceExport struct {
	Token    string `json:"token"`
	Json     string `json:"json"`
	Filename string `json:"filename"`
	Count    int    `json:"count"`
}

// DeviceModel is a Mac model and the major macOS versions it runs.
type DeviceModel struct {
	Id    string `json:"id"`
	Name  string `json:"name"`
	MinOs int    `json:"minOs"`
	MaxOs int    `json:"maxOs"`
}

type MacOsVersion struct {
	Version string `json:"version"`
}

// DrmAccountStatus reports the current account's FairPlay DRM key readiness.
type DrmAccountStatus struct {
	Status    DrmKeyStatus `json:"status"`
	Error     fault.Code   `json:"error"`
	UserHex   string       `json:"userHex"`
	KeyIds    []int64      `json:"keyIds"`
	UpdatedAt string       `json:"updatedAt"`
}

type ProfileSummary struct {
	CatalogApps   int64            `json:"catalogApps"`
	DelistedApps  int64            `json:"delistedApps"`
	SignedInAt    string           `json:"signedInAt"`
	PasswordSaved bool             `json:"passwordSaved"`
	Logins        []string         `json:"logins"`
	LoginsPending bool             `json:"loginsPending,omitempty"`
	Drm           DrmAccountStatus `json:"drm"`
}
