package account

import (
	"github.com/hyperion-cs/appleseum/applekit"

	"appleseum/backend/internal/fault"
)

// LoginFailure names why Apple refused a sign-in.
func LoginFailure(err error) fault.Code {
	if fault.Of(err) == fault.StorageFull {
		return fault.StorageFull
	}
	switch applekit.ClassifyLoginError(err) {
	case applekit.LoginTwoFactorRequired:
		return fault.TwoFactorRequired
	case applekit.LoginCredentialsRejected:
		return fault.AccountCredentialsRejected
	case applekit.LoginPasswordRejected:
		return fault.PasswordRejected
	case applekit.LoginVerificationCodeRejected:
		return fault.VerificationCodeRejected
	case applekit.LoginVerificationCodeUnavailable:
		return fault.VerificationCodeUnavailable
	case applekit.LoginVerificationCodeLimit:
		return fault.VerificationCodeLimit
	case applekit.LoginVerificationExpired:
		return fault.VerificationExpired
	case applekit.LoginStorageFailed:
		return fault.StorageFailed
	case applekit.LoginDeviceVerificationRequired:
		return fault.AppleDeviceVerificationFailed
	case applekit.LoginDeviceRejected:
		return fault.AppleDeviceRejected
	case applekit.LoginSignInNotCompleted:
		return fault.AppleSignInNotCompleted
	case applekit.LoginAccountLocked:
		return fault.AppleAccountLocked
	case applekit.LoginAccountSetupRequired:
		return fault.AppleAccountSetupRequired
	case applekit.LoginUnavailable:
		return fault.AppleUnavailable
	case applekit.LoginResponseUnexpected:
		return fault.AppleResponseUnexpected
	case applekit.LoginDenied:
		return fault.AppleSignInDenied
	default:
		return fault.LoginProcessingFailed
	}
}
