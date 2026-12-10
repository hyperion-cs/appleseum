// Account profile.
export const ru = {
  profileAccounts: 'Аккаунты Apple',
  profileAccountsHint:
    'У каждого аккаунта свой каталог и библиотека. Очередь загрузок возобновится, когда вы вернётесь к аккаунту.',
  profileAccountActive: 'Текущий',
  profileSwitchAccount: 'Переключиться',
  profileAddAccount: 'Добавить аккаунт',
  profileCatalog: 'Приложений в каталоге',
  profileCatalogValue: (total: number, delisted: number) =>
    `${total}, из них ${delisted} скрыты в App Store`,
  profileDrmKey: 'DRM-ключ аккаунта (FairPlay)',
  profileDrmReady: 'Получен',
  profileDrmPending: 'Получаем в фоне…',
  profileDrmLimit: 'Не получен: занято 5 / 5 слотов',
  profileDrmFailed: 'Не удалось получить',
  profileDrmAbsent: 'Отсутствует',
  profileDrmRetry: 'Получить',
  profileDrmLimitHint:
    'Освободите слот на другом Mac (App Store / iTunes) и нажмите «Получить» — или импортируйте готовый ключ в Настройках.',
  profileLoading: 'Загружаем данные профиля…',
  profileSignedInAt: 'Вход выполнен',
  profileAutoRelogin: 'Автоматический повторный вход',
  profileAutoReloginOn: 'Включён',
  profileAutoReloginOff: 'Выключен (пароль не сохранён)',
  email: 'Apple ID',
  profileName: 'Имя',
  accountId: 'ID аккаунта',
  country: 'Страна App Store',
}

export const en: typeof ru = {
  profileAccounts: 'Apple accounts',
  profileAccountsHint:
    'Each account keeps its own catalog and library. Queued downloads resume when you switch back to that account.',
  profileAccountActive: 'Current',
  profileSwitchAccount: 'Switch to',
  profileAddAccount: 'Add account',
  profileCatalog: 'Apps in the catalog',
  profileCatalogValue: (total: number, delisted: number) =>
    `${total}, of which ${delisted} are delisted`,
  profileDrmKey: 'Account DRM key (FairPlay)',
  profileDrmReady: 'Ready',
  profileDrmPending: 'Obtaining in background…',
  profileDrmLimit: 'Not obtained: 5 / 5 slots used',
  profileDrmFailed: 'Failed to obtain',
  profileDrmAbsent: 'Absent',
  profileDrmRetry: 'Get',
  profileDrmLimitHint:
    'Free up a slot on another Mac (App Store / iTunes) and click Get — or import an existing key in Settings.',
  profileLoading: 'Loading profile…',
  profileSignedInAt: 'Signed in at',
  profileAutoRelogin: 'Automatic re-sign-in',
  profileAutoReloginOn: 'Enabled',
  profileAutoReloginOff: 'Off (password not saved)',
  email: 'Apple ID',
  profileName: 'Name',
  accountId: 'Account ID',
  country: 'App Store country',
}
