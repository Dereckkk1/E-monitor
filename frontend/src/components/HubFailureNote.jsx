import { linhasDaSituacao, atualizadoEm } from '../utils/hubFailureStatus'

// Cores (decisão D12 do plano 2026-12-16-hub-situacao-falhas): a parte
// bonificada em verde-escuro #15803d, o verde de texto que a grade já usa
// (BadgePill 'green', contagem do PlanRow). Cor fixa porque o index.css não tem
// token de verde escuro: o único é --c-success (#16a34a), que dá 3,3:1 sobre o
// fundo desta nota (--c-surface, #fff) e reprova texto de 12 px; #15803d dá
// 5,0:1 sobre o mesmo #fff. O ponto fica no token. O resto em tom neutro.
// Nenhum vermelho: o "faltou" já é o vermelho do dia.
const TOM = {
  sucesso: { ponto: 'var(--c-success)', texto: '#15803d' },
  neutro:  { ponto: 'var(--c-text-3)',  texto: 'var(--c-text-2)' },
}

/**
 * Situação da falha vinda do hub (Sugestão #44; spec do hub
 * 2026-12-16-cs-situacao-falhas-emonitor-design §4.3, F2/F6), na janela do dia,
 * abaixo do "faltou". Para todos os perfis — o cliente inclusive. Quem decide se
 * aparece (só com déficit) é quem a chama; sem situação conhecida, não desenha.
 *
 * Props:
 *  - status: o `hub_status` da linha do daily-summary, ou null.
 */
export default function HubFailureNote({ status }) {
  const linhas = linhasDaSituacao(status)
  if (linhas.length === 0) return null
  const quando = atualizadoEm(status)
  return (
    <div
      role="note"
      aria-label="Situação da falha"
      style={{
        display: 'flex', flexWrap: 'wrap', alignItems: 'baseline', justifyContent: 'space-between',
        gap: '3px 12px', padding: '7px 12px',
        borderTop: '1px solid #eef2f6', background: 'var(--c-surface)',
      }}
    >
      <div style={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
        {linhas.map(l => (
          <span
            key={l.texto}
            style={{
              display: 'inline-flex', alignItems: 'center', gap: 6,
              fontSize: 12, fontWeight: 600, color: TOM[l.tom].texto,
            }}
          >
            <span aria-hidden style={{
              width: 6, height: 6, borderRadius: 999, background: TOM[l.tom].ponto, flexShrink: 0,
            }} />
            {l.texto}
          </span>
        ))}
      </div>
      {quando && (
        <span style={{ fontSize: 10.5, color: 'var(--c-label)', whiteSpace: 'nowrap' }}>{quando}</span>
      )}
    </div>
  )
}
