// Bloco "Contatos de cobrança" da /stations/:id/edit (Sugestão #43, spec do hub
// 2026-12-16-cobranca-emissoras-design §5.2).
import { describe, test, expect } from 'vitest'
import { screen, fireEvent } from '@testing-library/react'
import BillingContactsPanel from './BillingContactsPanel'
import { renderComProviders } from '../test-utils/render'
import { mockApi, erroApi } from '../test-utils/api'

const GET = 'GET /stations/est-1/billing-contacts'
const PUT = 'PUT /stations/est-1/billing-contacts'
const VAZIO = { station_id: 'est-1', to: [], cc: [], phones: [], source: null, updated_at: null, updated_by: null }
const PLANILHA = {
  ...VAZIO, to: ['opec@radio.test'], cc: ['gerente@radio.test'], phones: ['(11) 5555-0101'],
  source: 'planilha', updated_at: '2026-12-17T02:30:00Z',
}
const PARA = 'Para (um e-mail por linha)'
const CC = 'Cópia (Cc), um e-mail por linha'
const FONES = 'Telefones (um por linha)'

describe('BillingContactsPanel', () => {
  test('mostra os contatos gravados, um por linha, e de onde vieram', async () => {
    mockApi({ [GET]: PLANILHA })
    renderComProviders(<BillingContactsPanel stationId="est-1" />)
    expect((await screen.findByLabelText(PARA)).value).toBe('opec@radio.test')
    expect(screen.getByLabelText(CC).value).toBe('gerente@radio.test')
    expect(screen.getByLabelText(FONES).value).toBe('(11) 5555-0101')
    // 02:30Z do dia 17 = 23:30 do dia 16 em São Paulo
    expect(screen.getByText('Carga inicial da planilha em 16/12/2026')).toBeTruthy()
    expect(screen.queryByText(/não recebe a cobrança semanal/)).toBeNull()
  })

  test('a data é a de São Paulo mesmo com o navegador em outro fuso', async () => {
    const antes = globalThis.process.env.TZ
    globalThis.process.env.TZ = 'Asia/Tokyo' // 02:30Z = dia 17 em Tóquio, dia 16 em São Paulo
    try {
      mockApi({ [GET]: PLANILHA })
      renderComProviders(<BillingContactsPanel stationId="est-1" />)
      expect(await screen.findByText('Carga inicial da planilha em 16/12/2026')).toBeTruthy()
    } finally {
      if (antes === undefined) delete globalThis.process.env.TZ
      else globalThis.process.env.TZ = antes
    }
  })

  test('salva as linhas sem as vazias, pela rota própria, e mostra o que o servidor gravou', async () => {
    let gravado = VAZIO
    const chamadas = mockApi({
      [GET]: () => gravado,
      [PUT]: (config) => (gravado = { ...gravado, ...JSON.parse(config.data), source: 'tela', updated_at: '2026-12-17T13:00:00Z' }),
    })
    renderComProviders(<BillingContactsPanel stationId="est-1" />)
    fireEvent.change(await screen.findByLabelText(PARA), { target: { value: ' opec@radio.test \n\n comercial@radio.test ' } })
    fireEvent.change(screen.getByLabelText(FONES), { target: { value: '(11) 5555-0101\n' } })
    fireEvent.click(screen.getByRole('button', { name: 'Salvar contatos' }))
    await screen.findByText('Salvo ✓')
    expect(chamadas.find(c => c.chave === PUT).data).toEqual({
      to: ['opec@radio.test', 'comercial@radio.test'], cc: [], phones: ['(11) 5555-0101'],
    })
    expect(await screen.findByText('Editado na tela em 17/12/2026')).toBeTruthy()
  })

  test('depois de salvar, o formulário mostra o que o servidor normalizou, não o que foi digitado', async () => {
    let gravado = { ...VAZIO, to: ['antigo@radio.test'] }
    mockApi({
      [GET]: () => gravado,
      // o servidor põe em minúsculas, tira repetido e o Cc perde quem já está no Para
      [PUT]: () => (gravado = { ...VAZIO, to: ['opec@radio.test'], cc: [], source: 'tela', updated_at: '2026-12-17T13:00:00Z' }),
    })
    renderComProviders(<BillingContactsPanel stationId="est-1" />)
    fireEvent.change(await screen.findByLabelText(PARA), { target: { value: ' Opec@Radio.test ' } })
    fireEvent.change(screen.getByLabelText(CC), { target: { value: ' Opec@Radio.test ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Salvar contatos' }))
    await screen.findByText('Editado na tela em 17/12/2026')
    expect(screen.getByLabelText(PARA).value).toBe('opec@radio.test')
    expect(screen.getByLabelText(CC).value).toBe('')
    expect(screen.queryByText('Alterações não salvas')).toBeNull()
  })

  test.each([[404, 'not found\n'], [500, 'internal error\n']])(
    'erro %i do servidor mostra o texto em português, não o corpo em inglês', async (status, corpo) => {
      mockApi({ [GET]: VAZIO, [PUT]: erroApi(status, corpo) })
      renderComProviders(<BillingContactsPanel stationId="est-1" />)
      fireEvent.change(await screen.findByLabelText(PARA), { target: { value: 'a@radio.test' } })
      fireEvent.click(screen.getByRole('button', { name: 'Salvar contatos' }))
      const alerta = await screen.findByRole('alert')
      expect(alerta.textContent).toBe('Não foi possível salvar os contatos.')
    })

  test('"Salvo ✓" fica numa região viva e as dicas estão ligadas aos campos', async () => {
    mockApi({ [GET]: PLANILHA, [PUT]: () => PLANILHA })
    renderComProviders(<BillingContactsPanel stationId="est-1" />)
    const para = await screen.findByLabelText(PARA)
    const dica = (id) => document.getElementById(id)
    expect(dica(para.getAttribute('aria-describedby')).textContent).toContain('Recebe a cobrança semanal')
    expect(dica(screen.getByLabelText(FONES).getAttribute('aria-describedby')).textContent).toContain('WhatsApp')
    fireEvent.click(screen.getByRole('button', { name: 'Salvar contatos' }))
    expect((await screen.findByRole('status')).textContent).toBe('Salvo ✓')
  })

  test('avisa "Alterações não salvas" enquanto o formulário difere do servidor', async () => {
    mockApi({ [GET]: PLANILHA })
    renderComProviders(<BillingContactsPanel stationId="est-1" />)
    const para = await screen.findByLabelText(PARA)
    expect(screen.queryByText('Alterações não salvas')).toBeNull()
    fireEvent.change(para, { target: { value: 'outro@radio.test' } })
    expect(screen.getByText('Alterações não salvas')).toBeTruthy()
    // voltar ao valor do servidor (mesmo com espaço e linha em branco sobrando) apaga o aviso
    fireEvent.change(para, { target: { value: ' opec@radio.test \n' } })
    expect(screen.queryByText('Alterações não salvas')).toBeNull()
  })

  test('mostra a recusa do servidor e não perde o que foi digitado', async () => {
    mockApi({
      [GET]: VAZIO,
      [PUT]: erroApi(400, 'contatos de cobrança inválidos: e-mail inválido em Para: "opec(at)radio"\n'),
    })
    renderComProviders(<BillingContactsPanel stationId="est-1" />)
    const para = await screen.findByLabelText(PARA)
    fireEvent.change(para, { target: { value: 'opec(at)radio' } })
    fireEvent.click(screen.getByRole('button', { name: 'Salvar contatos' }))
    const alerta = await screen.findByRole('alert')
    expect(alerta.textContent).toContain('e-mail inválido em Para')
    expect(para.value).toBe('opec(at)radio')
    expect(screen.queryByText('Salvo ✓')).toBeNull()
  })

  test('sem e-mail gravado no Para, avisa que a emissora não recebe a cobrança', async () => {
    mockApi({ [GET]: VAZIO })
    renderComProviders(<BillingContactsPanel stationId="est-1" />)
    await screen.findByLabelText(PARA)
    expect(screen.getByText(/não recebe a cobrança semanal/)).toBeTruthy()
  })
})
