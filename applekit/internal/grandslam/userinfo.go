package grandslam

import (
	"context"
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
	if err := s.validateHeartbeat(adsid, hbToken); err != nil {
		return nil, err
	}
	reqCtx := httpx.WithOperation(httpx.WithProfile(ctx, httpx.AuthKit), "grandslam_userinfo")
	headers, err := s.authKitHeaders(reqCtx, cpd)
	if err != nil {
		return nil, err
	}
	httpx.DelHeader(headers, "Content-Type")
	statusCode, raw, err := s.doHeartbeatRequest(reqCtx, http.MethodGet, fetchUserInfoEndpoint, "fetchUserInfo", adsid, hbToken, headers, nil, "fetchUserInfo")
	if err != nil {
		return nil, err
	}
	defer clear(raw)

	var doc struct {
		Ec              *int64         `plist:"ec"`
		Status          *gsErrorStatus `plist:"Status"`
		PrimaryEmail    string         `plist:"primaryEmail"`
		AccountName     string         `plist:"accountName"`
		ReachableEmails []string       `plist:"reachableEmails"`
		AccountAliases  []string       `plist:"accountAliases"`
		LoginHandles    []string       `plist:"loginHandles"`
	}
	_, decodeErr := plistutil.Unmarshal(raw, &doc)
	if decodeErr == nil {
		if code := gsErrorCode(doc.Status, doc.Ec); code != 0 {
			return nil, &StatusError{HttpStatus: statusCode, Status: Status{Code: code}}
		}
	}
	if statusCode != http.StatusOK {
		return nil, &HttpError{StatusCode: statusCode}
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
