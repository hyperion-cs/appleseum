// Package account holds what an Apple session is made of: the session itself,
// its sealed secrets, sign-in failures and device settings.
package account

import (
	"context"
	"net/http"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"
)

// Identity describes the signed-in Apple account and its opaque server anchor.
type Identity struct {
	Anch          string
	Dsid          string
	Login         string
	Logins        []string
	Name          string
	Parameters    applekit.SessionParameters
	DeviceId      string
	PasswordSaved bool
	Ephemeral     bool
	AvInnerKey    []byte
}

// Clear wipes sensitive fields from Identity.
func (id *Identity) Clear() {
	if id == nil {
		return
	}
	clear(id.AvInnerKey)
	id.AvInnerKey = nil
	id.Logins = nil
}

// Session is a signed-in Apple session; *applekit.Client implements it.
type Session interface {
	Account() applekit.Account
	OwnerId() string
	SessionParameters() applekit.SessionParameters
	SessionSecrets() (applekit.SessionSecrets, error)
	Catalog(ctx context.Context, progress func(float64)) ([]applekit.CatalogApp, error)
	PrepareDownload(ctx context.Context, appId int64, versionId string) (applekit.Download, applekit.DownloadInfo, error)
	Versions(ctx context.Context, appId int64) ([]string, string, error)
	VersionInfo(ctx context.Context, appId int64, versionId string, progress func(float64)) (applekit.VersionMetadata, error)
}

// CatalogCacheSession is optionally implemented by Apple sessions that accept cached platform hints.
type CatalogCacheSession interface {
	CatalogWithOptions(ctx context.Context, options applekit.CatalogOptions, progress func(float64)) ([]applekit.CatalogApp, error)
}

// Apple signs in on a device and reopens saved sessions; tests substitute synthetic sessions.
type Apple interface {
	SignIn(ctx context.Context, device *applekit.Authenticator, login, password, code string) (Session, error)
	Open(device *applekit.Authenticator, identity Identity, secrets applekit.SessionSecrets, transport *http.Client) (Session, error)
}

// FairPlayFetcher is optionally implemented by Apple backends that support FairPlay machine authorization.
type FairPlayFetcher interface {
	FetchFairPlayKeys(ctx context.Context, device *applekit.Authenticator, session Session) (applekit.FairPlayAccountKeys, error)
}

// LoginHandlesFetcher fetches all sign-in handles for an account once,
// wiping its credentials on Fetch or Clear.
type LoginHandlesFetcher interface {
	Fetch(ctx context.Context, device *applekit.Authenticator) ([]string, error)
	Clear()
}

// LoginHandlesSource is optionally implemented by Apple backends that can
// extract a one-shot LoginHandlesFetcher from a newly signed-in session.
type LoginHandlesSource interface {
	TakeLoginHandlesFetcher(session Session) LoginHandlesFetcher
}

// HeartbeatSource is optionally implemented by Apple backends that expose
// GrandSlam heartbeat credentials captured during sign-in.
type HeartbeatSource interface {
	HeartbeatCredentials(session Session) applekit.HeartbeatCredentials
}

// DeviceNameReporter is optionally implemented by Apple backends that support
// reporting or renaming a virtual device via GrandSlam postdata.
type DeviceNameReporter interface {
	ReportDeviceName(ctx context.Context, device *applekit.Authenticator, creds applekit.HeartbeatCredentials, machineName string) (string, int64, error)
}

// AppleKit talks to Apple.
type AppleKit struct{}

func (AppleKit) SignIn(ctx context.Context, device *applekit.Authenticator, login, password, code string) (Session, error) {
	client, err := device.SignIn(ctx, login, password, code)
	if client == nil {
		return nil, err
	}
	return client, err
}

func (AppleKit) Open(device *applekit.Authenticator, identity Identity, secrets applekit.SessionSecrets, transport *http.Client) (Session, error) {
	acct := applekit.Account{
		Email:      identity.Login,
		Name:       identity.Name,
		StoreFront: identity.Parameters.Storefront,
		Country:    applekit.CountryFromStorefront(identity.Parameters.Storefront),
	}
	client, err := device.OpenSession(acct, identity.Dsid, identity.Parameters, secrets, transport)
	if client == nil {
		return nil, err
	}
	return client, err
}

func (AppleKit) FetchFairPlayKeys(ctx context.Context, device *applekit.Authenticator, session Session) (applekit.FairPlayAccountKeys, error) {
	client, ok := session.(*applekit.Client)
	if !ok {
		return applekit.FairPlayAccountKeys{}, applekit.ErrSessionExpired
	}
	return device.FetchFairPlayKeys(ctx, client, "")
}

func (AppleKit) TakeLoginHandlesFetcher(session Session) LoginHandlesFetcher {
	client, ok := session.(*applekit.Client)
	if !ok {
		return nil
	}
	f := client.TakeUserInfoFetcher()
	if f == nil {
		return nil
	}
	return f
}

func (AppleKit) HeartbeatCredentials(session Session) applekit.HeartbeatCredentials {
	client, ok := session.(*applekit.Client)
	if !ok {
		return applekit.HeartbeatCredentials{}
	}
	return client.HeartbeatCredentials()
}

func (AppleKit) ReportDeviceName(ctx context.Context, device *applekit.Authenticator, creds applekit.HeartbeatCredentials, machineName string) (string, int64, error) {
	return device.ReportDeviceName(ctx, creds, machineName)
}

// Register saves what a live session changed in its device's registration.
func Register(device *applekit.Authenticator, session Session) error {
	if client, ok := session.(*applekit.Client); ok {
		return device.SaveRegistration(client)
	}
	return nil
}

// Release wipes a live session's secrets and returns its HTTP client, whose
// connections the next session on this device can reuse.
func Release(session Session) *http.Client {
	if client, ok := session.(*applekit.Client); ok {
		client.ForgetSecrets()
		return client.HttpClient()
	}
	return nil
}

// SignedInAt is when Apple last accepted the password, or "" when unknown.
func SignedInAt(identity Identity) string {
	if identity.Parameters.AuthenticatedAt.IsZero() {
		return ""
	}
	return identity.Parameters.AuthenticatedAt.UTC().Format(time.RFC3339)
}

// Call runs one Apple operation of a workspace, signing in again once if Apple asks.
type Call func(ctx context.Context, action func(Session) error) error
