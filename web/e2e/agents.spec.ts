import { test, expect, type Page } from '@playwright/test'

// Real stack: who attends and in which queues is managed in the person's sheet in Pessoas (POST/PATCH/DELETE /agents/{id}/queues).
const ADMIN = 'admin@omnira.local'
const SUPERVISOR = 'supervisor@omnira.local'
const AGENT = 'test@omnira.local'

async function login(page: Page, email: string) {
  await page.goto('/login')
  await page.getByLabel('E-mail').fill(email)
  await page.getByRole('button', { name: /Entrar/ }).click()
  await page.waitForURL('/inbox', { timeout: 10_000 })
}

test('admin manages queue participation, availability and capacity from the person sheet, saving with a confirmation', async ({ page }) => {
  await login(page, ADMIN)
  await page.goto('/settings/people')
  await expect(page.getByRole('heading', { name: 'Pessoas' })).toBeVisible()
  await page.getByRole('button', { name: `Abrir a ficha de ${AGENT}` }).click()
  const sheet = page.getByRole('dialog', { name: `Ficha de ${AGENT}` })
  // changes are pending until "Salvar alterações" and its confirmation; then the bar goes away
  const save = async () => {
    await sheet.getByRole('button', { name: 'Salvar alterações' }).click()
    await sheet.getByRole('alertdialog', { name: /^Aplicar as alterações em/ }).getByRole('button', { name: 'Aplicar alterações' }).click()
    await expect(sheet.getByText(/alteraç(ão|ões) não salva/)).toHaveCount(0)
    await expect(sheet.getByText('Alterações salvas.')).toBeVisible()
  }
  // what the supervisor test proves absent is present for an admin, in the same tabs
  await sheet.getByRole('tab', { name: 'Cadastro' }).click()
  await expect(sheet.getByRole('radio').first()).toBeVisible()
  await sheet.getByRole('tab', { name: 'Acesso ao sistema' }).click()
  await expect(sheet.getByRole('button', { name: 'Suspender acesso' })).toBeVisible()
  // queues, availability and "Recebe conversas" live in the sheet's "Vínculo e remuneração" tab
  await sheet.getByRole('tab', { name: 'Vínculo e remuneração' }).click()
  const seat = sheet.getByLabel('Participa da fila Default')
  if (!(await seat.isChecked())) {
    await seat.click()
    await save()
    await expect(seat).toBeChecked()
  }
  const available = sheet.getByRole('switch', { name: 'Disponível na fila Default' })
  const before = await available.getAttribute('aria-checked')
  await available.click()
  await sheet.getByRole('button', { name: 'Aumentar: Capacidade na fila Default' }).click()
  await save()
  await expect(available).not.toHaveAttribute('aria-checked', before ?? '')
  await seat.click()
  await save()
  await expect(seat).not.toBeChecked()
  await seat.click()
  await save()
  await expect(seat).toBeChecked()
  const attend = sheet.getByRole('switch', { name: 'Recebe conversas' })
  await attend.click()
  await save()
  await sheet.getByRole('button', { name: 'Voltar a atender' }).click()
  await save()
  await expect(attend).toHaveAttribute('aria-checked', 'true')
})

test('supervisor manages who attends but not functions or access; an agent has no access to Pessoas', async ({ page }) => {
  await login(page, SUPERVISOR)
  await page.goto('/settings/people')
  await page.getByRole('button', { name: `Abrir a ficha de ${AGENT}` }).click()
  const sheet = page.getByRole('dialog', { name: `Ficha de ${AGENT}` })
  // each check in the tab where the control would be: functions (role radios) in "Cadastro", who attends in
  // "Vínculo e remuneração", access (suspend) in "Acesso ao sistema"
  await sheet.getByRole('tab', { name: 'Cadastro' }).click()
  await expect(sheet.getByRole('tab', { name: 'Cadastro' })).toHaveAttribute('aria-selected', 'true')
  await expect(sheet.getByRole('radio')).toHaveCount(0)
  await sheet.getByRole('tab', { name: 'Vínculo e remuneração' }).click()
  await expect(sheet.getByRole('switch', { name: 'Recebe conversas' })).toBeEnabled()
  await sheet.getByRole('tab', { name: 'Acesso ao sistema' }).click()
  await expect(sheet.getByRole('tab', { name: 'Acesso ao sistema' })).toHaveAttribute('aria-selected', 'true')
  await expect(sheet.getByRole('button', { name: 'Suspender acesso' })).toHaveCount(0)

  await login(page, AGENT)
  await page.goto('/settings/people')
  await expect(page.getByText('Você não tem permissão para ver as pessoas desta instância.')).toBeVisible()
})
