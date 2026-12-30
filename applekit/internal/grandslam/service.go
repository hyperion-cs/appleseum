package grandslam

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"howett.net/plist"

	"github.com/hyperion-cs/appleseum/applekit/internal/httpx"
	"github.com/hyperion-cs/appleseum/applekit/internal/plistutil"
)

const (
	serviceUrl                = "https://gsa.apple.com/grandslam/GsService2"
	maxServiceBody            = 1_048_576
	maxExchangeContextLength  = 16_384
	maxNegotiationProofLength = 1_024
)

type Metadata struct {
	ClientInfo string
	Language   string
}

type Service struct {
	Http     *http.Client
	Metadata Metadata
}

type InitRequest struct {
	Username   string
	Public     []byte
	ClientData map[string]any
}

type InitResponse struct {
	Challenge Challenge
	Context   string
	Status    Status
}

type CompleteRequest struct {
	Username   string
	Context    string
	Proof      []byte
	ClientData map[string]any
}

type CompleteResponse struct {
	ServerProof      []byte
	EncryptedSession []byte
	NegotiationProof []byte
	ServerContext    []byte
	Status           Status
}

// Status is independent of HTTP status and may contain secret device data; do not log it verbatim.
type Status struct {
	Code         int64
	ServerStatus int64
	Message      string
	Auth         string
	DeviceData   string
	DeviceTarget string
}

// StatusError preserves structured results while Error omits free-form text and device material.
type StatusError struct {
	HttpStatus int
	Status
}

var (
	ErrCredentialsRejected         = errors.New("Apple rejected the credentials")
	ErrPasswordRejected            = errors.New("Apple rejected the password")
	ErrAccountLocked               = errors.New("Apple locked the account")
	ErrSignInNotCompleted          = errors.New("Apple could not complete sign-in")
	ErrHeartbeatExpired            = errors.New("grandslam: heartbeat token rejected")
	ErrVerificationCodeRejected    = errors.New("Apple rejected the verification code")
	ErrVerificationCodeUnavailable = errors.New("Apple cannot send a verification code right now")
	ErrVerificationCodeLimit       = errors.New("Apple sent too many verification codes")
)

func (e *StatusError) Is(target error) bool {
	if e.DeviceData != "" || e.ServerStatus == 434 || e.ServerStatus == 433 {
		return false
	}
	return target == ErrPasswordRejected && e.Code == -22_406 ||
		target == ErrCredentialsRejected && (e.Code == -22_406 || e.Code == -20_970 || e.Code == -20_101) ||
		target == ErrAccountLocked && e.Code == -20_209 ||
		target == ErrSignInNotCompleted && e.Code == -22_410 ||
		target == ErrVerificationCodeRejected && e.Code == -21_669 ||
		target == ErrVerificationCodeUnavailable && e.Code == -28_248 ||
		target == ErrVerificationCodeLimit && e.Code == -21_666_001
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("GrandSlam returned result (HTTP %d, ec=%d, hsc=%d)", e.HttpStatus, e.Code, e.ServerStatus)
}

func (e *StatusError) Diagnostic() string {
	text := fmt.Sprintf("grandslam_status status=%d ec=%d hsc=%d", e.HttpStatus, e.Code, e.ServerStatus)
	if au := httpx.SafeToken(e.Auth, 48); au != "" {
		text += " au=" + au
	}
	return text
}

type HttpError = httpx.HttpError

func (s Service) Init(ctx context.Context, input InitRequest) (InitResponse, error) {
	if len(input.Public) == 0 || len(input.Public) > srpGroupSize {
		return InitResponse{}, errors.New("grandslam: invalid client public value")
	}
	response, status, err := s.exchange(ctx, input.Username, input.ClientData, map[string]any{
		"o": "init", "A2k": input.Public, "ps": passwordProtocols(),
	})
	if err != nil {
		return InitResponse{}, err
	}
	iterations, ok := plistutil.Int64(response["i"])
	protocol, _ := response["sp"].(string)
	public, _ := response["B"].([]byte)
	salt, _ := response["s"].([]byte)
	context, _ := response["c"].(string)
	if !ok || iterations < 1 || iterations > maxIterations || (protocol != protocolS2k && protocol != protocolS2kfo) ||
		len(public) == 0 || len(public) > srpGroupSize || len(salt) == 0 || len(salt) > maxSaltLength || len(context) == 0 || len(context) > maxExchangeContextLength {
		return InitResponse{}, errors.New("grandslam: malformed init response")
	}
	return InitResponse{Challenge{salt, public, int(iterations), protocol}, context, status}, nil
}

func (s Service) Complete(ctx context.Context, input CompleteRequest) (CompleteResponse, error) {
	if len(input.Proof) != sha256.Size || len(input.Context) == 0 || len(input.Context) > maxExchangeContextLength {
		return CompleteResponse{}, errors.New("grandslam: invalid client proof or exchange context")
	}
	response, status, err := s.exchange(ctx, input.Username, input.ClientData, map[string]any{
		"o": "complete", "M1": input.Proof, "c": input.Context,
	})
	if err != nil {
		return CompleteResponse{}, err
	}
	proof, _ := response["M2"].([]byte)
	encrypted, _ := response["spd"].([]byte)
	negotiation, validNegotiation := response["np"].([]byte)
	if _, present := response["np"]; present && (!validNegotiation || len(negotiation) == 0) {
		return CompleteResponse{}, errors.New("grandslam: invalid negotiation proof")
	}
	var serverContext []byte
	if value, present := response["sc"]; present {
		var ok bool
		serverContext, ok = value.([]byte)
		if !ok {
			return CompleteResponse{}, errors.New("grandslam: invalid server context")
		}
		if serverContext == nil {
			serverContext = []byte{}
		}
	}
	if len(proof) != sha256.Size || len(encrypted) == 0 || len(encrypted)%aes.BlockSize != 0 || len(negotiation) > maxNegotiationProofLength {
		return CompleteResponse{}, errors.New("grandslam: malformed complete response")
	}
	return CompleteResponse{proof, encrypted, negotiation, serverContext, status}, nil
}

func (s Service) exchange(ctx context.Context, username string, cpd map[string]any, parameters map[string]any) (map[string]any, Status, error) {
	if s.Http == nil || s.Http.Jar == nil || len(username) == 0 || len(username) > maxUsernameLength {
		return nil, Status{}, errors.New("grandslam: shared HTTP client, cookie jar and username required")
	}
	op := "grandslam"
	switch parameters["o"] {
	case "init":
		op = "grandslam_init"
	case "complete":
		op = "grandslam_complete"
	}
	reqCtx := httpx.WithOperation(httpx.WithProfile(ctx, httpx.AuthKit), op)
	headers, err := s.headers(reqCtx, cpd)
	if err != nil {
		return nil, Status{}, err
	}
	parameters["u"], parameters["cpd"] = username, cpd
	body, err := plist.Marshal(map[string]any{
		"Header": map[string]any{"Version": "1.0.1"}, "Request": parameters,
	}, plist.XMLFormat)
	if err != nil {
		return nil, Status{}, fmt.Errorf("grandslam: encode request: %w", err)
	}
	defer clear(body)
	if len(body) > maxServiceBody {
		return nil, Status{}, errors.New("grandslam: request too large")
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, serviceUrl, bytes.NewReader(body))
	if err != nil {
		return nil, Status{}, err
	}
	req.Header = headers
	// Do not forward CPD or device headers through an unexpected redirect.
	resp, err := httpx.NoRedirect(s.Http).Do(req)
	if err != nil {
		return nil, Status{}, fmt.Errorf("grandslam: exchange: %w", err)
	}
	defer resp.Body.Close()
	raw, err := httpx.ReadResponseBody(resp, maxServiceBody)
	if err != nil {
		return nil, Status{}, fmt.Errorf("grandslam: read response: %w", err)
	}
	defer clear(raw)
	response, status, decodeErr := decodeResponse(raw)
	if decodeErr == nil && status.Code != 0 {
		return nil, Status{}, &StatusError{resp.StatusCode, status}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, Status{}, &HttpError{StatusCode: resp.StatusCode}
	}
	return response, status, decodeErr
}

func validHeaderValue(value string, maxLen int) bool {
	if len(value) == 0 || len(value) > maxLen || strings.TrimSpace(value) == "" {
		return false
	}
	for _, c := range value {
		if c < ' ' || c > '~' {
			return false
		}
	}
	return true
}

func setAnisetteHeaders(headers http.Header, cpd map[string]any) error {
	for _, key := range []string{"X-Apple-I-MD", "X-Apple-I-MD-M", "X-Apple-I-MD-LU", "X-Apple-I-MD-RINFO", "X-Mme-Device-Id"} {
		value, _ := cpd[key].(string)
		if !validHeaderValue(value, 8_192) {
			return fmt.Errorf("grandslam: missing or invalid device field %s", key)
		}
		httpx.SetHeader(headers, key, value)
	}
	return nil
}

func setSnapshotTimeAndZone(headers http.Header, cpd map[string]any, includeLocale bool) error {
	clientTime, _ := cpd["X-Apple-I-Client-Time"].(string)
	if _, err := time.Parse(time.RFC3339, clientTime); err != nil {
		return errors.New("grandslam: device snapshot time required")
	}
	httpx.SetHeader(headers, "X-Apple-I-Client-Time", clientTime)
	keys := []string{"X-Apple-I-TimeZone"}
	if includeLocale {
		keys = []string{"X-Apple-Locale", "X-Apple-I-TimeZone"}
	}
	for _, key := range keys {
		if value, present := cpd[key]; present {
			text, ok := value.(string)
			if !ok || !validHeaderValue(text, 100) {
				return errors.New("grandslam: invalid device locale or timezone")
			}
			httpx.SetHeader(headers, key, text)
		}
	}
	return nil
}

func (s Service) baseHeaders(ctx context.Context, cpd map[string]any) (http.Header, error) {
	userAgent := httpx.UserAgentFor(ctx)
	if !validHeaderValue(userAgent, 8_192) || !validHeaderValue(s.Metadata.ClientInfo, 8_192) || !validHeaderValue(s.Metadata.Language, 8_192) {
		return nil, errors.New("grandslam: invalid client description or language")
	}
	headers := http.Header{
		"User-Agent":        {userAgent},
		"Accept":            {"*/*"},
		"Accept-Encoding":   {"gzip, deflate, br"},
		"Accept-Language":   {s.Metadata.Language},
		"Content-Type":      {"text/x-xml-plist"},
		"Connection":        {"keep-alive"},
		"X-MMe-Client-Info": {s.Metadata.ClientInfo},
	}
	if err := setAnisetteHeaders(headers, cpd); err != nil {
		return nil, err
	}
	return headers, nil
}

func (s Service) headers(ctx context.Context, cpd map[string]any) (http.Header, error) {
	if cpd["svct"] != "itunesstore" || cpd["capp"] != "Apple Configurator" || cpd["cbid"] != "com.apple.configurator.ui" {
		return nil, errors.New("grandslam: Configurator service context required")
	}
	// AuthKit headers must use the same device snapshot as CPD.
	headers, err := s.baseHeaders(ctx, cpd)
	if err != nil {
		return nil, err
	}
	httpx.SetHeader(headers, "X-Apple-AK-Context-Type", "itunesstore")
	httpx.SetHeader(headers, "X-Apple-I-Auth-Type", "2")
	httpx.SetHeader(headers, "X-Apple-Client-App-Name", "Apple Configurator")
	httpx.SetHeader(headers, "X-Apple-I-Client-Bundle-Id", "com.apple.configurator.ui")
	return headers, nil
}

type gsErrorStatus struct {
	Ec *int64 `plist:"ec"`
}

func gsErrorCode(status *gsErrorStatus, ec *int64) int64 {
	if status != nil && status.Ec != nil && *status.Ec != 0 {
		return *status.Ec
	}
	if ec != nil && *ec != 0 {
		return *ec
	}
	return 0
}

func (s Service) validateHeartbeat(adsid, hbToken string) error {
	if s.Http == nil ||
		strings.TrimSpace(adsid) == "" || len(adsid) > 1_024 || strings.Contains(adsid, ":") ||
		strings.TrimSpace(hbToken) == "" || len(hbToken) > 16_384 {
		return errors.New("grandslam: HTTP client, adsid and heartbeat token required")
	}
	return nil
}

func (s Service) doHeartbeatRequest(reqCtx context.Context, method, endpoint, switchOp, adsid, hbToken string, headers http.Header, body []byte, opName string) (int, []byte, error) {
	if err := s.validateHeartbeat(adsid, hbToken); err != nil {
		return 0, nil, err
	}
	httpx.SetHeader(headers, "X-Apple-HB-Token", base64.StdEncoding.EncodeToString([]byte(adsid+":"+hbToken)))
	httpx.SetHeader(headers, "X-Apple-I-UrlSwitch-Info", base64.StdEncoding.EncodeToString([]byte(adsid+":"+switchOp)))
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, endpoint, r)
	if err != nil {
		return 0, nil, err
	}
	req.Header = headers
	resp, err := httpx.NoRedirect(s.Http).Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("grandslam: %s: %w", opName, err)
	}
	defer resp.Body.Close()
	raw, err := httpx.ReadResponseBody(resp, maxServiceBody)
	if err != nil {
		return 0, nil, fmt.Errorf("grandslam: read %s response: %w", opName, err)
	}
	return resp.StatusCode, raw, nil
}

func (s Service) authKitHeaders(reqCtx context.Context, cpd map[string]any) (http.Header, error) {
	headers, err := s.headers(reqCtx, cpd)
	if err != nil {
		return nil, err
	}
	if err := setSnapshotTimeAndZone(headers, cpd, true); err != nil {
		return nil, err
	}
	httpx.SetHeader(headers, "Accept", "text/x-xml-plist")
	return headers, nil
}

func decodeResponse(raw []byte) (map[string]any, Status, error) {
	if len(raw) == 0 || len(raw) > maxServiceBody {
		return nil, Status{}, errors.New("grandslam: invalid response length")
	}
	var envelope struct{ Response map[string]any }
	if _, err := plistutil.Unmarshal(raw, &envelope); err != nil {
		return nil, Status{}, &httpx.DiagnosticError{Message: "grandslam: invalid response plist", Detail: fmt.Sprintf("invalid_body body=%s bytes=%d", httpx.BodyFormat(raw), len(raw))}
	}
	wire, _ := envelope.Response["Status"].(map[string]any)
	status, err := ParseStatus(wire)
	if err != nil {
		return nil, Status{}, err
	}
	return envelope.Response, status, nil
}

func ParseStatus(wire map[string]any) (Status, error) {
	code, ok := plistutil.Int64(wire["ec"])
	if !ok {
		return Status{}, errors.New("grandslam: missing or invalid server status")
	}
	status := Status{Code: code}
	if value, exists := wire["hsc"]; exists {
		status.ServerStatus, ok = plistutil.Int64(value)
		if !ok || status.ServerStatus < 0 || status.ServerStatus > 999 {
			return Status{}, errors.New("grandslam: invalid inner HTTP status")
		}
	}
	for key, target := range map[string]*string{
		"em": &status.Message, "au": &status.Auth,
		"X-Apple-I-MD-DATA": &status.DeviceData, "X-Apple-I-MD-Cmd-Target": &status.DeviceTarget,
	} {
		if value, present := wire[key]; present {
			*target, ok = value.(string)
			if !ok {
				return Status{}, errors.New("grandslam: invalid server status field")
			}
		}
	}
	return status, nil
}

// Authenticate verifies SRP; a missing PET means 2FA is still required.
func (s Service) Authenticate(ctx context.Context, username, password string, cpd map[string]any) (SessionData, error) {
	client, err := NewClient(username, password)
	if err != nil {
		return SessionData{}, err
	}
	defer client.Close()
	return s.authenticateWithClient(ctx, username, client, cpd)
}

func (s Service) authenticateWithClient(ctx context.Context, username string, client *Client, cpd map[string]any) (SessionData, error) {
	if client == nil {
		return SessionData{}, fmt.Errorf("grandslam: missing SRP client")
	}
	started, err := s.Init(ctx, InitRequest{Username: username, Public: client.Public(), ClientData: cpd})
	if err != nil {
		return SessionData{}, err
	}
	proof, err := client.Challenge(started.Challenge)
	if err != nil {
		return SessionData{}, err
	}
	completed, err := s.Complete(ctx, CompleteRequest{Username: username, Context: started.Context, Proof: proof, ClientData: cpd})
	if err != nil {
		return SessionData{}, err
	}
	result, err := client.FinishVerified(completed.ServerProof, completed.EncryptedSession, completed.NegotiationProof, completed.ServerContext)
	if err != nil {
		return SessionData{}, err
	}
	result.Auth = completed.Status.Auth
	return result, nil
}
