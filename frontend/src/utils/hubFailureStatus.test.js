// Sugestão #44 (spec do hub 2026-12-16-cs-situacao-falhas-emonitor-design, F2/F6):
// as frases que o cliente vê. Só apresentação — a conta é do hub.
import { describe, test, expect, vi } from 'vitest'
import { linhasDaSituacao, resumoDaSituacao, atualizadoEm, listaDeDatas } from './hubFailureStatus'

const s = (extra = {}) => ({
  situation: 'em_verificacao', failures: 1, paid: 0, paid_on: [], remainder: null,
  snapshot_at: '2026-12-15T13:00:00Z', ...extra,
})

describe('frases da situação (F2)', () => {
  test('não confirmada', () => {
    expect(linhasDaSituacao(s())).toEqual([{ texto: 'Em verificação com a rádio', tom: 'neutro' }])
  })

  test('confirmada e paga numa data', () => {
    expect(linhasDaSituacao(s({ situation: 'bonificada', paid: 1, paid_on: ['2026-12-12'] })))
      .toEqual([{ texto: 'Bonificada em 12/12', tom: 'sucesso' }])
  })

  test('várias datas: distintas, em ordem, sem repetir', () => {
    expect(linhasDaSituacao(s({
      situation: 'bonificada', failures: 3, paid: 3, paid_on: ['2026-12-12', '2026-12-12', '2026-12-15'],
    }))).toEqual([{ texto: 'Bonificada em 12/12 e 15/12', tom: 'sucesso' }])
  })

  test('três datas distintas', () => {
    expect(listaDeDatas(['2026-12-12', '2026-12-13', '2026-12-15'])).toBe('12/12, 13/12 e 15/12')
    expect(listaDeDatas([])).toBe('')
  })

  test('paga em parte: a parte paga e a frase do resto', () => {
    expect(linhasDaSituacao(s({
      situation: 'parcial', failures: 2, paid: 1, paid_on: ['2026-12-12'], remainder: 'falhou',
    }))).toEqual([
      { texto: '1 de 2 bonificada em 12/12', tom: 'sucesso' },
      { texto: 'Falha confirmada', tom: 'neutro' },
    ])
  })

  test('paga em parte, mais de uma: plural; resto alinhado ou em verificação', () => {
    expect(linhasDaSituacao(s({
      situation: 'parcial', failures: 3, paid: 2, paid_on: ['2026-12-12', '2026-12-14'], remainder: 'alinhado',
    }))).toEqual([
      { texto: '2 de 3 bonificadas em 12/12 e 14/12', tom: 'sucesso' },
      { texto: 'Compensação combinada com a rádio', tom: 'neutro' },
    ])
    expect(linhasDaSituacao(s({
      situation: 'parcial', failures: 2, paid: 1, paid_on: ['2026-12-12'], remainder: 'em_verificacao',
    }))[1]).toEqual({ texto: 'Em verificação com a rádio', tom: 'neutro' })
  })

  test('confirmada e não paga: falhou', () => {
    expect(linhasDaSituacao(s({ situation: 'falhou' }))).toEqual([{ texto: 'Falha confirmada', tom: 'neutro' }])
  })

  test('confirmada e não paga: alinhado', () => {
    expect(linhasDaSituacao(s({ situation: 'alinhado' })))
      .toEqual([{ texto: 'Compensação combinada com a rádio', tom: 'neutro' }])
  })

  test('nula ou desconhecida: nada', () => {
    expect(linhasDaSituacao(null)).toEqual([])
    expect(linhasDaSituacao(undefined)).toEqual([])
    expect(linhasDaSituacao(s({ situation: 'cobrada' }))).toEqual([])
    expect(resumoDaSituacao(null)).toBe('')
  })

  test('o resumo (a dica do (i)) junta as linhas com " · "', () => {
    expect(resumoDaSituacao(s({
      situation: 'parcial', failures: 2, paid: 1, paid_on: ['2026-12-12'], remainder: 'falhou',
    }))).toBe('1 de 2 bonificada em 12/12 · Falha confirmada')
  })
})

describe('atualizado em (F6)', () => {
  test('o dia em São Paulo, não em UTC', () => {
    // Prova o corte do dia em São Paulo (e não em UTC): 02:30Z do dia 16 = 23:30 do
    // dia 15. Atenção: o vite.config.js já fixa TZ=America/Sao_Paulo, então este caso
    // sozinho passaria mesmo sem o timeZone explícito — o teste seguinte cobre isso.
    expect(atualizadoEm(s({ snapshot_at: '2026-12-16T02:30:00Z' }))).toBe('atualizado em 15/12')
  })

  test('o fuso é explícito: não depende do TZ da máquina (CI em UTC)', async () => {
    const tzAntes = globalThis.process.env.TZ
    globalThis.process.env.TZ = 'UTC' // o Node recarrega o fuso ao mudar globalThis.process.env.TZ
    try {
      vi.resetModules() // DIA_SP é criado na carga do módulo: recarregar sob TZ=UTC
      const m = await import('./hubFailureStatus')
      expect(m.atualizadoEm(s({ snapshot_at: '2026-12-16T02:30:00Z' }))).toBe('atualizado em 15/12')
    } finally {
      if (tzAntes === undefined) delete globalThis.process.env.TZ
      else globalThis.process.env.TZ = tzAntes
      vi.resetModules()
    }
  })

  test('sem data ou data torta: null', () => {
    expect(atualizadoEm(null)).toBeNull()
    expect(atualizadoEm(s({ snapshot_at: 'ontem' }))).toBeNull()
  })
})
