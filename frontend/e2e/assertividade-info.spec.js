import { test, expect } from '@playwright/test'

/**
 * /management — o (i) do card de Assertividade descreve a regra e mostra, do
 * mês fechado, quantas manuais ficaram fora da conta por motivo. A API é
 * falseada com page.route: o que se prova é a TELA. A regra em si está em
 * workers/internal/assertiveness (cov_assertiveness_test.go).
 *
 * Capturas de tela: com E2E_SHOTS_DIR definido, salva o balão aberto em
 * desktop e no celular.
 */

const SHOTS = process.env.E2E_SHOTS_DIR
const ADMIN = { id: '00000000-0000-0000-0000-000000000009', name: 'QA Admin', email: 'qa@teste.local', role: 'admin', client_id: null, client_ids: [], is_active: true, created_at: '2026-01-01T00:00:00Z' }

// Números de mentira, no formato que GET /assertiveness devolve.
const MES = {
  month: '2026-11', auto: 26841, manual_total: 523, miss: 251,
  x_duplicate: 10, x_no_fingerprint: 34, x_stream_down: 55, x_unmonitored: 7,
  x_live_read: 33, x_not_linked: 27, x_other_material: 35, x_station_silent: 41, x_never_matched: 30,
  pct: 99.074,
}

function json(route, status, body) {
  return route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })
}

async function montar(page) {
  await page.addInitScript((u) => {
    sessionStorage.setItem('rc_token', 'jwt.de.teste')
    sessionStorage.setItem('rc_user', JSON.stringify(u))
  }, ADMIN)
  // Rede: o que não for das rotas abaixo responde vazio (o Playwright tenta da última pra primeira).
  await page.route('**/v1/internal/**', r => json(r, 200, { data: [], total: 0 }))
  await page.route('**/v1/internal/auth/me', r => json(r, 200, ADMIN))
  await page.route('**/v1/internal/management-overview*', r => json(r, 200, {
    kpis: { stations_monitored: 120, stations_live: 110, states_count: 14, airings_total: 27258, airings_today: 900, campaigns_count: 40, materials_monitored: 180 },
    stations: [], recent_detections: [],
  }))
  await page.route('**/v1/internal/assertiveness*', r => json(r, 200, {
    current: MES,
    previous: { ...MES, month: '2026-10', pct: 98.9 },
    delta_pp: 0.174,
  }))
  await page.goto('/management')
}

const botao = (page) => page.getByRole('button', { name: 'Como a assertividade é calculada' })
const balao = (page) => page.getByRole('dialog', { name: 'Como a assertividade é calculada' })

test('o (i) abre a regra com os volumes do mês e fecha com Esc', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await montar(page)

  await expect(page.getByText('novembro · 251 de 27.092 não detectadas')).toBeVisible()
  await expect(botao(page)).toHaveAttribute('aria-expanded', 'false')
  await expect(balao(page)).toHaveCount(0)

  await botao(page).click()
  const b = balao(page)
  await expect(b).toBeVisible()
  await expect(b).toContainText('detectadas sozinhas ÷ (detectadas sozinhas + não detectadas)')
  await expect(b).toContainText('Em novembro:')
  for (const [texto, n] of [
    ['Já tinha sido detectada (redigitada)', '10'],
    ['Leitura ao vivo (material do tipo "Ao vivo")', '33'],
    ['Emissora fora do vínculo da campanha ou do material', '27'],
    ['Outro spot do mesmo cliente detectado no horário', '35'],
    ['Emissora sem nenhuma detecção no dia *', '41'],
    ['Material nunca reconhecido na emissora no mês *', '30'],
  ]) {
    await expect(b.locator('li', { hasText: texto })).toContainText(n)
  }
  await expect(b).toContainText('último mês fechado')
  await expect(b).toContainText('volume fica ao lado do percentual')

  // Inteiro na tela (o card tem overflow: hidden; o balão vai num portal), e
  // sem rolagem por dentro: a última linha da regra também aparece.
  expect(await b.evaluate(el => el.scrollHeight <= el.clientHeight)).toBe(true)
  const caixa = await b.boundingBox()
  expect(caixa.x).toBeGreaterThanOrEqual(0)
  expect(caixa.y).toBeGreaterThanOrEqual(0)
  expect(caixa.x + caixa.width).toBeLessThanOrEqual(1440)
  expect(caixa.y + caixa.height).toBeLessThanOrEqual(900)
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/assertividade-info-1440.png` })

  await page.keyboard.press('Escape')
  await expect(balao(page)).toHaveCount(0)
  await expect(botao(page)).toBeFocused()
})

test('no celular o balão cabe na largura e fecha com toque fora', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await montar(page)

  await botao(page).scrollIntoViewIfNeeded()
  await botao(page).click()
  const b = balao(page)
  await expect(b).toBeVisible()
  const caixa = await b.boundingBox()
  expect(caixa.x).toBeGreaterThanOrEqual(0)
  expect(caixa.x + caixa.width).toBeLessThanOrEqual(390)
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/assertividade-info-390.png` })

  await page.mouse.click(5, 5)
  await expect(balao(page)).toHaveCount(0)
})
