// Situação da falha que o hub manda ao E-monitor (Sugestão #44; spec do hub
// 2026-12-16-cs-situacao-falhas-emonitor-design.md, F2 e F6). Só apresentação:
// a conta é do hub (ele manda situação, falhas, pagas e as datas de pagamento);
// aqui só se escolhe a frase. Chega em `hub_status` de cada linha do
// GET /campaigns/{id}/daily-summary — ver docs/features/hub-failure-status.md.

const FRASE_SEM_PAGAMENTO = {
  em_verificacao: 'Em verificação com a rádio',
  falhou: 'Falha confirmada',
  alinhado: 'Compensação combinada com a rádio',
}

const ddmm = (iso) => `${iso.slice(8, 10)}/${iso.slice(5, 7)}`

// Datas distintas, na ordem em que vieram: "12/12", "12/12 e 15/12",
// "12/12, 13/12 e 15/12".
export function listaDeDatas(paidOn = []) {
  const unicas = [...new Set(paidOn)].map(ddmm)
  if (unicas.length <= 1) return unicas.join('')
  return `${unicas.slice(0, -1).join(', ')} e ${unicas[unicas.length - 1]}`
}

// [{ texto, tom }] — tom 'sucesso' (a parte bonificada) ou 'neutro'.
// [] = nada a mostrar (sem situação ou situação que esta tela não conhece).
export function linhasDaSituacao(s) {
  if (!s) return []
  if (s.situation === 'bonificada') {
    return [{ texto: `Bonificada em ${listaDeDatas(s.paid_on)}`, tom: 'sucesso' }]
  }
  if (s.situation === 'parcial') {
    const plural = s.paid > 1 ? 'bonificadas' : 'bonificada'
    const linhas = [{ texto: `${s.paid} de ${s.failures} ${plural} em ${listaDeDatas(s.paid_on)}`, tom: 'sucesso' }]
    const resto = FRASE_SEM_PAGAMENTO[s.remainder]
    if (resto) linhas.push({ texto: resto, tom: 'neutro' })
    return linhas
  }
  const texto = FRASE_SEM_PAGAMENTO[s.situation]
  return texto ? [{ texto, tom: 'neutro' }] : []
}

// Uma linha só, para a dica (title) do (i) da grade.
export function resumoDaSituacao(s) {
  return linhasDaSituacao(s).map(l => l.texto).join(' · ')
}

const DIA_SP = new Intl.DateTimeFormat('pt-BR', {
  timeZone: 'America/Sao_Paulo', day: '2-digit', month: '2-digit',
})

// "atualizado em DD/MM": o dia (em São Paulo) em que o hub gerou a fotografia.
export function atualizadoEm(s) {
  if (!s?.snapshot_at) return null
  const d = new Date(s.snapshot_at)
  if (Number.isNaN(d.getTime())) return null
  return `atualizado em ${DIA_SP.format(d)}`
}
