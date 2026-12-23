// Only the server's verified challenge opens the code form. Unknown failures
// return to the password form; a rejected code or failed delivery can retry its existing challenge.
export function loginFailure(code: string, codeDeliveryFailed = false) {
  const requested = code === 'two_factor_required'
  const codeUnavailable =
    code === 'verification_code_unavailable' || code === 'verification_code_limit'
  const retryCode = code === 'verification_code_rejected'
  return {
    twoFactor: requested || codeUnavailable || retryCode,
    keepPassword: requested || codeUnavailable || retryCode,
    errorCode: requested ? '' : code,
    codeDeliveryFailed: codeUnavailable || (retryCode && codeDeliveryFailed),
  }
}
