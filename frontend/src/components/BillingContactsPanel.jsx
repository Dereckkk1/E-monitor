// Contatos de cobrança da emissora (Sugestão #43 do hub, spec
// 2026-12-16-cobranca-emissoras-design §5.2). O hub manda toda segunda a
// cobrança das falhas da semana anterior para o Para, com o Cc em cópia. O
// "E-mail comercial" dos Dados comerciais NÃO é usado pela cobrança.
//
// Salva pela rota própria (PUT /stations/{id}/billing-contacts), com botão do
// bloco: o formulário da página reescreve o cadastro inteiro pelo PUT /stations/{id}.
import { useState } from 'react'
import { useStationBillingContacts, useUpdateStationBillingContacts } from '../api/hooks'

const linhas = (texto) => texto.split('\n').map(s => s.trim()).filter(Boolean)
const juntar = (lista) => (lista ?? []).join('\n')

function emSaoPaulo(iso) {
  if (!iso) return ''
  return new Intl.DateTimeFormat('pt-BR', {
    timeZone: 'America/Sao_Paulo', day: '2-digit', month: '2-digit', year: 'numeric',
  }).format(new Date(iso))
}

const ORIGEM = { planilha: 'Carga inicial da planilha', tela: 'Editado na tela' }

// O texto do servidor só vale no 400 (a mensagem de validação, em português);
// 404/500 chegam como "not found"/"internal error" e não servem à pessoa.
function mensagemDeErro(err) {
  const r = err?.response
  if (r?.status === 400 && typeof r.data === 'string' && r.data.trim()) return r.data.trim()
  return 'Não foi possível salvar os contatos.'
}

export default function BillingContactsPanel({ stationId }) {
  const { data, isLoading, isError } = useStationBillingContacts(stationId)
  const salvar = useUpdateStationBillingContacts()
  const [form, setForm] = useState(null)
  const [salvo, setSalvo] = useState(false)

  // Ajuste de estado durante o render (e não em useEffect): quando o dado do
  // servidor muda (carga, ou o que ele gravou depois do Salvar), o formulário o acompanha.
  const [dadoVisto, setDadoVisto] = useState(null)
  if (data && data !== dadoVisto) {
    setDadoVisto(data)
    setForm({ to: juntar(data.to), cc: juntar(data.cc), phones: juntar(data.phones) })
  }

  // Difere do que o servidor tem? (compara as listas, não o texto: espaço e linha
  // em branco sobrando não são alteração.) A página tem outro botão de salvar,
  // o do cadastro, que não grava estes contatos.
  const mesmaLista = (texto, lista) => JSON.stringify(linhas(texto)) === JSON.stringify(lista ?? [])
  const alterado = !!(form && data) && !(
    mesmaLista(form.to, data.to) && mesmaLista(form.cc, data.cc) && mesmaLista(form.phones, data.phones))

  function setF(k, v) {
    setSalvo(false)
    setForm(f => ({ ...f, [k]: v }))
  }

  async function onSalvar() {
    setSalvo(false)
    try {
      await salvar.mutateAsync({ id: stationId, to: linhas(form.to), cc: linhas(form.cc), phones: linhas(form.phones) })
      setSalvo(true)
    } catch {
      // a mensagem sai de salvar.error, abaixo
    }
  }

  return (
    <section className="edit-section" aria-labelledby="contatos-cobranca-titulo">
      <h3 className="edit-section-title" id="contatos-cobranca-titulo">Contatos de cobrança</h3>
      <div className="edit-section-body">
        {isLoading && <p className="text-muted" style={{ margin: 0 }}>Carregando…</p>}
        {isError && <p role="alert" style={{ margin: 0, color: 'var(--c-danger)' }}>Não foi possível carregar os contatos.</p>}
        {form && data && (
          <>
            {data.to.length === 0 && (
              <p className="field-hint" style={{ margin: 0 }}>
                Sem e-mail no Para: a emissora não recebe a cobrança semanal e aparece para a CS no hub.
              </p>
            )}
            <div className="field">
              <label htmlFor="cobranca-para">Para (um e-mail por linha)</label>
              <textarea id="cobranca-para" className="input" rows={3} value={form.to} aria-describedby="cobranca-para-dica"
                onChange={e => setF('to', e.target.value)} style={{ resize: 'vertical' }} />
              <span className="field-hint" id="cobranca-para-dica">Recebe a cobrança semanal das falhas, enviada pelo hub.</span>
            </div>
            <div className="field">
              <label htmlFor="cobranca-cc">Cópia (Cc), um e-mail por linha</label>
              <textarea id="cobranca-cc" className="input" rows={2} value={form.cc}
                onChange={e => setF('cc', e.target.value)} style={{ resize: 'vertical' }} />
            </div>
            <div className="field">
              <label htmlFor="cobranca-fones">Telefones (um por linha)</label>
              <textarea id="cobranca-fones" className="input" rows={2} value={form.phones} aria-describedby="cobranca-fones-dica"
                onChange={e => setF('phones', e.target.value)} style={{ resize: 'vertical' }} />
              <span className="field-hint" id="cobranca-fones-dica">Guardados para a cobrança por WhatsApp, que ainda não existe.</span>
            </div>
            {data.source && (
              <span className="field-hint">{ORIGEM[data.source] ?? data.source} em {emSaoPaulo(data.updated_at)}</span>
            )}
            {salvar.isError && (
              <p role="alert" style={{ margin: 0, fontSize: 13, color: 'var(--c-danger)' }}>{mensagemDeErro(salvar.error)}</p>
            )}
            <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 10 }}>
              <button type="button" className="btn btn-secondary" onClick={onSalvar} disabled={salvar.isPending}>
                {salvar.isPending ? 'Salvando…' : 'Salvar contatos'}
              </button>
              {alterado && <span className="field-hint">Alterações não salvas</span>}
              <span role="status" className="text-muted" style={{ fontSize: 13, color: 'var(--c-success)' }}>{salvo ? 'Salvo ✓' : ''}</span>
            </div>
          </>
        )}
      </div>
    </section>
  )
}
