import * as common from './groups/common.ts'
import * as login from './groups/login.ts'
import * as catalog from './groups/catalog.ts'
import * as library from './groups/library.ts'
import * as hosting from './groups/hosting.ts'
import * as settings from './groups/settings.ts'
import * as profile from './groups/profile.ts'
import * as debug from './groups/debug.ts'
import * as storeAdmin from './groups/storeAdmin.ts'
import * as errors from './groups/errors.ts'

// A group per screen keeps parallel changes apart; keys are unique across groups.
export const ru = {
  ...common.ru,
  ...login.ru,
  ...catalog.ru,
  ...library.ru,
  ...hosting.ru,
  ...settings.ru,
  ...profile.ru,
  ...debug.ru,
  ...storeAdmin.ru,
  ...errors.ru,
}
export type Strings = typeof ru
export const en: Strings = {
  ...common.en,
  ...login.en,
  ...catalog.en,
  ...library.en,
  ...hosting.en,
  ...settings.en,
  ...profile.en,
  ...debug.en,
  ...storeAdmin.en,
  ...errors.en,
}
