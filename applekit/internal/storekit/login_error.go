package storekit

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"

	"github.com/hyperion-cs/appleseum/applekit/internal/ams"
	"github.com/hyperion-cs/appleseum/applekit/internal/grandslam"
	"github.com/hyperion-cs/appleseum/applekit/internal/httpx"
)

const (
	deviceRejectedStatus = 433
)

// LoginError must contain only allowlisted metadata, never free-form server text or secrets.
type LoginError struct {
	Stage      string
	Reason     string
	Status     int
	Failure    string
	Message    string
	Action     string
	BodyFormat string
	BodyBytes  int
	Model      string
	OsVersion  string
	Build      string
	Darwin     string
	cause      error
}

func (e *LoginError) Error() string {
	text := fmt.Sprintf("stage=%s reason=%s status=%d failure=%s message=%s", e.Stage, e.Reason, e.Status, e.Failure, e.Message)
	if e.BodyFormat != "" {
		text += fmt.Sprintf(" body=%s bytes=%d", e.BodyFormat, e.BodyBytes)
	}
	return text
}

func (e *LoginError) Diagnostic() string {
	text := "login " + e.Error()
	if e.Action != "" {
		text += " action=" + e.Action
	}
	if e.Model != "" {
		text += fmt.Sprintf(" model=%s os=%s build=%s darwin=%s", e.Model, e.OsVersion, e.Build, e.Darwin)
	}
	if e.BodyFormat == "" {
		var d *httpx.DiagnosticError
		if errors.As(e.cause, &d) && d.Detail != "" {
			text += " " + d.Detail
		}
	}
	return text
}

func (e *LoginError) Unwrap() error { return e.cause }

func loginErrorReason(err error) string {
	var dns *net.DNSError
	var cert *x509.UnknownAuthorityError
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.As(err, &dns):
		return "dns"
	case errors.As(err, &cert):
		return "certificate"
	case errors.As(err, &network):
		if network.Timeout() {
			return "timeout"
		}
		return "network"
	default:
		return "protocol"
	}
}

func NewLoginError(stage string, err error) *LoginError {
	result := &LoginError{Stage: stage, Reason: loginErrorReason(err), cause: err}
	var status *grandslam.StatusError
	var httpError *httpx.HttpError
	var native *ams.NativeError
	switch {
	case errors.As(err, &status):
		result.Status = status.HttpStatus
		result.Failure = fmt.Sprint(status.Code)
		result.Message = fmt.Sprintf("hsc_%d", status.ServerStatus)
		switch {
		case status.DeviceData != "" || status.ServerStatus == 434:
			result.Reason = "device_verification_required"
		case stage == "idms_provisioning" && (status.HttpStatus == deviceRejectedStatus || status.HttpStatus == http.StatusOK):
			result.Reason = "device_provisioning_rejected"
		case stage == "grandslam" && (status.Code == -29_004 || status.ServerStatus == deviceRejectedStatus):
			result.Reason = "device_rejected"
		case stage == "grandslam" && errors.Is(err, grandslam.ErrSignInNotCompleted):
			result.Reason = "sign_in_not_completed"
		case stage == "grandslam" && (status.Code == -20_970 || status.Code == -20_101):
			result.Reason = "account_credentials_rejected"
		case stage == "grandslam" && errors.Is(err, grandslam.ErrPasswordRejected):
			result.Reason = "password_rejected"
		case stage == "grandslam" && errors.Is(err, grandslam.ErrAccountLocked):
			result.Reason = "account_locked"
		case stage == "verification" && errors.Is(err, grandslam.ErrVerificationCodeRejected):
			result.Reason = "verification_code_rejected"
		case stage == "verification_request" && errors.Is(err, grandslam.ErrVerificationCodeUnavailable):
			result.Reason = "verification_code_unavailable"
		case stage == "verification_request" && errors.Is(err, grandslam.ErrVerificationCodeLimit):
			result.Reason = "verification_code_limit"
		default:
			result.Reason = "unrecognized_result"
		}
	case errors.As(err, &httpError):
		result.Status = httpError.StatusCode
		if stage == "idms_provisioning" && httpError.StatusCode == deviceRejectedStatus {
			result.Reason = "device_provisioning_rejected"
		} else {
			result.Reason = "upstream_http"
		}
	case errors.As(err, &native):
		result.Status = native.Status
		result.Reason = native.Reason
		if native.ResultCode != nil {
			result.Failure = fmt.Sprint(*native.ResultCode)
		}
		result.Action = native.Action
		result.BodyFormat = native.BodyFormat
		result.BodyBytes = native.BodyBytes
	}
	return result
}
