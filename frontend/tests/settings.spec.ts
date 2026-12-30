import { devices, type Locator, type Page } from '@playwright/test'
import { test, expect, devicePlatform, deviceModels, deviceVersions, fakeApi } from './fixtures.ts'

async function openFirstDeviceDetails(page: Page) {
  const row = page.locator('.devices-table tbody tr').first()
  await expect(row).toBeVisible()
  await row.locator('td.app-cell').dblclick()
  const details = page.getByRole('dialog', { name: 'Детали устройства', exact: true })
  await expect(details).toBeVisible()
  return details
}

async function pickOption(page: Page, scope: Locator | Page, label: string, value: string) {
  await scope.getByRole('button', { name: label, exact: true }).click()
  const dialog = page.getByRole('dialog', { name: label, exact: true })
  if (await dialog.getByRole('combobox').count()) {
    await dialog.getByRole('combobox').fill(value)
    await dialog.getByRole('option').click()
  } else await dialog.getByRole('option').filter({ hasText: value }).click()
  await expect(dialog).toHaveCount(0)
}

for (const width of [375, 1_280]) {
  test(`settings help icons align with labels at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    await fakeApi(page, false, false, false, true)
    await page.goto('/settings')
    const details = await openFirstDeviceDetails(page)
    await expect(details.locator('.device-field-label')).toHaveCount(4)
    for (const field of await details.locator('.device-field-label').all()) {
      expect(
        await field.evaluate((node) => {
          const label = node.querySelector('label')!.getBoundingClientRect()
          const button = node.querySelector('button')!.getBoundingClientRect()
          const icon = node.querySelector('button span')!.getBoundingClientRect()
          return (
            Math.abs((label.top + label.bottom - icon.top - icon.bottom) / 2) <= 1 &&
            button.width >= 44 &&
            button.height >= 44
          )
        }),
      ).toBe(true)
    }
    await expect(details.locator('.field-help')).toHaveCount(7)
    await details.getByRole('button', { name: 'Справка: Локаль', exact: true }).click()
    const help = page.getByRole('dialog', { name: 'Локаль', exact: true })
    await expect(help).toContainText('BCP 47')
    await help.getByRole('button', { name: 'Закрыть', exact: true }).click()
    await expect(help).toHaveCount(0)
  })
}

for (const width of [375, 768, 1_280]) {
  test(`unified request locale and time zone save independently at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 })
    await fakeApi(page, false, false, false, true)
    const defaults = { locale: 'en-US', timeZone: 'UTC' }
    let settings = { ...defaults }
    await page.route(/\/api\/admin\/devices(\/[^/]+)?$/, async (route) => {
      if (route.request().method() === 'PUT') settings = route.request().postDataJSON()
      const device = {
        id: '00000000-0000-4000-8000-000000000001',
        deviceId: '00000000-0000-4000-8000-000000000001',
        guid: '000000000000',
        serialNumber: 'G8W9K2M4P7',
        machineName: 'Orpheseum',
        defMachineName: 'Orpheseum',
        modelName: 'MacBook Pro (16″, M1 Pro, 2021)',
        settings: { ...devicePlatform, ...settings },
        updatedAt: '2026-10-25T10:00:00Z',
        current: true,
        modelLocked: false,
        canRename: false,
        provisioning: 'none',
      }
      await route.fulfill({
        json:
          route.request().method() === 'PUT'
            ? device
            : { items: [device], models: deviceModels, osVersions: deviceVersions },
      })
    })
    await page.goto('/settings')
    const details = await openFirstDeviceDetails(page)
    await expect(details.locator('.device-field .choice-trigger')).toHaveCount(4)
    await expect(page.locator('select')).toHaveCount(0)
    await expect(details.getByRole('button', { name: 'Локаль', exact: true })).toHaveText('en-US')
    if (width === 1_280) {
      await details.getByRole('button', { name: 'Закрыть', exact: true }).last().click()
      await page.getByRole('button', { name: 'English', exact: true }).click()
      const enRow = page.locator('.devices-table tbody tr').first()
      await enRow.locator('td.app-cell').dblclick()
      const enDetails = page.getByRole('dialog', { name: 'Device details', exact: true })
      await expect(enDetails.getByRole('button', { name: 'Locale', exact: true })).toHaveText(
        'en-US',
      )
      await enDetails.getByRole('button', { name: 'Close', exact: true }).last().click()
      await page.getByRole('button', { name: 'Русский', exact: true }).click()
      await openFirstDeviceDetails(page)
    }
    await pickOption(page, details, 'Локаль', 'ru-KZ')
    await expect(details.getByRole('button', { name: 'Часовой пояс', exact: true })).toContainText(
      'UTC',
    )
    await pickOption(page, details, 'Часовой пояс', 'Asia/Almaty')
    await expect(details.getByRole('button', { name: 'Локаль', exact: true })).toContainText(
      'ru-KZ',
    )
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    for (const select of await details.locator('.device-field .choice-trigger').all()) {
      expect((await select.boundingBox())!.height).toBeGreaterThanOrEqual(44)
    }
    if (width === 1_280) {
      const fields = await details
        .locator('.device-field')
        .evaluateAll((nodes) => nodes.map((node) => node.getBoundingClientRect().top))
      expect(Math.abs(fields[0]! - fields[1]!)).toBeLessThanOrEqual(1)
      expect(Math.abs(fields[2]! - fields[3]!)).toBeLessThanOrEqual(1)
    }
    await details.getByRole('button', { name: 'Сохранить', exact: true }).click()
    await expect(details).toHaveCount(0)
    expect(settings).toEqual({
      ...devicePlatform,
      locale: 'ru-KZ',
      timeZone: 'Asia/Almaty',
    })
    await page.reload()
    const reloaded = await openFirstDeviceDetails(page)
    await expect(reloaded.getByRole('button', { name: 'Локаль', exact: true })).toContainText(
      'ru-KZ',
    )
    await expect(reloaded.getByRole('button', { name: 'Часовой пояс', exact: true })).toContainText(
      'Asia/Almaty',
    )
  })
}

for (const width of [375, 1_280]) {
  test(`device model and macOS choices stay compatible and persist at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 })
    await fakeApi(page, false, false, false, true)
    const defaults = { ...devicePlatform, locale: 'en-US', timeZone: 'UTC' }
    let settings = { ...defaults },
      writes = 0,
      identity = 1
    await page.route(/\/api\/admin\/devices(\/[^/]+)?$/, (route) => {
      if (route.request().method() === 'PUT') {
        const next = route.request().postDataJSON()
        if (next.model !== settings.model) identity++
        settings = next
        writes++
      }
      const model = deviceModels.find((m: { id: string }) => m.id === settings.model)
      const device = {
        id: '00000000-0000-4000-8000-000000000001',
        deviceId: `00000000-0000-4000-8000-00000000000${identity}`,
        guid: `00000000000${identity}`,
        serialNumber: `G8W9K2M4P${identity}`,
        machineName: 'Orpheseum',
        defMachineName: 'Orpheseum',
        modelName: model?.name ?? settings.model,
        settings,
        updatedAt: '2026-10-25T10:00:00Z',
        current: true,
        modelLocked: false,
        canRename: false,
        provisioning: 'none',
      }
      return route.fulfill({
        json:
          route.request().method() === 'PUT'
            ? device
            : { items: [device], models: deviceModels, osVersions: deviceVersions },
      })
    })
    await page.goto('/settings')
    let details = await openFirstDeviceDetails(page)
    await expect(details.getByText('Configurator 2.21')).toHaveCount(0)
    await details.getByRole('button', { name: 'Модель', exact: true }).click()
    let dialog = page.getByRole('dialog', { name: 'Модель', exact: true })
    await expect(dialog.getByRole('option')).toHaveCount(deviceModels.length)
    const labels = await dialog.innerText()
    expect(deviceModels.some((model: { id: string }) => labels.includes(model.id))).toBe(false)
    await expect(dialog.getByRole('option').first()).toContainText(String(deviceModels[0].year))
    await dialog.getByRole('combobox').fill('MacBookPro16,1')
    await dialog.getByRole('option').click()
    await expect(dialog).toHaveCount(0)
    const os = details.getByRole('button', { name: 'Версия macOS', exact: true })
    await expect(os).toHaveText('macOS 26.5')
    await os.click()
    dialog = page.getByRole('dialog', { name: 'Версия macOS', exact: true })
    expect(await dialog.getByRole('option').allTextContents()).toEqual(['macOS 26.5'])
    await dialog.getByRole('option', { name: 'macOS 26.5', exact: true }).click()
    await expect(dialog).toHaveCount(0)
    expect(writes).toBe(0)
    await details.getByRole('button', { name: 'Сохранить', exact: true }).click()
    const warning = page.getByRole('dialog', { name: 'Сменить модель устройства?', exact: true })
    await expect(warning).toContainText('новые идентификаторы устройства')
    await expect(warning).toContainText('двухфакторной аутентификации')
    await expect(warning).not.toContainText('Каталог и скачанные IPA')
    expect(writes).toBe(0)
    await warning.getByRole('button', { name: 'Отмена', exact: true }).click()
    await expect(warning).toHaveCount(0)
    expect(writes).toBe(0)
    await details.getByRole('button', { name: 'Сохранить', exact: true }).click()
    await warning.getByRole('button', { name: 'Изменить', exact: true }).click()
    await expect(details).toHaveCount(0)
    expect(identity).toBe(2)
    await expect(page.locator('.devices-table')).toContainText('000000000002')
    expect(settings).toEqual({
      model: 'MacBookPro16,1',
      osVersion: '26.5',
      locale: 'en-US',
      timeZone: 'UTC',
    })
    await page.reload()
    details = await openFirstDeviceDetails(page)
    await expect(details.getByRole('button', { name: 'Версия macOS', exact: true })).toHaveText(
      'macOS 26.5',
    )
    await pickOption(page, details, 'Модель', 'MacBook Air (15″, M3, 2024)')
    await expect(details.getByRole('button', { name: 'Версия macOS', exact: true })).toHaveText(
      'macOS 26.5',
    )
    await details.getByRole('button', { name: 'Версия macOS', exact: true }).click()
    dialog = page.getByRole('dialog', { name: 'Версия macOS', exact: true })
    expect(await dialog.getByRole('option').allTextContents()).toEqual(['macOS 26.5'])
    await dialog.getByRole('option', { name: 'macOS 26.5', exact: true }).click()
    await expect(dialog).toHaveCount(0)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    await details.getByRole('button', { name: 'Сохранить', exact: true }).click()
    await page
      .getByRole('dialog', { name: 'Сменить модель устройства?', exact: true })
      .getByRole('button', { name: 'Изменить', exact: true })
      .click()
    await expect(details).toHaveCount(0)
    expect(identity).toBe(3)
    const alternateOs = deviceVersions.find(
      (v: { version: string }) => v.version !== settings.osVersion,
    )?.version
    if (alternateOs) {
      // An OS-only update keeps the identity and needs no destructive confirmation.
      details = await openFirstDeviceDetails(page)
      await pickOption(page, details, 'Версия macOS', alternateOs)
      await details.getByRole('button', { name: 'Сохранить', exact: true }).click()
      await expect(details).toHaveCount(0)
      expect(identity).toBe(3)
      expect(settings.osVersion).toBe(alternateOs)
      expect(writes).toBe(3)
    } else {
      expect(writes).toBe(2)
    }
  })
}

test('settings failure replaces its confirmation with an acknowledgement', async ({ page }) => {
  await fakeApi(page, true, false, false, true)
  await page.route('**/api/admin/devices/*', async (route) => {
    if (route.request().method() === 'PUT') {
      await route.fulfill({ status: 503, json: { code: 'storage_failed' } })
      return
    }
    await route.fallback()
  })
  await page.goto('/settings')
  const details = await openFirstDeviceDetails(page)
  await pickOption(page, details, 'Модель', 'MacBookPro16,1')
  await details.getByRole('button', { name: 'Сохранить', exact: true }).click()
  const confirm = page.getByRole('dialog').last()
  await expect(confirm).toHaveAccessibleName('Сменить модель устройства?')
  await confirm.getByRole('button', { name: 'Изменить', exact: true }).click()
  await expect(confirm).toHaveAccessibleName('Действие не выполнено')
  await expect(confirm.getByRole('button', { name: 'Изменить', exact: true })).toHaveCount(0)
  await expect(confirm.getByRole('alert')).toBeVisible()
  await confirm.getByRole('button', { name: 'Понятно', exact: true }).click()
  await expect(page.getByRole('dialog')).toHaveCount(1)
})

test('settings keep saved values outside the lists and help remains available while signed in', async ({
  page,
}) => {
  await fakeApi(page, true, false, false, true)
  const settings = {
    locale: 'en-EU',
    timeZone: 'Etc/GMT+3',
  }
  await page.route('**/api/admin/devices', (route) =>
    route.fulfill({
      json: {
        items: [
          {
            id: '00000000-0000-4000-8000-000000000001',
            deviceId: '00000000-0000-4000-8000-000000000001',
            guid: '000000000000',
            serialNumber: 'G8W9K2M4P7',
            machineName: 'Orpheseum',
            defMachineName: 'Orpheseum',
            modelName: deviceModels.find(
              (model: { id: string }) => model.id === devicePlatform.model,
            ).name,
            settings: { ...devicePlatform, ...settings },
            updatedAt: '2026-10-25T10:00:00Z',
            current: true,
            modelLocked: false,
            provisioning: 'none',
          },
        ],
        models: deviceModels,
        osVersions: deviceVersions,
      },
    }),
  )
  await page.goto('/settings')
  const details = await openFirstDeviceDetails(page)
  for (const [label, value] of [
    [
      'Модель',
      deviceModels.find((model: { id: string }) => model.id === devicePlatform.model).name,
    ],
    ['Локаль', 'en-EU'],
    ['Часовой пояс', 'Etc/GMT+3'],
  ]) {
    await expect(details.getByRole('button', { name: label!, exact: true })).toContainText(value!)
    await expect(details.getByRole('button', { name: label!, exact: true })).toBeEnabled()
  }
  await expect(details.getByRole('button', { name: 'Версия macOS', exact: true })).toBeEnabled()
  await details.getByRole('button', { name: 'Справка: Локаль', exact: true }).click()
  await expect(page.getByRole('dialog', { name: 'Локаль', exact: true })).toBeVisible()
})

test('custom choices support keyboard search, cancellation and desktop dismissal', async ({
  page,
}) => {
  await page.setViewportSize({ width: 1_280, height: 800 })
  await fakeApi(page, false, false, false, true)
  await page.goto('/settings')
  const details = await openFirstDeviceDetails(page)
  const trigger = details.getByRole('button', { name: 'Локаль', exact: true })
  await trigger.focus()
  await trigger.press('ArrowDown')
  let dialog = page.getByRole('dialog', { name: 'Локаль', exact: true })
  const search = dialog.getByRole('combobox')
  await expect(search).toBeFocused()
  const initialBounds = await dialog.boundingBox()
  await search.fill('fr-CA')
  await expect(dialog.getByRole('option')).toHaveCount(1)
  const filteredBounds = await dialog.boundingBox()
  expect(filteredBounds?.x).toBe(initialBounds?.x)
  expect(filteredBounds?.y).toBe(initialBounds?.y)
  expect(filteredBounds?.width).toBe(initialBounds?.width)
  expect(
    Math.abs((filteredBounds?.height ?? 0) - (initialBounds?.height ?? 0)),
  ).toBeLessThanOrEqual(1)
  await search.press('Enter')
  await expect(trigger).toBeFocused()
  await expect(trigger).toContainText('fr-CA')
  await trigger.click()
  dialog = page.getByRole('dialog', { name: 'Локаль', exact: true })
  await dialog.getByRole('combobox').fill('no matching value 987654')
  await expect(dialog.getByRole('status')).toHaveText('Ничего не найдено')
  const emptyBounds = await dialog.boundingBox()
  expect(emptyBounds?.x).toBe(initialBounds?.x)
  expect(emptyBounds?.y).toBe(initialBounds?.y)
  expect(emptyBounds?.width).toBe(initialBounds?.width)
  expect(Math.abs((emptyBounds?.height ?? 0) - (initialBounds?.height ?? 0))).toBeLessThanOrEqual(1)
  await dialog.getByRole('combobox').press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(trigger).toBeFocused()
  await expect(trigger).toContainText('fr-CA')
  await trigger.click()
  await details.getByRole('heading', { name: 'Детали устройства', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await trigger.click()
  await dialog.getByRole('combobox').press('Tab')
  await expect(dialog).toHaveCount(0)
  await expect(
    details.getByRole('button', { name: 'Справка: Часовой пояс', exact: true }),
  ).toBeFocused()
})

test('custom choices keep the selected time zone visible and fit a short desktop viewport', async ({
  page,
}) => {
  await page.setViewportSize({ width: 900, height: 440 })
  await fakeApi(page, false, false, false, true)
  await page.goto('/settings')
  const details = await openFirstDeviceDetails(page)
  const trigger = details.getByRole('button', { name: 'Часовой пояс', exact: true })
  await trigger.scrollIntoViewIfNeeded()
  await trigger.click()
  const dialog = page.getByRole('dialog', { name: 'Часовой пояс', exact: true })
  await expect(dialog.getByRole('option', { name: 'UTC', exact: true })).toHaveAttribute(
    'aria-selected',
    'true',
  )
  const panel = await dialog.boundingBox()
  expect(panel!.y).toBeGreaterThanOrEqual(0)
  expect(panel!.y + panel!.height).toBeLessThanOrEqual(440)
  const list = await dialog.getByRole('listbox').boundingBox()
  const selected = await dialog.getByRole('option', { name: 'UTC', exact: true }).boundingBox()
  expect(selected!.y).toBeGreaterThanOrEqual(list!.y - 1)
  expect(selected!.y + selected!.height).toBeLessThanOrEqual(list!.y + list!.height + 1)
})

test.describe('custom choice sheet on iPhone', () => {
  const device = devices['iPhone 11 Pro']
  test.use({
    viewport: device.viewport,
    userAgent: device.userAgent,
    deviceScaleFactor: device.deviceScaleFactor,
    isMobile: true,
    hasTouch: true,
  })
  test('searches long lists, handles Back and rotation without changing the value', async ({
    page,
  }) => {
    await fakeApi(page, false, false, false, true)
    await page.goto('/settings')
    const details = await openFirstDeviceDetails(page)
    const trigger = details.getByRole('button', { name: 'Часовой пояс', exact: true })
    await trigger.click()
    const dialog = page.getByRole('dialog', { name: 'Часовой пояс', exact: true })
    await expect(dialog).toHaveClass(/sheet-modal/)
    await expect(dialog.getByRole('listbox')).toBeFocused()
    const initialBounds = await dialog.boundingBox()
    await dialog.getByRole('combobox').fill('Almaty')
    expect(await dialog.boundingBox()).toEqual(initialBounds)
    await dialog.getByRole('option', { name: 'Asia/Almaty', exact: true }).tap()
    await expect(trigger).toContainText('Asia/Almaty')
    await expect(dialog).toHaveCount(0)
    await trigger.click()
    await expect(dialog).toBeVisible()
    await page.goBack()
    await expect(dialog).toHaveCount(0)
    await expect(page).toHaveURL('/settings')
    await expect(trigger).toContainText('Asia/Almaty')
    await trigger.click()
    await page.setViewportSize({ width: 812, height: 375 })
    await expect(dialog).toHaveClass(/sheet-modal/)
    const bounds = await dialog.boundingBox()
    expect(bounds!.x).toBeGreaterThanOrEqual(0)
    expect(bounds!.y + bounds!.height).toBeLessThanOrEqual(375)
  })
})

for (const width of [375, 1_280]) {
  test(`macOS changes while signed in without logout or identity changes at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 })
    await fakeApi(page, true, false, false, true)
    let settings = { ...devicePlatform, locale: 'en-US', timeZone: 'UTC' }
    const alternateOs =
      deviceVersions.find((v: { version: string }) => v.version !== devicePlatform.osVersion)
        ?.version ?? '26.6.2'
    const osVersions = deviceVersions.some((v: { version: string }) => v.version === alternateOs)
      ? deviceVersions
      : [{ version: alternateOs }, ...deviceVersions]
    let writes = 0
    const actions: string[] = []
    page.on('request', (request) => {
      if (request.method() === 'POST') actions.push(new URL(request.url()).pathname)
    })
    await page.route(/\/api\/admin\/devices(\/[^/]+)?$/, (route) => {
      if (route.request().method() === 'PUT') {
        settings = route.request().postDataJSON()
        writes++
      }
      const device = {
        id: '00000000-0000-4000-8000-000000000001',
        deviceId: '00000000-0000-4000-8000-000000000001',
        guid: '000000000001',
        serialNumber: 'G8W9K2M4P1',
        machineName: 'Orpheseum',
        defMachineName: 'Orpheseum',
        modelName: 'MacBook Pro (16″, M1 Pro, 2021)',
        settings,
        updatedAt: '2026-10-25T10:00:00Z',
        current: true,
        modelLocked: false,
        canRename: false,
        provisioning: 'none',
      }
      return route.fulfill({
        json:
          route.request().method() === 'PUT'
            ? device
            : { items: [device], models: deviceModels, osVersions },
      })
    })
    await page.goto('/settings')
    const details = await openFirstDeviceDetails(page)
    for (const label of ['Модель', 'Локаль', 'Часовой пояс'])
      await expect(details.getByRole('button', { name: label, exact: true })).toBeEnabled()
    await pickOption(page, details, 'Версия macOS', alternateOs)
    await details.getByRole('button', { name: 'Сохранить', exact: true }).click()
    await expect(details).toHaveCount(0)
    expect(writes).toBe(1)
    expect(settings.osVersion).toBe(alternateOs)
    expect(actions).not.toContain('/api/logout')
    expect(actions).not.toContain('/api/login')
    await page.reload()
    const reloaded = await openFirstDeviceDetails(page)
    await expect(reloaded.getByRole('button', { name: 'Версия macOS', exact: true })).toContainText(
      alternateOs,
    )
    await expect(
      reloaded.getByText('00000000-0000-4000-8000-000000000001', { exact: true }),
    ).toBeVisible()
    await reloaded.getByRole('button', { name: 'Закрыть', exact: true }).last().click()
    await expect(page.getByRole('button', { name: 'Выйти', exact: true })).toBeEnabled()
  })
}

for (const width of [320, 375, 1_280]) {
  test(`saved model names remain complete without technical IDs at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 })
    await fakeApi(page, true, false, false, true)
    const models = deviceModels as Array<{ id: string; name: string; minOs: number; maxOs: number }>
    const longest = models.reduce((a, b) => (a.name.length > b.name.length ? a : b))
    let model = models.find((item) => item.id === devicePlatform.model)!
    await page.route('**/api/admin/devices', (route) =>
      route.fulfill({
        json: {
          items: [
            {
              id: '00000000-0000-4000-8000-000000000001',
              deviceId: '00000000-0000-4000-8000-000000000001',
              guid: '000000000001',
              serialNumber: 'G8W9K2M4P1',
              machineName: 'Orpheseum',
              defMachineName: 'Orpheseum',
              modelName: model.name,
              settings: {
                model: model.id,
                osVersion: deviceVersions.find((version: { version: string }) => {
                  const major = Number(version.version.split('.')[0])
                  return major >= model.minOs && major <= model.maxOs
                }).version,
                locale: 'en-US',
                timeZone: 'America/Argentina/ComodRivadavia',
              },
              updatedAt: '2026-10-25T10:00:00Z',
              current: true,
              modelLocked: false,
              provisioning: 'none',
            },
          ],
          models: deviceModels,
          osVersions: deviceVersions,
        },
      }),
    )
    for (const item of [model, longest]) {
      model = item
      await page.goto('/settings')
      const details = await openFirstDeviceDetails(page)
      const field = details.getByRole('button', { name: 'Модель', exact: true })
      await expect(field).toBeEnabled()
      await expect(field).toHaveText(model.name)
      expect(
        await field.locator('.choice-label').evaluate((node) => {
          const bounds = node.closest('button')!.getBoundingClientRect()
          const range = document.createRange()
          range.selectNodeContents(node)
          return (
            getComputedStyle(node).whiteSpace === 'normal' &&
            node.scrollWidth <= node.clientWidth + 1 &&
            [...range.getClientRects()].every(
              (rect) =>
                rect.left >= bounds.left &&
                rect.right <= bounds.right &&
                rect.top >= bounds.top &&
                rect.bottom <= bounds.bottom,
            )
          )
        }),
      ).toBe(true)
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      )
      const zone = details.getByRole('button', { name: 'Часовой пояс', exact: true })
      await expect(zone).toHaveText('America/Argentina/ComodRivadavia')
      expect(
        await zone
          .locator('.choice-label')
          .evaluate((node) => node.scrollWidth <= node.clientWidth + 1),
      ).toBe(true)
    }
  })
}

test('virtual device manager creates, activates, exports, imports and protects current device', async ({
  page,
}) => {
  await page.setViewportSize({ width: 1_280, height: 900 })
  await fakeApi(page, true, false, false, true)
  await page.goto('/settings')
  const rows = page.locator('.devices-table tbody tr')
  await expect(rows).toHaveCount(1)
  await expect(rows.first()).toContainText('Текущее')

  async function expectSearchInsidePanel() {
    const panelBox = await page.locator('.devices-panel').boundingBox()
    const searchBox = await page.locator('.devices-panel .search').boundingBox()
    expect(panelBox).not.toBeNull()
    expect(searchBox).not.toBeNull()
    expect(searchBox!.x).toBeGreaterThanOrEqual(panelBox!.x - 1)
    expect(searchBox!.x + searchBox!.width).toBeLessThanOrEqual(panelBox!.x + panelBox!.width + 1)
  }

  await expectSearchInsidePanel()

  // Current device is protected from deletion.
  await rows.first().locator('.checkbox').click()
  await expect(
    page.locator('.devices-panel').getByRole('button', { name: /Удалить/ }),
  ).toBeDisabled()
  await expectSearchInsidePanel()
  await page.setViewportSize({ width: 900, height: 900 })
  await expectSearchInsidePanel()
  await page.setViewportSize({ width: 1_280, height: 900 })
  await rows.first().locator('.checkbox').click()

  // Create a second device via Add modal.
  await page
    .locator('.devices-panel')
    .getByRole('button', { name: 'Добавить', exact: true })
    .click()
  const addDialog = page.getByRole('dialog', { name: 'Добавить устройство', exact: true })
  await addDialog.getByRole('button', { name: 'Создать новое устройство', exact: true }).click()
  await expect(addDialog).toHaveCount(0)
  await expect(rows).toHaveCount(2)
  await expect(rows.first()).toContainText('Текущее')

  // Export non-current device, copy check & download state, switch current, and delete old one.
  await rows.nth(1).locator('.checkbox').click()
  await page.locator('.devices-panel').getByRole('button', { name: 'Экспорт', exact: true }).click()
  const exportDialog = page.getByRole('dialog', { name: 'Экспортировать устройство', exact: true })
  await expect(exportDialog.getByRole('button', { name: 'Скопировать', exact: true })).toBeVisible()
  await expect(
    exportDialog.getByRole('button', { name: 'Скачать файл', exact: true }),
  ).toBeVisible()
  await exportDialog.getByRole('button', { name: 'Закрыть', exact: true }).last().click()
  await expect(exportDialog).toHaveCount(0)

  await page
    .locator('.devices-panel')
    .getByRole('button', { name: 'Сделать текущим', exact: true })
    .click()
  const switchDialog = page.getByRole('dialog', {
    name: 'Переключить текущее устройство?',
    exact: true,
  })
  await switchDialog.getByRole('button', { name: 'Сделать текущим', exact: true }).click()
  await expect(switchDialog).toHaveCount(0)
  await expect(rows.first()).toContainText('Aureseum')
  await expect(rows.first()).toContainText('Текущее')

  // Delete the now-inactive previous device.
  await rows.nth(1).locator('.checkbox').click()
  await page
    .locator('.devices-panel')
    .getByRole('button', { name: /Удалить/ })
    .click()
  const deleteDialog = page.getByRole('dialog', { name: 'Удалить устройство?', exact: true })
  await deleteDialog.getByRole('button', { name: 'Удалить', exact: true }).click()
  await expect(deleteDialog).toHaveCount(0)
  await expect(rows).toHaveCount(1)

  // Import a device profile via the Add dialog.
  await page
    .locator('.devices-panel')
    .getByRole('button', { name: 'Добавить', exact: true })
    .click()
  const importDialog = page.getByRole('dialog', { name: 'Добавить устройство', exact: true })
  const token = Buffer.from(
    JSON.stringify({
      v: 1,
      uuid: '11111111-2222-4333-8444-555555555555',
      localUser: 'imported',
      settings: { ...devicePlatform, locale: 'en-US', timeZone: 'UTC' },
    }),
  ).toString('base64')
  await importDialog.getByRole('textbox', { name: 'Данные устройства', exact: true }).fill(token)
  await importDialog.getByRole('button', { name: 'Импортировать', exact: true }).click()
  await expect(importDialog).toHaveCount(0)
  await expect(rows).toHaveCount(2)
  await expect(rows.nth(1)).toContainText('111111112222')

  // Selecting an empty file shows an error and leaves the textarea empty.
  await page
    .locator('.devices-panel')
    .getByRole('button', { name: 'Добавить', exact: true })
    .click()
  const fileDialog = page.getByRole('dialog', { name: 'Добавить устройство', exact: true })
  const fileInput = fileDialog.locator('input[type="file"]')
  const textarea = fileDialog.getByRole('textbox', { name: 'Данные устройства', exact: true })
  await fileInput.setInputFiles({
    name: 'empty.json',
    mimeType: 'application/json',
    buffer: Buffer.from('   '),
  })
  await expect(fileDialog.getByRole('alert')).toBeVisible()
  await expect(textarea).toHaveValue('')

  // Selecting a valid JSON file auto-imports and closes the dialog without filling textarea.
  const fileJson = JSON.stringify({
    v: 1,
    uuid: 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee',
    localUser: 'auto-file',
    settings: { ...devicePlatform, locale: 'en-US', timeZone: 'UTC' },
  })
  await fileInput.setInputFiles({
    name: 'device.json',
    mimeType: 'application/json',
    buffer: Buffer.from(fileJson),
  })
  await expect(fileDialog).toHaveCount(0)
  await expect(rows).toHaveCount(3)
  await expect(rows.filter({ hasText: 'AAAAAAAABBBB' })).toHaveCount(1)
})

test('navigation can leave settings while their initial data is pending', async ({ page }) => {
  await fakeApi(page, true, false, false, true)
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  await page.route('**/api/admin/devices', async (route) => {
    await gate
    await route.fallback()
  })
  await page.goto('/profile')
  await expect(page.locator('.profile-details')).toBeVisible()
  const requested = page.waitForRequest('**/api/admin/devices')
  await page.getByRole('link', { name: 'Настройки', exact: true }).click()
  await requested
  await page.getByRole('link', { name: 'Доступно', exact: true }).click()
  await expect(page.getByText('Example App', { exact: true })).toBeVisible()
  const response = page.waitForResponse('**/api/admin/devices')
  release()
  await response
  await expect(page).toHaveURL('/available')
  await expect(page.locator('.settings-panel')).toHaveCount(0)
})
