import { describe, test, expect } from 'vitest'
import { screen, within } from '@testing-library/react'
import AdminPostSalePage from './AdminPostSalePage'
import { renderComProviders } from '../test-utils/render'
import { mockApi } from '../test-utils/api'

// Espelho de pós-venda (spec do hub 2026-12-10, §6): a linha do pós-venda
// enviado no hub é só consulta — etiqueta "enviado pelo hub", abre o `link` da
// origem em aba nova, sem ações.

const PROPRIO = {
  id: 'pv-proprio', origin: 'emonitor', link: null, media: ['radio'],
  client_id: 'c1', client_name: 'Cliente Alfa', client_logo_url: null,
  title: 'Fechamento Alfa', status: 'sent', sent_at: '2026-12-05T12:00:00.000Z',
  created_at: '2026-12-05T11:00:00.000Z', campaigns_count: 1, recipients_count: 4, opened_count: 2,
  period_from: '2026-11-01', period_to: '2026-11-30',
}

const ESPELHO_RADIO = {
  id: 'pv-hub-1', origin: 'hub', link: 'https://clientes.emidiastec.com.br/cs/pos-venda/abc', media: ['radio'],
  client_id: 'c1', client_name: 'Cliente Alfa', client_logo_url: null,
  title: 'Pós-venda do hub (rádio)', status: 'sent', sent_at: '2026-12-08T12:00:00.000Z',
  created_at: '2026-12-08T11:00:00.000Z', campaigns_count: 2, recipients_count: 6, opened_count: 3,
  period_from: '2026-11-23', period_to: '2026-11-30',
}

const ESPELHO_MISTO = { ...ESPELHO_RADIO, id: 'pv-hub-2', title: 'Pós-venda do hub (misto)', media: ['radio', 'ooh'],
  link: 'https://clientes.emidiastec.com.br/cs/pos-venda/def' }

function montar(items) {
  mockApi({
    'GET /post-sale/reports': { items, total: items.length, page: 1, per_page: 10, counts: { all: items.length, sent: items.length, draft: 0 } },
    'GET /clients': { data: [] },
  })
  return renderComProviders(<AdminPostSalePage />)
}

describe('AdminPostSalePage / espelho do hub', () => {
  test('a linha do espelho abre o link da origem em aba nova, com noopener, e leva a etiqueta', async () => {
    montar([ESPELHO_RADIO])
    const titulo = await screen.findByText('Pós-venda do hub (rádio)')
    const linha = titulo.closest('a')
    expect(linha.getAttribute('href')).toBe('https://clientes.emidiastec.com.br/cs/pos-venda/abc')
    expect(linha.getAttribute('target')).toBe('_blank')
    expect(linha.getAttribute('rel')).toContain('noopener')
    expect(within(linha).getByText('enviado pelo hub')).toBeTruthy()
    expect(within(linha).queryByText('rádio + OOH')).toBeNull()
    // "abriram X de Y": a conta da origem, no mesmo medidor da linha própria.
    expect(linha.textContent).toContain('3 de 6 abriram')
    expect(linha.textContent).toContain('Enviado')
  })

  test('quando tem OOH a linha diz "rádio + OOH"', async () => {
    montar([ESPELHO_MISTO])
    const linha = (await screen.findByText('Pós-venda do hub (misto)')).closest('a')
    expect(within(linha).getByText('enviado pelo hub')).toBeTruthy()
    expect(within(linha).getByText('rádio + OOH')).toBeTruthy()
  })

  test('o espelho nunca vira /admin/pos-venda/:id e não tem ação de reenviar ou revogar', async () => {
    montar([ESPELHO_RADIO])
    const linha = (await screen.findByText('Pós-venda do hub (rádio)')).closest('a')
    expect(linha.getAttribute('href')).not.toContain('/admin/pos-venda')
    expect(within(linha).queryByRole('button')).toBeNull()
    expect(screen.queryByText(/reenviar/i)).toBeNull()
    expect(screen.queryByText(/revogar/i)).toBeNull()
  })

  test('o pós-venda próprio continua levando ao detalhe interno, na mesma aba, sem etiqueta', async () => {
    montar([PROPRIO, ESPELHO_RADIO])
    const linha = (await screen.findByText('Fechamento Alfa')).closest('a')
    expect(linha.getAttribute('href')).toBe('/admin/pos-venda/pv-proprio')
    expect(linha.getAttribute('target')).toBeNull()
    expect(within(linha).queryByText('enviado pelo hub')).toBeNull()
  })

  test('link que não é http(s) não vira destino de clique', async () => {
    montar([{ ...ESPELHO_RADIO, link: 'javascript:alert(1)' }])
    const titulo = await screen.findByText('Pós-venda do hub (rádio)')
    expect(titulo.closest('a')).toBeNull()
  })
})
