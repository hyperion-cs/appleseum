import type { CodeSignDetails, HostingPreflightItem } from '../api/types.ts'
import type { Strings } from '../i18n/strings.ts'

export type BadgeTone = 'ok' | 'warn' | 'bad' | 'muted'

export function isCodeSignIntegrityBroken(integrity: CodeSignDetails['integrity']): boolean {
  return Boolean(integrity && integrity !== 'valid')
}

export function codeSignDetailsBadge(cs: CodeSignDetails): { icon: string; tone: BadgeTone } {
  switch (cs.signature) {
    case 'ok':
      return { icon: 'lock', tone: 'ok' }
    case 'warning':
      return { icon: 'lock', tone: 'warn' }
    default:
      return { icon: 'unlock', tone: 'bad' }
  }
}

export function codeSignDetailsText(cs: CodeSignDetails, strings: Strings): string {
  if (isCodeSignIntegrityBroken(cs.integrity)) {
    const appleSigned = cs.status === 'apple_app_store' || cs.status === 'apple_developer'
    if (cs.status === 'self_signed' || appleSigned) {
      switch (cs.integrity) {
        case 'executable_mismatch':
          return appleSigned
            ? strings.detailsCodeSignAppleBrokenExec
            : strings.detailsCodeSignBrokenExec
        case 'metadata_mismatch':
          return appleSigned
            ? strings.detailsCodeSignAppleBrokenMeta
            : strings.detailsCodeSignBrokenMeta
        case 'mismatch':
          return appleSigned
            ? strings.detailsCodeSignAppleBrokenBoth
            : strings.detailsCodeSignBrokenBoth
      }
    }
  }
  switch (cs.status) {
    case 'apple_app_store':
      return strings.detailsCodeSignAppStore
    case 'apple_developer':
      if (!cs.hasProvisioningProfile) return strings.detailsCodeSignNoProfile
      switch (cs.profileType) {
        case 'enterprise':
          return strings.detailsCodeSignEnterprise
        case 'ad_hoc':
          return cs.profileDeviceCount > 0
            ? strings.detailsCodeSignAdHocDevices(cs.profileDeviceCount)
            : strings.detailsCodeSignAdHoc
        case 'development':
          return cs.profileDeviceCount > 0
            ? strings.detailsCodeSignDevelopmentDevices(cs.profileDeviceCount)
            : strings.detailsCodeSignDevelopment
        case 'app_store_upload':
          return strings.detailsCodeSignAppStoreUpload
        case 'testflight':
          return strings.detailsCodeSignTestFlight
        default:
          return strings.detailsCodeSignDeveloper
      }
    case 'self_signed':
      return strings.detailsCodeSignSelfSigned
    case 'invalid':
      return strings.detailsCodeSignInvalid
    case 'unsigned':
      return strings.detailsCodeSignUnsigned
    default:
      return ''
  }
}

export function codeSignDetailsMetaParts(
  cs: CodeSignDetails,
  strings: Strings,
  formatDate: (iso: string) => string,
): string[] {
  const parts: string[] = []
  if (isCodeSignIntegrityBroken(cs.integrity)) {
    const origin =
      cs.status === 'apple_app_store'
        ? strings.detailsCodeSignOriginAppStore
        : cs.status === 'apple_developer'
          ? strings.detailsCodeSignOriginDeveloper
          : cs.status === 'self_signed'
            ? strings.detailsCodeSignOriginSelfSigned
            : ''
    if (origin) parts.push(`${strings.detailsCodeSignOriginPrefix} ${origin}`)
  }
  if (cs.signer) parts.push(cs.signer)
  if (cs.teamId) parts.push(strings.detailsCodeSignTeam(cs.teamId))
  if (cs.status === 'apple_developer') {
    if (cs.profileExpiresAt) {
      const formatted = formatDate(cs.profileExpiresAt)
      parts.push(
        cs.profileExpired
          ? strings.detailsCodeSignProfileExpired(formatted)
          : strings.detailsCodeSignProfileUntil(formatted),
      )
    }
    if (cs.certExpiresAt && (cs.certExpired || !cs.profileExpiresAt)) {
      const formatted = formatDate(cs.certExpiresAt)
      parts.push(
        cs.certExpired
          ? strings.detailsCodeSignCertExpired(formatted)
          : strings.detailsCodeSignCertUntil(formatted),
      )
    }
  }
  return parts
}

function developerHostingReason(item: HostingPreflightItem, strings: Strings): string {
  let base: string
  if (!item.hasProvisioningProfile) {
    base = strings.hostingSigReasonNoProfile
  } else {
    switch (item.profileType) {
      case 'enterprise':
        base = strings.hostingSigReasonEnterprise
        break
      case 'ad_hoc':
        base =
          item.profileDeviceCount > 0
            ? strings.hostingSigReasonAdHocDevices(item.profileDeviceCount)
            : strings.hostingSigReasonAdHoc
        break
      case 'development':
        base =
          item.profileDeviceCount > 0
            ? strings.hostingSigReasonDevelopmentDevices(item.profileDeviceCount)
            : strings.hostingSigReasonDevelopment
        break
      case 'app_store_upload':
        base = strings.hostingSigReasonAppStoreUpload
        break
      case 'testflight':
        base = strings.hostingSigReasonTestFlight
        break
      default:
        base = strings.hostingSigReasonDeveloper
        break
    }
  }
  if (item.profileExpired && item.certExpired) {
    return `${base}; ${strings.hostingSigExpiredBoth}`
  }
  if (item.profileExpired) {
    return `${base}; ${strings.hostingSigExpiredProfile}`
  }
  if (item.certExpired) {
    return `${base}; ${strings.hostingSigExpiredCert}`
  }
  return base
}

function integrityReason(integrity: CodeSignDetails['integrity'], strings: Strings): string {
  switch (integrity) {
    case 'executable_mismatch':
      return strings.hostingSigReasonIntegrityExec
    case 'metadata_mismatch':
      return strings.hostingSigReasonIntegrityMeta
    case 'mismatch':
      return strings.hostingSigReasonIntegrityBoth
    default:
      return ''
  }
}

export function hostingSignatureReason(item: HostingPreflightItem, strings: Strings): string {
  if (item.codeSignStatus === 'apple_app_store' || item.codeSignStatus === 'apple_developer') {
    const broken = integrityReason(item.codeSignIntegrity, strings)
    if (broken) return broken
  }
  switch (item.codeSignStatus) {
    case 'unsigned':
      return strings.hostingSigReasonUnsigned
    case 'self_signed':
      return strings.hostingSigReasonSelfSigned
    case 'invalid':
      return strings.hostingSigReasonInvalid
    case 'apple_developer':
      return developerHostingReason(item, strings)
    default:
      return integrityReason(item.codeSignIntegrity, strings) || strings.hostingSigReasonOther
  }
}

export function hostingSignatureTone(item: HostingPreflightItem): 'danger' | 'warning' {
  return item.signature === 'invalid' ? 'danger' : 'warning'
}
