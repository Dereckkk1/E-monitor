// Sugestão #44 (spec do hub 2026-12-16-cs-situacao-falhas-emonitor-design §4.3, F2/F6):
// a janela do dia mostra, abaixo do "faltou", a situação da falha que o hub mandou —
// para todos os perfis, o cliente inclusive.
import { describe, test, expect, beforeEach, vi } from 'vitest'
import { screen, within } from '@testing-library/react'
import DayDetailModal from './DayDetailModal'
import { renderComProviders, USUARIO_CLIENTE, USUARIO_ADMIN } from '../test-utils/render'
import { mockApi } from '../test-utils/api'

const DIA = '2026-03-10'
const TIPO = { id: 'tipo-1', name: 'Spot Teste', color: '#3b82f6' }
const EMISSORA = { id: 'est-1', name: 'Rádio Teste FM' }
const REGRA = {
  id: 'r1', time_start: '07:00:00', time_end: '12:00:00', plays_per_day: 2,
  weekday_mask: 0b1111111, start_date: '2026-03-01', end_date: '2026-03-31', material_ids: [],
}
const RESUMO = { expected: 2, in_slot: 1, out_slot: 0, out_date: 0, deficit: 1, bonus: 0 }
const BONIFICADA = {
  situation: 'bonificada', failures: 1, paid: 1, paid_on: ['2026-03-12'], remainder: null,
  snapshot_at: '2026-03-16T02:30:00Z',
}
const VAZIO = 'Nenhuma detection registrada nesse dia.'

function abrir(cellSummary, usuario = USUARIO_CLIENTE) {
  return renderComProviders(
    <DayDetailModal
      campaignId="camp-1" stationId="est-1" typeId="tipo-1" dateISO={DIA}
      station={EMISSORA} materialType={TIPO} cellSummary={cellSummary}
      rules={[REGRA]} availableMaterials={[]} onClose={vi.fn()}
    />,
    { usuario },
  )
}

const nota = () => screen.queryByRole('note', { name: 'Situação da falha' })

describe('DayDetailModal — situação da falha vinda do hub', () => {
  beforeEach(() => {
    mockApi({
      'GET /detections': { data: [] },
      'GET /campaigns/camp-1/distribution-overrides': [],
    })
  })

  test('o cliente vê a frase e o "atualizado em" no dia de São Paulo', async () => {
    abrir({ ...RESUMO, hub_status: BONIFICADA })
    await screen.findByText(VAZIO)
    expect(nota()).not.toBeNull()
    expect(within(nota()).getByText('Bonificada em 12/03')).toBeTruthy()
    // 02:30Z do dia 16 = 23:30 do dia 15 em São Paulo
    expect(within(nota()).getByText('atualizado em 15/03')).toBeTruthy()
  })

  test('parcial: a parte paga e, embaixo, a frase do resto', async () => {
    abrir({
      ...RESUMO, in_slot: 0, deficit: 2,
      hub_status: { ...BONIFICADA, situation: 'parcial', failures: 2, paid: 1, remainder: 'alinhado' },
    })
    await screen.findByText(VAZIO)
    const linhas = within(nota()).getAllByText(/bonificada|Compensação/)
    expect(linhas.map(l => l.textContent)).toEqual([
      '1 de 2 bonificada em 12/03', 'Compensação combinada com a rádio',
    ])
  })

  test('sem situação, ou sem déficit, nada aparece', async () => {
    const { unmount } = abrir(RESUMO)
    await screen.findByText(VAZIO)
    expect(nota()).toBeNull()
    unmount()
    abrir({ ...RESUMO, in_slot: 2, deficit: 0, hub_status: BONIFICADA })
    await screen.findByText(VAZIO)
    expect(nota()).toBeNull()
  })

  test('o interno vê a mesma frase', async () => {
    abrir({ ...RESUMO, hub_status: { ...BONIFICADA, situation: 'falhou', paid: 0, paid_on: [] } }, USUARIO_ADMIN)
    await screen.findByText(VAZIO)
    expect(within(nota()).getByText('Falha confirmada')).toBeTruthy()
  })
})
