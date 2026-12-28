package grandslam

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/hyperion-cs/appleseum/applekit/internal/httpx"
	"github.com/hyperion-cs/appleseum/applekit/internal/plistutil"
)

const (
	fetchUserInfoEndpoint = "https://gsa.apple.com/grandslam/GsService2/fetchUserInfo"
)

// FetchUserInfo queries GrandSlam fetchUserInfo using the account's heartbeat token
// and returns deduplicated sign-in identifiers (excluding recovery/2FA phones and forwardTo).
func (s Service) FetchUserInfo(ctx context.Context, adsid, hbToken string, cpd map[string]any) ([]string, error) {
	if s.Http == nil ||
		strings.TrimSpace(adsid) == "" || len(adsid) > 1_024 || strings.Contains(adsid, ":") ||
		strings.TrimSpace(hbToken) == "" || len(hbToken) > 16_384 {
		return nil, errors.New("grandslam: HTTP client, adsid and heartbeat token required")
	}
	reqCtx := httpx.WithOperation(httpx.WithProfile(ctx, httpx.AuthKit), "grandslam_userinfo")
	headers, err := s.authKitHeaders(reqCtx, cpd)
	if err != nil {
		return nil, err
	}
	httpx.DelHeader(headers, "Content-Type")
	httpx.SetHeader(headers, "X-Apple-HB-Token", base64.StdEncoding.EncodeToString([]byte(adsid+":"+hbToken)))
	httpx.SetHeader(headers, "X-Apple-I-UrlSwitch-Info", base64.StdEncoding.EncodeToString([]byte(adsid+":fetchUserInfo")))

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fetchUserInfoEndpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header = headers
	resp, err := httpx.NoRedirect(s.Http).Do(req)
	if err != nil {
		return nil, fmt.Errorf("grandslam: fetchUserInfo: %w", err)
	}
	defer resp.Body.Close()
	raw, err := httpx.ReadResponseBody(resp, maxServiceBody)
	if err != nil {
		return nil, fmt.Errorf("grandslam: read userinfo response: %w", err)
	}
	defer clear(raw)

	var doc struct {
		Ec     *int64 `plist:"ec"`
		Status *struct {
			Ec *int64 `plist:"ec"`
		} `plist:"Status"`
		PrimaryEmail    string   `plist:"primaryEmail"`
		AccountName     string   `plist:"accountName"`
		ReachableEmails []string `plist:"reachableEmails"`
		AccountAliases  []string `plist:"accountAliases"`
		LoginHandles    []string `plist:"loginHandles"`
	}
	_, decodeErr := plistutil.Unmarshal(raw, &doc)
	if decodeErr == nil {
		if doc.Status != nil && doc.Status.Ec != nil && *doc.Status.Ec != 0 {
			return nil, &StatusError{HttpStatus: resp.StatusCode, Status: Status{Code: *doc.Status.Ec}}
		}
		if doc.Ec != nil && *doc.Ec != 0 {
			return nil, &StatusError{HttpStatus: resp.StatusCode, Status: Status{Code: *doc.Ec}}
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &HttpError{StatusCode: resp.StatusCode}
	}
	if decodeErr != nil {
		return nil, &httpx.DiagnosticError{
			Message: "grandslam: invalid userinfo plist",
			Detail:  fmt.Sprintf("invalid_body body=%s bytes=%d", httpx.BodyFormat(raw), len(raw)),
		}
	}

	seen := make(map[string]struct{})
	var out []string
	for _, group := range [][]string{{doc.PrimaryEmail, doc.AccountName}, doc.ReachableEmails, doc.AccountAliases, doc.LoginHandles} {
		for _, raw := range group {
			if v := strings.TrimSpace(raw); v != "" {
				if _, ok := seen[v]; !ok {
					seen[v] = struct{}{}
					out = append(out, v)
				}
			}
		}
	}
	return out, nil
}
