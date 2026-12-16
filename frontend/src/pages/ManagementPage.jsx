import { useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import html2canvas from 'html2canvas'
import RSelect from '../components/RSelect'
import BrazilMap from '../components/BrazilMap'
import { LiveAiringRow, FeedSkeleton } from '../components/LiveAiringRow'
import { useClients, useCampaignsWithSelected, useManagementOverview, useAssertiveness } from '../api/hooks'
import FlowEmptyState from '../components/FlowEmptyState'
import InfoTip from '../components/InfoTip'
import { safeLogoUrl } from '../utils/logoUrl'
import { lerId, lerIds, lerOpcao, lerPeriodo, temFiltro } from '../utils/filtrosDaUrl'
import './LiveMapPage.css'
import './ManagementPage.css'

const STATUS_OPTS = [
  { value: 'ativa', label: 'Ativa' },
  { value: 'programada', label: 'Programada' },
  { value: 'concluida', label: 'Concluída' },
  { value: 'cancelada', label: 'Cancelada' },
]

function ClientMiniAvatar({ name = '', logo = null, size = 22 }) {
  const [imgErr, setImgErr] = useState(false)
  const safe = safeLogoUrl(logo)
  if (safe && !imgErr) {
    return (
      <img src={safe} alt={name} width={size} height={size}
        className="lm-client-avatar lm-client-avatar--img"
        style={{ width: size, height: size }} onError={() => setImgErr(true)} />
    )
  }
  const initials = name.trim().split(/\s+/).slice(0, 2).map(w => w[0]).join('').toUpperCase() || '?'
  return (
    <div className="lm-client-avatar lm-client-avatar--fb"
      style={{ width: size, height: size, fontSize: Math.round(size * 0.42) }}>
      {initials}
    </div>
  )
}

function formatClientOption(opt, { context }) {
  const size = context === 'value' ? 18 : 22
  return (
    <div className="lm-client-option">
      <ClientMiniAvatar name={opt.label} logo={opt.raw?.logo_url} size={size} />
      <span className="lm-client-option-label">{opt.label}</span>
    </div>
  )
}

function nf(n) { return new Intl.NumberFormat('pt-BR').format(n ?? 0) }

// "2026-07" -> "julho". O card mostra o mês por extenso porque o número é de um
// mês fechado específico, não do período filtrado na tela.
const MONTH_NAMES = ['janeiro', 'fevereiro', 'março', 'abril', 'maio', 'junho',
  'julho', 'agosto', 'setembro', 'outubro', 'novembro', 'dezembro']
function monthNameFromISO(iso) {
  const m = Number(String(iso || '').slice(5, 7))
  return MONTH_NAMES[m - 1] ?? String(iso || '')
}

function KpiCard({ value, label, sub, live, icon, title, info }) {
  return (
    <div className={'mg-kpi' + (live ? ' mg-kpi--live' : '')} title={title}>
      <span className="mg-kpi-ic" aria-hidden>{icon}</span>
      <div className="mg-kpi-n">{value}</div>
      <div className="mg-kpi-l">{label}{info}</div>
      {sub && <div className="mg-kpi-s">{sub}</div>}
    </div>
  )
}

const ICON_MAP = (
  <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round"><path d="M8 14s5-4.5 5-8A5 5 0 0 0 3 6c0 3.5 5 8 5 8z" /><circle cx="8" cy="6" r="1.75" /></svg>
)
const ICON_LIVE = (
  <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round"><circle cx="8" cy="8" r="2" /><path d="M5.2 5.2a4 4 0 0 0 0 5.6M10.8 5.2a4 4 0 0 1 0 5.6" /></svg>
)
const ICON_ASSERT = (
  <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round"><circle cx="8" cy="8" r="6" /><circle cx="8" cy="8" r="2.4" /><path d="M8 2v1.6M8 12.4V14M2 8h1.6M12.4 8H14" /></svg>
)

/* As manuais que NÃO contam como falha, na ordem em que o backend as testa
   (workers/internal/assertiveness/compute.go). Com * as ambíguas: um detector
   cego naquela emissora também cai nelas, por isso o volume fica à vista.
   O 4º campo marca a linha que só aparece com valor > 0: a plataforma anterior
   é manual de antes de 01/09/2026, e o card mostra sempre o último mês fechado
   (ClosedMonth no backend), que já é posterior ao corte. Na prática a linha
   NUNCA aparece aqui, com ou sem recompute de junho–agosto: o balde aparece no
   scripts/sql/assertividade.sql e num recompute manual. Sempre à vista, seria
   uma linha de "0" permanente, e é ela que estoura o balão. */
const ASSERT_EXCUSES = [
  ['x_before_cutoff', 'Plataforma anterior (antes de 01/09/2026)', false, true],
  ['x_duplicate', 'Já tinha sido detectada (redigitada)'],
  ['x_no_fingerprint', 'Material ainda sem fingerprint na hora'],
  ['x_stream_down', 'Stream da emissora fora do ar'],
  ['x_unmonitored', 'Emissora sem nenhum sinal no dia', true],
  ['x_live_read', 'Leitura ao vivo (material do tipo "Ao vivo")'],
  ['x_not_linked', 'Emissora fora do vínculo da campanha ou do material'],
  ['x_other_material', 'Outro spot do mesmo cliente detectado no horário'],
  ['x_station_silent', 'Emissora sem nenhuma detecção no dia', true],
  ['x_never_matched', 'Material nunca reconhecido na emissora no mês', true],
]

/* O conteúdo do (i): a regra inteira, com os volumes do mês que o card mostra.
   Sem as ressalvas daqui o número é fácil de ler errado. */
function AssertRule({ cur }) {
  const mes = cur ? monthNameFromISO(cur.month) : null
  return (
    <div className="mg-rule">
      <p className="mg-rule-title">Como a assertividade é calculada</p>
      <p className="mg-rule-formula">detectadas sozinhas ÷ (detectadas sozinhas + não detectadas)</p>
      <p>
        <strong>Não detectada</strong> é a veiculação lançada à mão que o sistema deveria ter pegado.
      </p>
      <p className="mg-rule-sub">
        Não contam como falha as lançadas à mão que o sistema não tinha como pegar{mes ? `. Em ${mes}:` : ':'}
      </p>
      <ul className="mg-rule-list">
        {ASSERT_EXCUSES.filter(([key, , , onlyIfAny]) => !onlyIfAny || (cur?.[key] ?? 0) > 0).map(([key, text, ambiguous]) => (
          <li key={key}>
            <span>{text}{ambiguous ? ' *' : ''}</span>
            <strong>{cur ? nf(cur[key]) : '—'}</strong>
          </li>
        ))}
      </ul>
      <p className="mg-rule-note">
        * Ambíguo: um detector que ficou cego naquela emissora também cai aqui. O vínculo é lido no cadastro de hoje.
      </p>
      <p>
        <strong>Janela:</strong> sempre o último mês fechado, sem o filtro de período. No mês em curso as manuais
        ainda não chegaram.
      </p>
      <p>
        <strong>Limite:</strong> só enxerga o que alguém lançou à mão; por isso o volume fica ao lado do percentual.
      </p>
    </div>
  )
}

const ICON_AIR = (
  <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round"><circle cx="8" cy="8" r="6" /><path d="M5.5 8l1.5 1.5L10.5 6" /></svg>
)

const ICON_FILTER = (
  <svg viewBox="0 0 24 24" width="28" height="28" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
    <path d="M3 5h18l-7 8v6l-4 2v-8L3 5z" />
  </svg>
)
const ICON_RADAR = (
  <svg viewBox="0 0 24 24" width="28" height="28" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
    <circle cx="12" cy="12" r="9" />
    <circle cx="12" cy="12" r="4" />
    <path d="M12 12 19 7" />
  </svg>
)

/* Silhueta do resultado, atrás do cartão do vazio: a coluna de KPIs e o mapa
   na mesma proporção do painel real, pro usuário reconhecer o formato do que
   vai receber antes de mexer em qualquer filtro. */
function ManagementGhost() {
  return (
    <div className="mg-ghost">
      <div className="mg-ghost-kpis">
        {[0, 1, 2, 3].map(i => (
          <div key={i} className="mg-kpi mg-ghost-kpi">
            <span className="mg-ghost-bar mg-ghost-bar--n" />
            <span className="mg-ghost-bar" style={{ width: '68%' }} />
            <span className="mg-ghost-bar" style={{ width: '44%' }} />
          </div>
        ))}
      </div>
      <div className="mg-map-card mg-ghost-map">
        <BrazilMap stations={[]} />
      </div>
    </div>
  )
}

export default function ManagementPage() {
  // Link de outra tela ou do MCP (links.tela): a tela abre já filtrada.
  const [searchParams, setSearchParams] = useSearchParams()
  const [clientId, setClientId] = useState(() => lerId(searchParams, 'client_id'))
  const [campaignIds, setCampaignIds] = useState(() => lerIds(searchParams, 'campaigns'))
  const [status, setStatus] = useState(() => lerOpcao(searchParams, 'status', STATUS_OPTS.map(o => o.value)))
  const [playingId, setPlayingId] = useState(null)
  const [downloading, setDownloading] = useState(false)
  const [fullscreen, setFullscreen] = useState(false)
  const mapRef = useRef(null)

  // Tela cheia: esconde a navegação (sidebar + topbar mobile) via classe no
  // <body> e usa a viewport inteira. Puramente visual — nada muda nos dados.
  useEffect(() => {
    document.body.classList.toggle('mg-fs', fullscreen)
    return () => document.body.classList.remove('mg-fs')
  }, [fullscreen])

  useEffect(() => {
    if (!fullscreen) return
    const onKey = (e) => { if (e.key === 'Escape') setFullscreen(false) }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [fullscreen])

  // Período default = ano corrente (01/01 → hoje). Datas em ISO YYYY-MM-DD.
  const year = new Date().getFullYear()
  const defaultFrom = `${year}-01-01`
  const defaultTo = useMemo(() => {
    const d = new Date()
    const p = (n) => String(n).padStart(2, '0')
    return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
  }, [])
  const [from, setFrom] = useState(() => lerPeriodo(searchParams)?.from ?? defaultFrom)
  const [to, setTo] = useState(() => lerPeriodo(searchParams)?.to ?? defaultTo)
  // Lido uma vez: tira da URL para ela não contradizer o filtro que a pessoa mudar depois.
  useEffect(() => {
    if (temFiltro(searchParams, ['client_id', 'campaigns', 'status', 'from', 'to'])) {
      setSearchParams({}, { replace: true })
    }
  }, []) // eslint-disable-line react-hooks/exhaustive-deps
  const isDefaultRange = from === defaultFrom && to === defaultTo
  const resetRange = () => { setFrom(defaultFrom); setTo(defaultTo) }

  const clientsQ = useClients()
  const clientOpts = useMemo(
    () => (clientsQ.data || []).map(c => ({ value: c.id, label: c.name, raw: c })),
    [clientsQ.data],
  )

  // As selecionadas fora da página 1/200 (link para campanha antiga) entram junto.
  const campaignsQ = useCampaignsWithSelected(campaignIds)
  const allCampaigns = campaignsQ.campaigns
  const campOpts = useMemo(() => {
    const rows = clientId ? allCampaigns.filter(c => c.client_id === clientId) : allCampaigns
    return rows.map(c => ({ value: c.id, label: c.name }))
  }, [allCampaigns, clientId])

  const { data, isLoading, isError, isFetching, refetch } = useManagementOverview({
    clientId, campaignIds, status, from, to,
  })

  // Assertividade: escopo (cliente/campanhas) sim, período NÃO — a janela é
  // sempre o mês fechado anterior, decidida no backend.
  const { data: assertiveness, isLoading: loadingAssert } = useAssertiveness({ clientId, campaignIds })

  const kpis = data?.kpis ?? {}
  const stations = useMemo(() => data?.stations ?? [], [data])
  const detections = useMemo(() => data?.recent_detections ?? [], [data])
  const livePct = kpis.stations_monitored
    ? Math.round((kpis.stations_live / kpis.stations_monitored) * 100)
    : 0

  // Vazio = a consulta voltou e não há nada pra desenhar. Duas leituras
  // diferentes: "seus filtros não cruzaram" (o usuário tem o que desfazer) e
  // "não houve operação no período" (só o período resolve).
  // Assertividade — derivados do card. Ponteiro nulo em pct significa "não há
  // veiculação no período": mostramos "—", nunca 0% ou 100% inventados.
  const assertCur = assertiveness?.current ?? null
  const assertPct = loadingAssert || !assertCur || assertCur.pct == null
    ? '—'
    : `${assertCur.pct.toFixed(1).replace('.', ',')}%`
  const assertSub = (() => {
    if (loadingAssert || !assertCur) return ''
    const total = assertCur.auto + assertCur.miss
    const mes = monthNameFromISO(assertCur.month)
    if (!total) return `${mes} · sem veiculação no período`
    // O volume anda SEMPRE junto do percentual: um time que parou de digitar
    // manual é indistinguível de um matcher perfeito se só o % aparecer.
    const base = `${mes} · ${nf(assertCur.miss)} de ${nf(total)} não detectadas`
    const d = assertiveness?.delta_pp
    if (d == null || Math.abs(d) < 0.05) return base
    return `${base} · ${d > 0 ? '▲' : '▼'}${Math.abs(d).toFixed(1).replace('.', ',')}pp`
  })()

  const hasFilters = Boolean(clientId || campaignIds.length || status)
  const showEmpty = !isLoading && !!data &&
    stations.length === 0 && detections.length === 0 && !kpis.stations_monitored

  function clearFilters() {
    setClientId(null)
    setCampaignIds([])
    setStatus(null)
  }

  async function handleDownloadMap() {
    const el = mapRef.current
    if (!el || downloading) return
    setDownloading(true)
    try {
      const canvas = await html2canvas(el, { backgroundColor: '#ffffff', scale: 2, logging: false })
      canvas.toBlob((blob) => {
        if (!blob) return
        const url = URL.createObjectURL(blob)
        const a = document.createElement('a')
        a.href = url
        const ts = new Date().toISOString().slice(0, 10)
        a.download = `visao-gerencial-${ts}.png`
        document.body.appendChild(a)
        a.click()
        document.body.removeChild(a)
        setTimeout(() => URL.revokeObjectURL(url), 1500)
      }, 'image/png')
    } finally {
      setDownloading(false)
    }
  }

  return (
    <div className={'mg-page' + (fullscreen ? ' mg-page--fs' : '')}>
      <header className="mg-header">
        <h1 className="mg-title">Visão Gerencial</h1>
        <div className="mg-header-right">
          {!isLoading && !isError && (
            <span className="mg-live">
              <span className="mg-live-dot" />
              ao vivo · atualiza a cada 20s
              {isFetching && <span className="mg-refreshing" aria-label="atualizando" />}
            </span>
          )}
          <button
            type="button"
            className="mg-fs-btn"
            onClick={() => setFullscreen(v => !v)}
            aria-pressed={fullscreen}
            title={fullscreen ? 'Sair da tela cheia (Esc)' : 'Tela cheia'}
          >
            {fullscreen ? (
              <svg width="15" height="15" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden><path d="M6 2v2.5A1.5 1.5 0 0 1 4.5 6H2M14 6h-2.5A1.5 1.5 0 0 1 10 4.5V2M10 14v-2.5a1.5 1.5 0 0 1 1.5-1.5H14M2 10h2.5A1.5 1.5 0 0 1 6 11.5V14" /></svg>
            ) : (
              <svg width="15" height="15" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden><path d="M2 6V3.5A1.5 1.5 0 0 1 3.5 2H6M10 2h2.5A1.5 1.5 0 0 1 14 3.5V6M14 10v2.5a1.5 1.5 0 0 1-1.5 1.5H10M6 14H3.5A1.5 1.5 0 0 1 2 12.5V10" /></svg>
            )}
            <span>{fullscreen ? 'Sair' : 'Tela cheia'}</span>
          </button>
        </div>
      </header>

      {/* Barra de filtros em passos — mesma das telas de Veiculação. Aqui
          nenhum filtro destrava o próximo: a Visão Gerencial abre mostrando a
          operação inteira e os recortes só estreitam. Por isso os passos 1, 2
          e 4 são opcionais (badge vazada) e nada nasce bloqueado. O período
          sempre tem valor, então já entra concluído. */}
      <div className="flow-filters flow-filters--auto mg-flow">
        <div className={`flow-filter flow-filter--optional ${clientId ? 'flow-filter--done' : ''}`}>
          <label className="flow-filter-label" htmlFor="mg-client">
            <span className="flow-filter-label-step">1</span>
            Cliente
            {!clientId && <span className="flow-filter-tag">opcional</span>}
          </label>
          <RSelect
            inputId="mg-client"
            options={clientOpts}
            value={clientOpts.find(o => o.value === clientId) || null}
            onChange={opt => { setClientId(opt?.value || null); setCampaignIds([]) }}
            placeholder="Todos os clientes"
            isLoading={clientsQ.isPending}
            isClearable
            formatOptionLabel={formatClientOption}
          />
        </div>

        <div className={`flow-filter flow-filter--optional ${campaignIds.length ? 'flow-filter--done' : ''}`}>
          <label className="flow-filter-label" htmlFor="mg-campaigns">
            <span className="flow-filter-label-step">2</span>
            Campanhas
            {campaignIds.length
              ? <span className="flow-filter-hint">
                  {campaignIds.length} selecionada{campaignIds.length === 1 ? '' : 's'}
                </span>
              : <span className="flow-filter-tag">opcional</span>}
          </label>
          <RSelect
            inputId="mg-campaigns"
            options={campOpts}
            value={campOpts.filter(o => campaignIds.includes(o.value))}
            onChange={opts => setCampaignIds((opts || []).map(o => o.value))}
            placeholder="Todas as campanhas"
            isLoading={campaignsQ.isPending}
            isMulti
            isClearable
            closeMenuOnSelect={false}
          />
        </div>

        <div className="flow-filter flow-filter--done">
          <label className="flow-filter-label">
            <span className="flow-filter-label-step">3</span>
            Período
            {!isDefaultRange && (
              <button
                type="button"
                className="flow-range-reset flow-filter-hint"
                onClick={resetRange}
                title="Voltar pro ano corrente"
              >
                Resetar
              </button>
            )}
          </label>
          <div className="flow-range">
            <input type="date" value={from} max={to} onChange={e => setFrom(e.target.value)} aria-label="Data de início" />
            <span className="flow-range-arrow">→</span>
            <input type="date" value={to} min={from} onChange={e => setTo(e.target.value)} aria-label="Data de fim" />
          </div>
        </div>

        <div className={`flow-filter flow-filter--optional ${status ? 'flow-filter--done' : ''}`}>
          <label className="flow-filter-label" htmlFor="mg-status">
            <span className="flow-filter-label-step">4</span>
            Status
            {!status && <span className="flow-filter-tag">opcional</span>}
          </label>
          <RSelect
            inputId="mg-status"
            options={STATUS_OPTS}
            value={STATUS_OPTS.find(o => o.value === status) || null}
            onChange={opt => setStatus(opt?.value || null)}
            placeholder="Todos"
            isClearable
          />
        </div>
      </div>

      {!isError && showEmpty ? (
        <FlowEmptyState
          className="mg-empty detection-empty--veil"
          icon={hasFilters ? ICON_FILTER : ICON_RADAR}
          tone={hasFilters ? 'action' : 'mute'}
          title={hasFilters
            ? <>Nenhuma emissora nesse <strong>recorte</strong></>
            : 'Nada monitorado no período'}
          description={hasFilters
            ? 'Os filtros acima não cruzaram com nenhuma veiculação. Tire um deles ou amplie o período.'
            : 'Não há emissoras monitoradas entre as datas escolhidas. Amplie o período para ver a operação.'}
          actions={hasFilters
            ? <button type="button" className="detection-empty-cta" onClick={clearFilters}>Limpar filtros</button>
            : (!isDefaultRange
              ? <button type="button" className="detection-empty-cta" onClick={resetRange}>Voltar pro ano corrente</button>
              : null)}
          ghost={<ManagementGhost />}
        />
      ) : isError && !data ? (
        <div className="mg-error">
          <svg viewBox="0 0 24 24" width="38" height="38" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round"><path d="M12 9v4M12 17h.01" /><path d="M10.3 3.9 2.4 18a2 2 0 0 0 1.7 3h15.8a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0z" /></svg>
          <p className="mg-error-title">Não foi possível carregar a visão gerencial</p>
          <button className="btn btn-secondary" onClick={() => refetch()}>Tentar de novo</button>
        </div>
      ) : (
        <div className="mg-grid">
          <div className="mg-top">
            <div className="mg-kpis">
            <KpiCard icon={ICON_MAP} value={isLoading ? '—' : nf(kpis.stations_monitored)}
              label="Emissoras monitoradas"
              sub={isLoading ? '' : `no período · ${nf(kpis.states_count)}/26 estado${kpis.states_count === 1 ? '' : 's'}`} />
            <KpiCard icon={ICON_LIVE} live value={isLoading ? '—' : nf(kpis.stations_live)}
              label="Monitorando agora"
              sub={isLoading ? '' : `worker saudável · ${livePct}% online`} />
            <KpiCard icon={ICON_ASSERT} value={assertPct} label="Assertividade"
              sub={assertSub}
              info={(
                <InfoTip label="Como a assertividade é calculada" width={380}>
                  <AssertRule cur={loadingAssert ? null : assertCur} />
                </InfoTip>
              )} />
            <KpiCard icon={ICON_AIR} value={isLoading ? '—' : nf(kpis.airings_total)}
              label="Veiculações no período"
              sub={isLoading ? '' : `+${nf(kpis.airings_today)} hoje · ${nf(kpis.campaigns_count)} campanha${kpis.campaigns_count === 1 ? '' : 's'} · ${nf(kpis.materials_monitored)} materiais`} />
            </div>

            <section className="mg-card mg-map-card">
              <div className="mg-card-head">
                <span className="mg-card-title">Emissoras monitoradas</span>
                <span className="mg-card-meta">
                  {!isLoading && stations.length > 0 && (
                    <span>{nf(kpis.stations_live)} ao vivo</span>
                  )}
                  {!isLoading && stations.length > 0 && (
                    <button type="button" className="mg-map-dl" onClick={handleDownloadMap} disabled={downloading}
                      title="Baixar imagem do mapa" aria-label="Baixar imagem do mapa">
                      {downloading ? <span className="la-row-spinner" aria-hidden /> : (
                        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden><path d="M8 2v8M4.5 6.5L8 10l3.5-3.5" /><path d="M3 12v1.5A1.5 1.5 0 0 0 4.5 15h7a1.5 1.5 0 0 0 1.5-1.5V12" /></svg>
                      )}
                      <span>Baixar</span>
                    </button>
                  )}
                </span>
              </div>
              {isLoading ? (
                <div className="mg-map-skeleton"><div className="la-skel mg-map-skeleton-shape" /></div>
              ) : stations.length === 0 ? (
                <div className="mg-map-empty" ref={mapRef}>
                  <BrazilMap stations={[]} />
                  <span className="mg-map-empty-msg">Nenhuma emissora monitorada no filtro/período selecionado.</span>
                </div>
              ) : (
                <div ref={mapRef}><BrazilMap stations={stations} /></div>
              )}
            </section>
          </div>

          <section className="mg-card mg-feed-card">
              <div className="mg-card-head">
                <span className="mg-card-title">Veiculações ao vivo · todas as campanhas</span>
                {!isLoading && <span className="mg-feed-count">{detections.length}</span>}
              </div>
              {isLoading ? (
                <FeedSkeleton />
              ) : detections.length === 0 ? (
                <div className="mg-feed-empty">Nenhuma veiculação recente no recorte selecionado.</div>
              ) : (
                <div className="la-list la-stagger">
                  {detections.map(d => (
                    <LiveAiringRow key={d.id} detection={d}
                      isPlaying={playingId === d.id}
                      onPlayRequest={(id) => setPlayingId(id)}
                      onPlayClose={() => setPlayingId(null)} />
                  ))}
                </div>
              )}
          </section>
        </div>
      )}
    </div>
  )
}
