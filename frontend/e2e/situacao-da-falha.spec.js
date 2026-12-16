import { test, expect } from '@playwright/test'

/**
 * /detections — Sugestão #44 (spec do hub 2026-12-16-cs-situacao-falhas-emonitor-design
 * §4.3): o (i) na célula do dia que ainda tem falha E tem situação vinda do hub, e a
 * frase na janela do dia, para o cliente e para o interno. A API é falseada com
 * page.route: o que se prova é a TELA. A troca da fotografia e o escopo estão nos
 * testes de Go (catalog/hub_failure_status_test.go, handlers/hubsync_falhas_test.go,
 * handlers/detections_hub_status_test.go).
 *
 * Relógio fixo em 16/12/2026 (a grade corta em "hoje") e fuso de São Paulo.
 * Roda em 1440 e em 390 de largura. Capturas: com E2E_SHOTS_DIR definido, salva a
 * grade com o (i) e a janela do dia aberta, em cada perfil e largura.
 */

test.use({ timezoneId: 'America/Sao_Paulo' })

const SHOTS = process.env.E2E_SHOTS_DIR
const CLIENTE_ID = '00000000-0000-0000-0000-00000000c001'
const CAMP = '11111111-1111-4111-8111-111111111111'
const EST = '22222222-2222-4222-8222-222222222222'
const TIPO = '33333333-3333-4333-8333-333333333333'
const TIPO2 = '44444444-4444-4444-8444-444444444444'
const MAT_SPOT = '55555555-5555-4555-8555-555555555555'
const MAT_VINHETA = '66666666-6666-4666-8666-666666666666'

const CLIENTE_LOGADO = {
  id: '00000000-0000-0000-0000-0000000000c1', name: 'Cliente QA', email: 'cliente@teste.local',
  role: 'viewer', client_id: CLIENTE_ID, client_ids: [CLIENTE_ID], is_active: true, created_at: '2026-01-01T00:00:00Z',
}
const INTERNO = {
  id: '00000000-0000-0000-0000-000000000009', name: 'QA Admin', email: 'qa@teste.local',
  role: 'admin', client_id: null, client_ids: [], is_active: true, created_at: '2026-01-01T00:00:00Z',
}

const CAMPANHA = {
  id: CAMP, name: 'Campanha QA', client_id: CLIENTE_ID, status: 'ativa',
  start_date: '2026-12-01', end_date: '2026-12-31', target_stations: [EST],
}
const CLIENTE = { id: CLIENTE_ID, name: 'Cliente QA', logo_url: null }
const ESTACAO = { id: EST, name: 'Rádio QA FM', band: 'FM', frequency_mhz: 99.5, city: 'Cidade QA', state: 'SP', pmm: 1000 }
const TIPO_SPOT = { id: TIPO, name: 'Spot 30s', color: '#3b82f6' }
const TIPO_VINHETA = { id: TIPO2, name: 'Vinheta', color: '#f59e0b' }
const REGRA = {
  id: 'regra-1', campaign_id: CAMP, type_id: TIPO, station_ids: [EST], material_ids: [], name: 'Manhã',
  start_date: '2026-12-01', end_date: '2026-12-31', weekday_mask: 127,
  time_start: '07:00:00', time_end: '12:00:00', plays_per_day: 2,
}
const REGRA_VINHETA = { ...REGRA, id: 'regra-2', type_id: TIPO2, name: 'Vinheta', plays_per_day: 1 }
// Dois tipos com material vinculado na MESMA emissora: são linhas normais (sem o
// "aguardando áudio") e o bloco da emissora se divide entre elas — a linha fica
// com 44 px, a célula mais baixa da grade. É o caso apertado do R4.
const MATERIAIS = [
  { id: MAT_SPOT, type_id: TIPO, title: 'Spot QA 30s', duration_seconds: 30 },
  { id: MAT_VINHETA, type_id: TIPO2, title: 'Vinheta QA', duration_seconds: 5 },
]
const VINCULOS = [
  { material_id: MAT_SPOT, target_stations: [EST] },
  { material_id: MAT_VINHETA, target_stations: [EST] },
]

const ATUALIZADO = '2026-12-15T13:00:00Z'
const situacao = (extra = {}) => ({
  situation: 'em_verificacao', failures: 1, paid: 0, paid_on: [], remainder: null, snapshot_at: ATUALIZADO, ...extra,
})
const celula = (dia, extra = {}) => ({
  campaign_id: CAMP, type_id: TIPO, station_id: EST, for_date: `${dia}T00:00:00Z`,
  expected: 2, in_slot: 2, deficit: 0, bonus: 0, out_slot: 0, out_date: 0, hub_status: null, ...extra,
})

// O formato do GET /campaigns/{id}/daily-summary. O servidor só põe hub_status em
// célula com déficit; o 14/12 (sem déficit, COM situação) prova que a tela confere
// de novo, e o 13/12 (déficit sem situação) prova que falha sozinha não ganha (i).
// O 11/12 leva quatro selos (2 · 1 · −1 · +1 fora da faixa): com a linha de 44 px,
// é a célula cheia e baixa do R4 (o primeiro selo começa a 4 px da borda).
const RESUMO = [
  celula('2026-12-10', { in_slot: 0, deficit: 2, hub_status: situacao({ situation: 'bonificada', failures: 2, paid: 2, paid_on: ['2026-12-12', '2026-12-12'] }) }),
  celula('2026-12-11', { in_slot: 1, deficit: 1, out_slot: 1, hub_status: situacao() }),
  celula('2026-12-12', { bonus: 2 }),
  celula('2026-12-13', { in_slot: 1, deficit: 1 }),
  celula('2026-12-14', { hub_status: situacao({ situation: 'falhou' }) }),
]

function json(route, body) {
  return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(body) })
}

async function montar(page, usuario) {
  const erros = []
  page.on('pageerror', (e) => erros.push(e.message))
  page.on('console', (m) => { if (m.type() === 'error') erros.push(`console.error: ${m.text()}`) })
  await page.clock.setFixedTime(new Date('2026-12-16T15:00:00Z'))
  await page.addInitScript((u) => {
    sessionStorage.setItem('rc_token', 'jwt.de.teste')
    sessionStorage.setItem('rc_user', JSON.stringify(u))
  }, usuario)
  // Caminho relativo ao baseURL do app (/v1/internal) → resposta. O resto da
  // rede responde vazio, como no assertividade-info.spec.js.
  const rotas = {
    '/auth/me': usuario,
    '/campaigns': { data: [CAMPANHA], total: 1 },
    '/clients': { data: [CLIENTE], total: 1 },
    [`/clients/${CLIENTE_ID}/materials`]: { data: MATERIAIS },
    [`/clients/${CLIENTE_ID}/target-pmm`]: { data: [] },
    [`/campaigns/${CAMP}/materials`]: VINCULOS,
    [`/campaigns/${CAMP}/distribution-rules`]: [REGRA, REGRA_VINHETA],
    [`/campaigns/${CAMP}/pricing`]: [],
    [`/campaigns/${CAMP}/daily-summary`]: RESUMO,
    [`/campaigns/${CAMP}/distribution-overrides`]: [],
    '/material-types': [TIPO_SPOT, TIPO_VINHETA],
    '/stations': [ESTACAO],
    '/detections': { data: [] },
  }
  await page.route('**/v1/internal/**', (route) => {
    const caminho = new URL(route.request().url()).pathname.replace(/^.*\/v1\/internal/, '')
    return json(route, caminho in rotas ? rotas[caminho] : { data: [], total: 0 })
  })
  await page.goto(`/detections?campaign_id=${CAMP}`)
  // erro de carga aparece já aqui; não esperar o fim do teste para ver
  expect(erros, 'erro de página logo após o goto').toEqual([])
  return erros
}

const todosOsInfos = (page) => page.getByRole('img', { name: 'Situação da falha', exact: true })
const info = (page, frase) => page.getByRole('img', { name: 'Situação da falha', exact: true }).and(page.getByTitle(frase, { exact: true }))
const nota = (page) => page.getByRole('note', { name: 'Situação da falha', exact: true })

// R4: o (i) não encosta em nenhum selo da MESMA célula — pelo menos 1 px de folga
// num dos eixos. Devolve, por (i), a menor folga e a altura da célula, em px.
async function folgasDoInfo(page) {
  return todosOsInfos(page).evaluateAll((els) => els.map((el) => {
    const i = el.getBoundingClientRect()
    const selos = [...el.parentElement.querySelectorAll(':scope > div > span')]
    const folga = Math.min(...selos.map((s) => {
      const b = s.getBoundingClientRect()
      const fx = Math.max(b.left - i.right, i.left - b.right)
      const fy = Math.max(b.top - i.bottom, i.top - b.bottom)
      return Math.max(fx, fy)
    }))
    return { folga, altura: el.parentElement.getBoundingClientRect().height }
  }))
}

const LARGURAS = [['1440', { width: 1440, height: 900 }], ['390', { width: 390, height: 844 }]]
const PERFIS = [['cliente', CLIENTE_LOGADO], ['interno', INTERNO]]

// Em 390 as colunas fixas da grade (emissora 240 + material 116 px à esquerda,
// resumo 200 + total 180 px à direita) cobrem TODAS as células de dia num
// container de 358 px — limitação da grade de /detections em tela estreita,
// anterior a este (i): nenhuma célula é clicável ali. Para provar a janela do dia
// nessa largura, o clique é despachado direto no (i) e sobe para a célula, como
// o clique de verdade em 1440.
const abrirDia = (alvo, largura) => (largura === '390' ? alvo.dispatchEvent('click') : alvo.click())

for (const [largura, viewport] of LARGURAS) {
  for (const [perfil, usuario] of PERFIS) {
    test(largura === '390' ? `${perfil}: a janela do dia em 390` : `${perfil} em ${largura}: o (i) só nos dias com falha e situação, e a frase na janela do dia`, async ({ page }) => {
      await page.setViewportSize(viewport)
      const erros = await montar(page, usuario)

      await expect(todosOsInfos(page)).toHaveCount(2)
      await expect(info(page, 'Bonificada em 12/12')).toHaveCount(1)
      await expect(info(page, 'Em verificação com a rádio')).toHaveCount(1)
      await expect(info(page, 'Falha confirmada')).toHaveCount(0)
      await expect(info(page, 'Bonificada em 12/12')).toHaveAttribute('title', 'Bonificada em 12/12')

      await page.evaluate(() => document.fonts.ready)
      const folgas = await folgasDoInfo(page)
      expect(folgas).toHaveLength(2)
      for (const { folga, altura } of folgas) {
        expect(altura, 'a célula medida é a baixa (linha normal dividindo a emissora)').toBeLessThan(50)
        expect(folga, 'R4: o (i) encostou num selo').toBeGreaterThanOrEqual(1)
      }

      await info(page, 'Em verificação com a rádio').scrollIntoViewIfNeeded()
      if (SHOTS) await page.screenshot({ path: `${SHOTS}/grade-${perfil}-${largura}.png` })

      await abrirDia(info(page, 'Bonificada em 12/12'), largura)
      await expect(page.getByText('quinta-feira, 10/12/2026')).toBeVisible()
      await expect(nota(page).getByText('Bonificada em 12/12', { exact: true })).toBeVisible()
      await expect(nota(page).getByText('atualizado em 15/12', { exact: true })).toBeVisible()
      await page.evaluate(() => document.fonts.ready)
      if (SHOTS) {
        await nota(page).scrollIntoViewIfNeeded()
        await page.screenshot({ path: `${SHOTS}/janela-${perfil}-${largura}.png` })
        await nota(page).screenshot({ path: `${SHOTS}/nota-${perfil}-${largura}.png` })
      }

      await page.keyboard.press('Escape')
      await expect(nota(page)).toHaveCount(0)

      await abrirDia(info(page, 'Em verificação com a rádio'), largura)
      await expect(page.getByText('sexta-feira, 11/12/2026')).toBeVisible()
      await expect(nota(page).getByText('Em verificação com a rádio', { exact: true })).toBeVisible()

      expect(erros).toEqual([])
    })
  }
}
