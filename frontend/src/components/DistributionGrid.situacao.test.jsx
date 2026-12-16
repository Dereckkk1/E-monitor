// Sugestão #44 (spec do hub 2026-12-16-cs-situacao-falhas-emonitor-design §4.3, F5):
// o (i) só na célula que ainda mostra déficit E tem situação vinda do hub.
import { describe, test, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import DistributionGrid from './DistributionGrid'

const ESTACAO = { id: 'st-1', name: 'Rádio Teste FM', band: 'FM', frequency_mhz: 99.5, city: 'Cidade Teste', state: 'XX', pmm: 1000 }
const LINHA = { stationId: 'st-1', materialId: 't-spot', materialTitle: 'Spot 30s', typeColor: '#3b82f6', ruleSummary: null, extraRules: 0 }

const situacao = (extra = {}) => ({
  situation: 'bonificada', failures: 1, paid: 1, paid_on: ['2026-03-05'], remainder: null,
  snapshot_at: '2026-03-06T13:00:00Z', ...extra,
})

function montar(cellData, props = {}) {
  return render(
    <DistributionGrid
      month={new Date(2026, 2, 1)}
      campaignStart="2026-03-02"
      campaignEnd="2026-03-04"
      stations={[ESTACAO]}
      rows={[LINHA]}
      cellData={cellData}
      capAtToday={false}
      {...props}
    />,
  )
}

const infos = () => screen.queryAllByRole('img', { name: 'Situação da falha' })

describe('DistributionGrid — (i) da situação da falha', () => {
  test('aparece só na célula com déficit e situação; a dica traz a frase', () => {
    montar(new Map([
      ['st-1|t-spot|2026-03-02', { expected: 2, in_slot: 2, deficit: 0, hub_status: situacao() }],
      ['st-1|t-spot|2026-03-03', { expected: 2, in_slot: 1, deficit: 1, hub_status: situacao() }],
      ['st-1|t-spot|2026-03-04', { expected: 2, in_slot: 0, deficit: 2 }],
    ]), { mode: 'view' })
    expect(infos()).toHaveLength(1)
    expect(infos()[0].getAttribute('aria-label')).toBe('Situação da falha')
    expect(infos()[0].getAttribute('title')).toBe('Bonificada em 05/03')
  })

  test('situação desconhecida não desenha (i); clicar no (i) abre o dia como a célula', () => {
    const onCellClick = vi.fn()
    montar(new Map([
      ['st-1|t-spot|2026-03-02', { expected: 2, in_slot: 1, deficit: 1, hub_status: situacao({ situation: 'cobrada' }) }],
      ['st-1|t-spot|2026-03-03', { expected: 2, in_slot: 1, deficit: 1, hub_status: situacao({ situation: 'em_verificacao', paid: 0, paid_on: [] }) }],
    ]), { mode: 'view', onCellClick })
    expect(infos()).toHaveLength(1)
    fireEvent.click(screen.getByTitle('Em verificação com a rádio'))
    expect(onCellClick).toHaveBeenCalledTimes(1)
    expect(onCellClick.mock.calls[0].slice(0, 3)).toEqual(['st-1', 't-spot', '2026-03-03'])
  })

  test('no assistente (mode edit) não há (i): o clique abre o ajuste, não a situação', () => {
    montar(new Map([
      ['st-1|t-spot|2026-03-03', { expected: 2, in_slot: 1, deficit: 1, hub_status: situacao() }],
    ]), { mode: 'edit' })
    expect(infos()).toHaveLength(0)
  })
})
