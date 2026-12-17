import { test, expect } from '@playwright/test'

/**
 * /stations/:id/edit — bloco "Contatos de cobrança" (Sugestão #43, spec do hub
 * 2026-12-16-cobranca-emissoras-design §5.2). A API é falseada com page.route: o
 * que se prova é a TELA — carrega, edita, salva pela rota própria (e não pelo PUT
 * do cadastro), mostra a origem e a recusa do servidor. A gravação e a
 * normalização estão nos testes de Go (catalog/billing_contacts_test.go,
 * handlers/station_billing_contacts_test.go).
 * 1440 e 390. Capturas: com E2E_SHOTS_DIR definido, salva o bloco depois de salvar
 * e com a recusa de e-mail.
 */

test.use({ timezoneId: 'America/Sao_Paulo' })

const SHOTS = process.env.E2E_SHOTS_DIR
const EST = '22222222-2222-4222-8222-222222222222'
const ADMIN = {
  id: '00000000-0000-0000-0000-000000000009', name: 'QA Admin', email: 'qa@teste.local',
  role: 'admin', client_id: null, client_ids: [], is_active: true, created_at: '2026-01-01T00:00:00Z',
}
const ESTACAO = {
  id: EST, name: 'Rádio QA FM', band: 'FM', frequency_mhz: 99.5, city: 'Cidade QA', state: 'SC',
  stream_url: 'https://stream.teste/qa', pmm: 1000, meta: { commercial_email: 'vendas@radio.test' },
}

async function montar(page) {
  const erros = []
  page.on('pageerror', (e) => erros.push(e.message))
  page.on('console', (m) => { if (m.type() === 'error') erros.push(`console.error: ${m.text()}`) })
  await page.addInitScript((u) => {
    sessionStorage.setItem('rc_token', 'jwt.de.teste')
    sessionStorage.setItem('rc_user', JSON.stringify(u))
  }, ADMIN)
  let contatos = {
    station_id: EST, to: ['opec@radio.test'], cc: [], phones: ['(11) 5555-0101'],
    source: 'planilha', updated_at: '2026-12-17T13:00:00Z', updated_by: null,
  }
  const puts = []
  const putsDoCadastro = []
  await page.route('**/v1/internal/**', (route) => {
    const req = route.request()
    const caminho = new URL(req.url()).pathname.replace(/^.*\/v1\/internal/, '')
    const json = (b) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(b) })
    if (caminho === `/stations/${EST}/billing-contacts`) {
      if (req.method() === 'PUT') {
        const corpo = req.postDataJSON()
        puts.push(corpo)
        if ((corpo.to ?? []).some(e => !e.includes('@'))) {
          return route.fulfill({
            status: 400, contentType: 'text/plain',
            body: `contatos de cobrança inválidos: e-mail inválido em Para: "${corpo.to.find(e => !e.includes('@'))}"\n`,
          })
        }
        contatos = { ...contatos, ...corpo, source: 'tela', updated_at: '2026-12-17T14:00:00Z' }
      }
      return json(contatos)
    }
    if (caminho === `/stations/${EST}` && req.method() === 'PUT') putsDoCadastro.push(req.postDataJSON())
    const rotas = {
      '/auth/me': ADMIN,
      [`/stations/${EST}`]: ESTACAO,
      [`/stations/${EST}/threshold`]: { calibration_mode: false, min_hashes: 8, days_elapsed: 30 },
      '/workers': [],
    }
    return json(caminho in rotas ? rotas[caminho] : { data: [], total: 0 })
  })
  await page.goto(`/stations/${EST}/edit`)
  return { erros, puts, putsDoCadastro }
}

const BLOCO = 'section[aria-labelledby="contatos-cobranca-titulo"]'

for (const [largura, viewport] of [['1440', { width: 1440, height: 900 }], ['390', { width: 390, height: 844 }]]) {
  test(`contatos de cobrança em ${largura}: carrega, salva pela rota própria e mostra a origem`, async ({ page }) => {
    await page.setViewportSize(viewport)
    const { erros, puts, putsDoCadastro } = await montar(page)

    const para = page.getByLabel('Para (um e-mail por linha)')
    await expect(para).toHaveValue('opec@radio.test')
    await expect(page.getByText('Carga inicial da planilha em 17/12/2026')).toBeVisible()

    await para.fill('opec@radio.test\ncomercial@radio.test')
    await page.getByLabel('Cópia (Cc), um e-mail por linha').fill('gerente@radio.test')
    await expect(page.locator(BLOCO).getByText('Alterações não salvas')).toBeVisible()
    await page.getByRole('button', { name: 'Salvar contatos' }).click()

    await expect(page.getByText('Editado na tela em 17/12/2026')).toBeVisible()
    await expect(page.locator(BLOCO).getByText('Salvo ✓')).toBeVisible()
    await expect(page.locator(BLOCO).getByText('Alterações não salvas')).toHaveCount(0)
    expect(puts).toEqual([{ to: ['opec@radio.test', 'comercial@radio.test'], cc: ['gerente@radio.test'], phones: ['(11) 5555-0101'] }])
    expect(putsDoCadastro, 'salvar contatos não pode disparar o PUT do cadastro').toEqual([])

    // Sem rolagem lateral e com o bloco inteiro dentro da janela.
    const larguraDaPagina = await page.evaluate(() => [document.documentElement.scrollWidth, window.innerWidth])
    expect(larguraDaPagina[0], 'rolagem lateral').toBeLessThanOrEqual(larguraDaPagina[1])
    const caixa = await page.locator(BLOCO).boundingBox()
    expect(caixa.x).toBeGreaterThanOrEqual(0)
    expect(caixa.x + caixa.width).toBeLessThanOrEqual(viewport.width)

    if (SHOTS) await page.locator(BLOCO).screenshot({ path: `${SHOTS}/contatos-cobranca-${largura}.png` })
    expect(erros).toEqual([])
  })

  test(`contatos de cobrança em ${largura}: e-mail inválido mostra a recusa e não perde o digitado`, async ({ page }) => {
    await page.setViewportSize(viewport)
    const { puts } = await montar(page)

    const para = page.getByLabel('Para (um e-mail por linha)')
    await expect(para).toHaveValue('opec@radio.test')
    await para.fill('opec(at)radio')
    await page.getByRole('button', { name: 'Salvar contatos' }).click()

    const alerta = page.locator(BLOCO).getByRole('alert')
    await expect(alerta).toContainText('e-mail inválido em Para: "opec(at)radio"')
    await expect(para).toHaveValue('opec(at)radio')
    await expect(page.locator(BLOCO).getByText('Salvo ✓')).toHaveCount(0)
    expect(puts).toHaveLength(1)

    if (SHOTS) await page.locator(BLOCO).screenshot({ path: `${SHOTS}/contatos-cobranca-erro-${largura}.png` })
  })
}
