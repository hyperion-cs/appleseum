package applekit

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/hyperion-cs/appleseum/applekit/internal/ams"
	"github.com/hyperion-cs/appleseum/applekit/internal/httpx"
	"github.com/hyperion-cs/appleseum/applekit/internal/storekit"
)

type SessionCookie = storekit.SessionCookie
type SessionSecrets = storekit.SessionSecrets
type SessionParameters = storekit.SessionParameters
type ServiceBag = ams.Bag

func CountryFromStorefront(storefront string) string {
	return storekit.CountryFromStorefront(storefront)
}

// LegacySession holds data imported from the legacy session format.
type LegacySession struct {
	OwnerId    string
	Account    Account
	Parameters SessionParameters
	Secrets    SessionSecrets
	Amd        []byte
}

func ReadLegacySession(raw []byte) (LegacySession, error) {
	s, err := storekit.ReadLegacy(raw)
	if err != nil {
		return LegacySession{}, err
	}
	c := &Client{s: s}
	secrets, err := c.SessionSecrets()
	if err != nil {
		return LegacySession{}, err
	}
	amd, err := s.AmdState()
	return LegacySession{OwnerId: c.OwnerId(), Account: c.Account(), Parameters: c.SessionParameters(), Secrets: secrets, Amd: amd}, err
}

func (c *Client) SessionParameters() SessionParameters { return c.s.Parameters() }

func (c *Client) SessionSecrets() (SessionSecrets, error) { return c.s.Secrets() }

// Finish all client operations before dropping credentials and cookies.
func (c *Client) ForgetSecrets() {
	c.hb.Clear()
	c.hb = nil
	c.hbCreds = HeartbeatCredentials{}
	c.s.ForgetSecrets()
}

func (c *Client) HttpClient() *http.Client { return c.s.Client }

func wrapOpenSessionDiag(stage string, err error) error {
	if err == nil {
		return nil
	}
	detail := "open_session stage=" + stage
	var diag interface{ Diagnostic() string }
	if errors.As(err, &diag) {
		if inner := diag.Diagnostic(); inner != "" {
			detail += " " + inner
		}
	}
	return &httpx.DiagnosticError{Message: err.Error(), Detail: detail, Err: err}
}

// OpenSession combines persisted device identity with caller-supplied metadata and secrets.
func (a *Authenticator) OpenSession(account Account, owner string, p SessionParameters, secrets SessionSecrets, transport *http.Client) (*Client, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state = nil // Always reread the store; the application may have replaced the device.
	if err := a.loadState(); err != nil {
		return nil, wrapOpenSessionDiag("load_state", err)
	}
	identity := storekit.Account{Email: account.Email, Name: account.Name, DirectoryServicesId: owner, Guid: a.state.guid()}
	if transport == nil {
		transport = storekit.NewSessionHttpClientWithTransport(a.transport)
	}
	s, err := storekit.OpenSession(transport, identity, p, secrets)
	if err != nil {
		return nil, wrapOpenSessionDiag("storekit", err)
	}
	a.transport = s.Client.Transport
	provider, err := a.state.amdProvider()
	if err != nil {
		return nil, &httpx.DiagnosticError{
			Message: err.Error(),
			Detail:  fmt.Sprintf("open_session stage=amd_provider amd_len=%d", len(a.state.Amd)),
			Err:     err,
		}
	}
	if err = s.ConfigureAmd(&ams.AmdController{Provider: provider, Bag: p.Bag}, a.options.requestContext(p.Storefront, a.now())); err != nil {
		return nil, wrapOpenSessionDiag("configure_amd", err)
	}
	return &Client{s: s}, nil
}

func (a *Authenticator) SaveRegistration(c *Client) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state == nil {
		return errors.New("Apple device not loaded")
	}
	raw, err := c.s.AmdState()
	if err != nil {
		return err
	}
	if raw == nil {
		return nil
	}
	next := *a.state
	next.Amd = raw
	if err = saveInstallation(a.options.Store, &next); err != nil {
		return err
	}
	a.state = &next
	return nil
}
