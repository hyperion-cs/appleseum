package grandslam

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"howett.net/plist"

	"github.com/hyperion-cs/appleseum/applekit/internal/httpx"
	"github.com/hyperion-cs/appleseum/applekit/internal/plistutil"
)

const (
	postDataEndpoint             = "https://gsas.apple.com/grandslam/GsService2/postdata"
	postDataInvalidPushTokenCode = -800_012
)

// PostDataInput supplies the minimal device metadata reported to GsService2/postdata.
type PostDataInput struct {
	DeviceName     string
	SerialNumber   string
	Locale         string
	TimeZoneOffset int
	PushToken      string
}

// PostData sends a minimal liveness postdata request to GrandSlam and returns
// the server-supplied liveness interval in milliseconds.
func (s Service) PostData(ctx context.Context, adsid, hbToken string, cpd map[string]any, input PostDataInput) (int64, error) {
	if err := s.validateHeartbeat(adsid, hbToken); err != nil {
		return 0, err
	}
	deviceName := strings.TrimSpace(input.DeviceName)
	pushToken := strings.TrimSpace(input.PushToken)
	if deviceName == "" || pushToken == "" || !validHeaderValue(input.Locale, 100) {
		return 0, errors.New("grandslam: device name, locale and push token required")
	}

	reqCtx := httpx.WithOperation(httpx.WithProfile(ctx, httpx.AuthKitPostData), "grandslam_postdata")
	headers, err := s.postDataHeaders(reqCtx, cpd, input)
	if err != nil {
		return 0, err
	}

	reqMap := map[string]any{
		"dn":              deviceName,
		"event":           "liveness",
		"loc":             input.Locale,
		"ptkn":            pushToken,
		"reason":          int64(5),
		"rep":             int64(1),
		"signinPartition": int64(1),
		"usrt":            int64(4),
		"ut":              int64(1),
	}
	if sn := strings.TrimSpace(input.SerialNumber); sn != "" {
		reqMap["sn"] = sn
	}

	body, err := plist.Marshal(map[string]any{"Header": map[string]any{}, "Request": reqMap}, plist.XMLFormat)
	if err != nil {
		return 0, fmt.Errorf("grandslam: encode postdata request: %w", err)
	}
	defer clear(body)
	if len(body) > maxServiceBody {
		return 0, errors.New("grandslam: postdata request too large")
	}

	statusCode, raw, err := s.doHeartbeatRequest(reqCtx, http.MethodPost, postDataEndpoint, "postData", adsid, hbToken, headers, body, "postdata")
	if err != nil {
		return 0, err
	}
	defer clear(raw)

	var doc struct {
		Ec       *int64         `plist:"ec"`
		Status   *gsErrorStatus `plist:"Status"`
		Interval struct {
			Liveness int64 `plist:"liveness"`
		} `plist:"interval"`
	}
	_, decodeErr := plistutil.Unmarshal(raw, &doc)
	if decodeErr == nil {
		if code := gsErrorCode(doc.Status, doc.Ec); code != 0 {
			statusErr := &StatusError{HttpStatus: statusCode, Status: Status{Code: code}}
			if statusCode == http.StatusUnauthorized && code != postDataInvalidPushTokenCode {
				return 0, fmt.Errorf("%w: %w", ErrHeartbeatExpired, statusErr)
			}
			return 0, statusErr
		}
	}
	if statusCode != http.StatusOK {
		httpErr := &HttpError{StatusCode: statusCode}
		if statusCode == http.StatusUnauthorized {
			return 0, fmt.Errorf("%w: %w", ErrHeartbeatExpired, httpErr)
		}
		return 0, httpErr
	}
	if len(raw) == 0 {
		return 0, &httpx.DiagnosticError{Message: "grandslam: empty postdata response", Detail: "empty_body status=200"}
	}
	if decodeErr != nil {
		return 0, &httpx.DiagnosticError{
			Message: "grandslam: invalid postdata plist",
			Detail:  fmt.Sprintf("invalid_body body=%s bytes=%d", httpx.BodyFormat(raw), len(raw)),
		}
	}
	return doc.Interval.Liveness, nil
}

func (s Service) postDataHeaders(reqCtx context.Context, cpd map[string]any, input PostDataInput) (http.Header, error) {
	headers, err := s.baseHeaders(reqCtx, cpd)
	if err != nil {
		return nil, err
	}
	if err := setSnapshotTimeAndZone(headers, cpd, false); err != nil {
		return nil, err
	}
	if sn := strings.TrimSpace(input.SerialNumber); sn != "" {
		if !validHeaderValue(sn, 100) {
			return nil, errors.New("grandslam: invalid device serial number")
		}
		httpx.SetHeader(headers, "X-Apple-I-SRL-NO", sn)
	}
	httpx.SetHeader(headers, "X-Apple-I-TimeZone-Offset", strconv.Itoa(input.TimeZoneOffset))
	httpx.SetHeader(headers, "X-Apple-I-Locale", input.Locale)
	httpx.SetHeader(headers, "X-Apple-I-Device-Type", "1")
	httpx.SetHeader(headers, "X-Apple-I-Device-Configuration-Mode", "0")
	httpx.SetHeader(headers, "X-Apple-I-DeviceUserMode", "0")
	httpx.SetHeader(headers, "X-Apple-Requested-Partition", "0")
	return headers, nil
}
