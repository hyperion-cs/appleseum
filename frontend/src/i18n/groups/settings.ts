// Virtual device settings and DRM keyring.
export const ru = {
  settingsLoading: 'Загрузка настроек…',
  deviceTitle: 'Виртуальные устройства Apple',
  deviceDescription:
    'Профили виртуальных устройств для запросов к Apple. Можно перенести на другое физическое устройство, чтобы не создавать лишние устройства в аккаунте и избежать повторной 2FA.',
  deviceIdentity: 'Идентификаторы и совместимость',
  deviceModel: 'Модель',
  deviceOs: 'Версия macOS',
  deviceOsHelp:
    'Список зависит от модели; номер сборки подставляется автоматически. Можно менять без потери сессии: идентификаторы устройства сохраняются.',
  deviceId: 'ID устройства',
  deviceIdHelp:
    'Уникальный идентификатор виртуального устройства. Создаётся автоматически и не меняется после создания.',
  deviceGuidHelp:
    'Короткий идентификатор виртуального устройства. Вычисляется из ID устройства и не меняется.',
  deviceSerialNumber: 'Серийный номер',
  deviceSerialNumberHelp:
    'Серийный номер виртуального устройства для запросов к Apple. Вычисляется из ID устройства и не меняется.',
  deviceName: 'Имя устройства',
  deviceSettingsHeading: 'Параметры устройства',
  deviceRename: 'Переименовать устройство',
  deviceRenameHint: 'Переименование доступно после входа с этим устройством',
  deviceRenameSave: 'Сохранить имя',
  deviceRenameFailedTitle: 'Не удалось переименовать устройство',
  deviceRenameReauthTitle: 'Требуется повторный вход',
  deviceRenameReauthMessage:
    'Имя не изменилось: нужно заново войти в аккаунт. После этого вернитесь сюда и попробуйте ещё раз.',
  deviceModelHelp:
    'Аппаратная модель виртуального устройства. Выбирается случайно при создании; можно изменить только до первого входа с этим устройством.',
  deviceProvisioning: 'Активация в Apple',
  deviceProvisioningHelp:
    'Активация устройства в Apple проходит в два этапа: IdMS — когда Apple принимает устройство при входе, AMD — после завершения входа. После активации модель нельзя изменить.',
  deviceProvisioningNone: 'Нет',
  deviceProvisioningIdms: 'Частично (IdMS)',
  deviceProvisioningFull: 'Готово (IdMS + AMD)',
  deviceLocale: 'Локаль',
  deviceLocaleHelp:
    'Язык и регион виртуального устройства в формате BCP 47. Не меняет регион App Store вашего аккаунта.',
  deviceTimeZone: 'Часовой пояс',
  deviceTimeZoneHelp: 'Часовой пояс виртуального устройства.',
  saveSettings: 'Сохранить',
  devicesEmpty: 'Виртуальных устройств пока нет.',
  devicesEmptyGuest: 'Войдите в аккаунт или добавьте устройство заранее.',
  devicesSearch: 'Поиск устройств',
  devicesCurrentBadge: 'Текущее',
  devicesUpdatedAt: 'Обновлён',
  devicesAdd: 'Добавить',
  devicesDetails: 'Детали',
  devicesSetCurrent: 'Сделать текущим',
  devicesExport: 'Экспорт',
  devicesAddTitle: 'Добавить устройство',
  devicesAddCreateHint:
    'Создать новый чистый профиль виртуального устройства со случайными идентификаторами.',
  devicesAddCreate: 'Создать новое устройство',
  devicesImportHeading: 'Импортировать готовое устройство',
  devicesImportData: 'Данные устройства',
  devicesImportHint:
    'Вставьте скопированный профиль или выберите файл .json (одно или несколько устройств).',
  devicesImportAction: 'Импортировать',
  devicesExportTitle: (count: number) =>
    count === 1 ? 'Экспортировать устройство' : `Экспортировать устройства (${count} шт.)`,
  devicesExportHintSingle:
    'Профиль включает идентификаторы и состояние авторизации устройства. Скопируйте данные или сохраните файл .json.',
  devicesExportHintBatch: (count: number) =>
    `Выбрано устройств: ${count}. Сохраните их в общий файл .json для переноса или резервной копии.`,
  devicesDetailsTitle: 'Детали устройства',
  devicesSetCurrentTitle: 'Переключить текущее устройство?',
  devicesSetCurrentConfirm:
    'Выбранное устройство станет активным для запросов к Apple. Текущая сессия аккаунта будет завершена.',
  devicesDeleteSelectedTitle: (count: number) =>
    count === 1 ? 'Удалить устройство?' : `Удалить выбранные устройства (${count} шт.)?`,
  devicesDeleteConfirmText:
    'Выбранные профили виртуальных устройств будут удалены с сервера. Активное устройство защищено от удаления.',
  devicesDeleteConfirmGuestText: 'Выбранные профили виртуальных устройств будут удалены с сервера.',
  drmKeyringTitle: 'Связка DRM-ключей',
  drmKeyringDescription:
    'Сохранённые DRM-ключи аккаунтов (FairPlay). Позволяют проверять и переупаковывать приложения под нужный аккаунт.',
  drmKeyringEmpty: 'Сохранённых DRM-ключей пока нет.',
  drmKeyringAdd: 'Добавить ключ',
  drmKeyringExport: 'Экспорт',
  drmKeyringCurrentAccount: 'Текущий аккаунт',
  drmKeyringCurrentBadge: 'Текущий',
  drmKeyringSourceAuto: 'Получен автоматически',
  drmKeyringSourceImported: 'Импортирован',
  drmKeyringSourceOneTime: 'Одноразовый вход',
  drmKeyringAccount: 'Аккаунт',
  drmKeyringDsid: 'DSID',
  drmKeyringKeyIds: 'Поколение',
  drmKeyringSource: 'Источник',
  drmKeyringUpdatedAt: 'Обновлён',
  drmKeyringSearch: 'Поиск ключей',
  drmKeyringDeleteSelectedTitle: (count: number) =>
    count === 1 ? 'Удалить DRM-ключ?' : `Удалить выбранные DRM-ключи (${count} шт.)?`,
  drmKeyringAddTitle: 'Добавить DRM-ключ',
  drmKeyringImportLabel: 'Метка аккаунта (необязательно)',
  drmKeyringImportData: 'Содержимое ключа',
  drmKeyringImportHint: 'Вставьте скопированный ключ или выберите файл .json.',
  settingsChooseFile: 'Выбрать файл',
  drmKeyringExportTitle: 'Экспортировать DRM-ключ',
  drmKeyringExportHint:
    'Храните ключ в надёжном месте. Вы можете скопировать его в буфер обмена или сохранить в файл .json.',
  settingsCopy: 'Скопировать',
  settingsCopied: 'Скопировано',
  settingsDownloadFile: 'Скачать файл',
  drmKeyringDeleteConfirmText:
    'DRM-ключ (FairPlay) выбранного аккаунта будет удалён из связки на этом сервере. Скачанные .ipa и данные для привязки сохранятся.',
}

export const en: typeof ru = {
  settingsLoading: 'Loading settings…',
  deviceTitle: 'Apple virtual devices',
  deviceDescription:
    'Virtual device profiles for Apple requests. You can transfer a profile to another physical device to avoid adding extra devices to your account and extra 2FA prompts.',
  deviceIdentity: 'Identifiers and compatibility',
  deviceModel: 'Model',
  deviceOs: 'macOS version',
  deviceOsHelp:
    'Available versions depend on the model; the build number is filled in automatically. Editable without losing the session: device identifiers are kept.',
  deviceId: 'Device ID',
  deviceIdHelp:
    'Unique identifier of the virtual device. Generated automatically and kept unchanged after creation.',
  deviceGuidHelp:
    'Short identifier of the virtual device. Derived from the device ID and does not change.',
  deviceSerialNumber: 'Serial number',
  deviceSerialNumberHelp:
    'Serial number of the virtual device used in Apple requests. Derived from the device ID and does not change.',
  deviceName: 'Device name',
  deviceSettingsHeading: 'Device settings',
  deviceRename: 'Rename device',
  deviceRenameHint: 'Renaming is available after signing in with this device',
  deviceRenameSave: 'Save name',
  deviceRenameFailedTitle: 'Could not rename device',
  deviceRenameReauthTitle: 'Sign-in required',
  deviceRenameReauthMessage:
    'The name was not changed: you need to sign in to your account again. Afterward, return here and try again.',
  deviceModelHelp:
    'Hardware model of the virtual device. Chosen randomly on creation; editable only before the first sign-in with this device.',
  deviceProvisioning: 'Apple provisioning',
  deviceProvisioningHelp:
    'Virtual device provisioning with Apple happens in two steps: IdMS when Apple accepts the device during sign-in, and AMD once sign-in completes. Once provisioned, the model can no longer be changed.',
  deviceProvisioningNone: 'None',
  deviceProvisioningIdms: 'Partial (IdMS)',
  deviceProvisioningFull: 'Ready (IdMS + AMD)',
  deviceLocale: 'Locale',
  deviceLocaleHelp:
    'Language and region of the virtual device in BCP 47 format. Does not change your account’s App Store region.',
  deviceTimeZone: 'Time zone',
  deviceTimeZoneHelp: 'Time zone of the virtual device.',
  saveSettings: 'Save',
  devicesEmpty: 'No virtual devices saved yet.',
  devicesEmptyGuest: 'Sign in to your account or add a device in advance.',
  devicesSearch: 'Search devices',
  devicesCurrentBadge: 'Current',
  devicesUpdatedAt: 'Updated',
  devicesAdd: 'Add',
  devicesDetails: 'Details',
  devicesSetCurrent: 'Set as current',
  devicesExport: 'Export',
  devicesAddTitle: 'Add device',
  devicesAddCreateHint: 'Create a fresh virtual device profile with new random identifiers.',
  devicesAddCreate: 'Create new device',
  devicesImportHeading: 'Import existing device',
  devicesImportData: 'Device data',
  devicesImportHint: 'Paste a copied device profile or choose a .json file (one or more devices).',
  devicesImportAction: 'Import',
  devicesExportTitle: (count: number) =>
    count === 1 ? 'Export device' : `Export devices (${count})`,
  devicesExportHintSingle:
    'The profile contains device identifiers and authorization state. Copy it to the clipboard or download a .json file.',
  devicesExportHintBatch: (count: number) =>
    `${count} devices selected. Download them as a .json file for transfer or backup.`,
  devicesDetailsTitle: 'Device details',
  devicesSetCurrentTitle: 'Switch current device?',
  devicesSetCurrentConfirm:
    'The selected device will become active for Apple requests. Your current account session will be signed out.',
  devicesDeleteSelectedTitle: (count: number) =>
    count === 1 ? 'Delete device?' : `Delete selected devices (${count})?`,
  devicesDeleteConfirmText:
    'The selected virtual device profiles will be removed from the server. The active device cannot be deleted.',
  devicesDeleteConfirmGuestText:
    'The selected virtual device profiles will be removed from the server.',
  drmKeyringTitle: 'DRM keyring',
  drmKeyringDescription:
    'Saved account DRM keys (FairPlay). Used to verify and prepare apps for target accounts.',
  drmKeyringEmpty: 'No DRM keys saved yet.',
  drmKeyringAdd: 'Add key',
  drmKeyringExport: 'Export',
  drmKeyringCurrentAccount: 'Current account',
  drmKeyringCurrentBadge: 'Current',
  drmKeyringSourceAuto: 'Obtained automatically',
  drmKeyringSourceImported: 'Imported',
  drmKeyringSourceOneTime: 'One-time sign-in',
  drmKeyringAccount: 'Account',
  drmKeyringDsid: 'DSID',
  drmKeyringKeyIds: 'Generation',
  drmKeyringSource: 'Source',
  drmKeyringUpdatedAt: 'Updated',
  drmKeyringSearch: 'Search keys',
  drmKeyringDeleteSelectedTitle: (count: number) =>
    count === 1 ? 'Delete DRM key?' : `Delete selected DRM keys (${count})?`,
  drmKeyringAddTitle: 'Add DRM key',
  drmKeyringImportLabel: 'Account label (optional)',
  drmKeyringImportData: 'Key content',
  drmKeyringImportHint: 'Paste the copied key or choose a .json file.',
  settingsChooseFile: 'Choose file',
  drmKeyringExportTitle: 'Export DRM key',
  drmKeyringExportHint:
    'Keep this key safe. You can copy it to the clipboard or download it as a .json file.',
  settingsCopy: 'Copy',
  settingsCopied: 'Copied',
  settingsDownloadFile: 'Download file',
  drmKeyringDeleteConfirmText:
    'This account’s FairPlay DRM key will be removed from the server keyring. Downloaded apps and rebinding data will be kept.',
}
