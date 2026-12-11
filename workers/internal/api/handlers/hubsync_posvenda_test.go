package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/catalog"
	"radiocheck/internal/postsale"
)

// Espelho de pós-venda, lado receptor — spec do hub
// 2026-12-10-espelho-pos-venda-hub-emonitor.md §4.2 (post_sale.upsert), §4.3
// (GET /hub/pos-vendas) e as provas do §8.

// fichaDaSpec é o exemplo LITERAL do §3 da spec, com o clienteId trocado. O hub
// manda isto; se um nome ou tipo mudar de um lado só, este teste quebra.
func fichaDaSpec(clienteHub, id, atualizadoEm string) string {
	return `{
  "id": "` + id + `",
  "clienteId": "` + clienteHub + `",
  "titulo": "Pós-venda · Cliente Oscar",
  "meios": ["radio", "ooh"],
  "campanhas": [{ "id": "hubcamp-1", "nome": "Cliente Oscar | Novembro", "codigo": "EH-AB12CD" }],
  "periodo": { "de": "2026-11-23", "ate": "2026-11-30" },
  "criadoEm": "2026-12-08T13:26:14.000Z",
  "enviadoEm": "2026-12-08T13:27:11.000Z",
  "aberturas": { "abriram": 0, "total": 6 },
  "link": "https://clientes.emidiastec.com.br/cs/pos-venda/` + id + `",
  "atualizadoEm": "` + atualizadoEm + `"
}`
}

func eventoPosVenda(ficha string) string {
	return `{"eventId":"` + uuid.NewString() + `","event":"post_sale.upsert","data":{` +
		`"eventId":"` + uuid.NewString() + `","emitidoEm":"2026-12-08T13:27:12.000Z","postSale":` + ficha + `}}`
}

func enviaPosVenda(t *testing.T, h *HubSyncHandler, corpo string) (int, respUsuario) {
	t.Helper()
	rec, req := pedidoSync(corpo, chaveDeTeste)
	h.Receive(rec, req)
	var r respUsuario
	if rec.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &r))
		// O worker do hub só dá o evento por entregue com `res.ok && corpo.ok === true`:
		// TODA resposta 200 do receptor (espelhado e ignorado) tem de levar ok:true.
		require.Contains(t, rec.Body.String(), `"ok":true`, rec.Body.String())
		require.True(t, r.OK)
	}
	return rec.Code, r
}

func contaPosVenda(t *testing.T, ctx context.Context, pool *pgxpool.Pool) (espelhos, relatorios, destinatarios int) {
	t.Helper()
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM post_sale_mirrors`).Scan(&espelhos))
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM post_sale_reports`).Scan(&relatorios))
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM post_sale_report_recipients`).Scan(&destinatarios))
	return
}

func TestPosVendaUpsert_SemChaveE401(t *testing.T) {
	h := NewHubSyncHandler(nil, hubConfigurado())
	rec, req := pedidoSync(eventoPosVenda(fichaDaSpec("hc-1", "x", "2026-12-08T13:27:11.000Z")), "")
	h.Receive(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestPosVendaUpsert_GravaAFichaDaSpec(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	hid := "hc-pv-1"
	cliente := criaClienteCom(t, ctx, pool, "Cliente Oscar", nil, &hid)
	h := NewHubSyncHandler(pool, hubConfigurado())

	code, r := enviaPosVenda(t, h, eventoPosVenda(fichaDaSpec(hid, "hubpv-1", "2026-12-08T13:27:11.000Z")))
	require.Equal(t, http.StatusOK, code)
	require.True(t, r.OK)
	require.Equal(t, "espelhado", r.Acao)

	var (
		clientID, origin, title, link string
		media                         []string
		recips, opened                int
		de, ate                       time.Time
		campanhas                     string
		enviado, atualizado           time.Time
	)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT client_id::text, origin, title, link, media, recipients, opened,
		       period_from, period_to, campaigns::text, sent_at, origin_updated_at
		  FROM post_sale_mirrors WHERE origin_id = 'hubpv-1'`).
		Scan(&clientID, &origin, &title, &link, &media, &recips, &opened, &de, &ate, &campanhas, &enviado, &atualizado))
	require.Equal(t, cliente, clientID, "traduzido por clients.hub_id")
	require.Equal(t, "hub", origin)
	require.Equal(t, "Pós-venda · Cliente Oscar", title)
	require.Equal(t, []string{"radio", "ooh"}, media)
	require.Equal(t, 6, recips)
	require.Equal(t, 0, opened)
	require.Equal(t, "2026-11-23", de.Format("2006-01-02"))
	require.Equal(t, "2026-11-30", ate.Format("2006-01-02"))
	require.Equal(t, "https://clientes.emidiastec.com.br/cs/pos-venda/hubpv-1", link)
	require.JSONEq(t, `[{"id":"hubcamp-1","nome":"Cliente Oscar | Novembro","codigo":"EH-AB12CD"}]`, campanhas)
	require.Equal(t, time.Date(2026, 12, 8, 13, 27, 11, 0, time.UTC), enviado.UTC())
	require.Equal(t, time.Date(2026, 12, 8, 13, 27, 11, 0, time.UTC), atualizado.UTC())
}

func TestPosVendaUpsert_MaisVelhoEIgualNaoRegravam(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	hid := "hc-pv-2"
	criaClienteCom(t, ctx, pool, "Cliente", nil, &hid)
	h := NewHubSyncHandler(pool, hubConfigurado())

	code, r := enviaPosVenda(t, h, eventoPosVenda(fichaDaSpec(hid, "hubpv-2", "2026-12-08T13:27:11.000Z")))
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "espelhado", r.Acao)

	// Mais NOVO: grava.
	novo := strings.Replace(fichaDaSpec(hid, "hubpv-2", "2026-12-09T09:00:00.000Z"),
		`"abriram": 0`, `"abriram": 4`, 1)
	code, r = enviaPosVenda(t, h, eventoPosVenda(novo))
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "espelhado", r.Acao)

	// Mais VELHO (e com número diferente): 200 ignorado, nada muda.
	velho := strings.Replace(fichaDaSpec(hid, "hubpv-2", "2026-12-08T20:00:00.000Z"),
		`"abriram": 0`, `"abriram": 1`, 1)
	code, r = enviaPosVenda(t, h, eventoPosVenda(velho))
	require.Equal(t, http.StatusOK, code, "ignorar é 2xx: senão o outbox tenta 8 vezes e vai à DLQ")
	require.Equal(t, "ignorado", r.Acao)
	require.Equal(t, "mais-velho", r.Motivo)

	// IGUAL: idempotente.
	code, r = enviaPosVenda(t, h, eventoPosVenda(novo))
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "ignorado", r.Acao)

	var opened, n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT opened FROM post_sale_mirrors WHERE origin_id='hubpv-2'`).Scan(&opened))
	require.Equal(t, 4, opened)
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM post_sale_mirrors`).Scan(&n))
	require.Equal(t, 1, n)
}

func TestPosVendaUpsert_ClienteSemHubIdEIgnoradoCom2xx(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	criaClienteCom(t, ctx, pool, "Sem ponte", nil, nil) // existe, mas sem hub_id
	h := NewHubSyncHandler(pool, hubConfigurado())

	code, r := enviaPosVenda(t, h, eventoPosVenda(fichaDaSpec("hc-que-nao-existe", "hubpv-3", "2026-12-08T13:27:11.000Z")))
	require.Equal(t, http.StatusOK, code)
	require.True(t, r.OK)
	require.Equal(t, "ignorado", r.Acao)
	require.Equal(t, "cliente-sem-ponte", r.Motivo)

	esp, _, _ := contaPosVenda(t, ctx, pool)
	require.Zero(t, esp)
}

func TestPosVendaUpsert_Malformada400(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	hid := "hc-pv-4"
	criaClienteCom(t, ctx, pool, "Cliente", nil, &hid)
	h := NewHubSyncHandler(pool, hubConfigurado())
	boa := fichaDaSpec(hid, "hubpv-4", "2026-12-08T13:27:11.000Z")

	casos := map[string]string{
		"sem postSale":      `{"eventId":"e","event":"post_sale.upsert","data":{"eventId":"x"}}`,
		"postSale nulo":     `{"eventId":"e","event":"post_sale.upsert","data":{"postSale":null}}`,
		"data nao e objeto": `{"eventId":"e","event":"post_sale.upsert","data":"texto"}`,
		"sem id":            eventoPosVenda(strings.Replace(boa, `"id": "hubpv-4"`, `"id": ""`, 1)),
		"sem titulo":        eventoPosVenda(strings.Replace(boa, `"titulo": "Pós-venda · Cliente Oscar"`, `"titulo": ""`, 1)),
		"meio desconhecido": eventoPosVenda(strings.Replace(boa, `["radio", "ooh"]`, `["tv"]`, 1)),
		"periodo torto":     eventoPosVenda(strings.Replace(boa, `"2026-11-23"`, `"23/11/2026"`, 1)),
		"atualizadoEm ruim": eventoPosVenda(strings.Replace(boa, `"atualizadoEm": "2026-12-08T13:27:11.000Z"`, `"atualizadoEm": "ontem"`, 1)),
		"link perigoso":     eventoPosVenda(strings.Replace(boa, `"https://clientes.emidiastec.com.br/cs/pos-venda/hubpv-4"`, `"javascript:alert(1)"`, 1)),
	}
	nomes := make([]string, 0, len(casos))
	for n := range casos {
		nomes = append(nomes, n)
	}
	sort.Strings(nomes)
	for _, nome := range nomes {
		code, _ := enviaPosVenda(t, h, casos[nome])
		require.Equal(t, http.StatusBadRequest, code, nome)
	}
	esp, _, _ := contaPosVenda(t, ctx, pool)
	require.Zero(t, esp, "ficha malformada não grava nada")
}

// D4 + anti-eco: receber o espelho NÃO emite nada ao hub e NÃO cria relatório,
// destinatário nem e-mail. O "hub" abaixo conta qualquer chamada que o E-monitor
// faça para ele durante o recebimento.
func TestPosVendaUpsert_NaoEmiteAoHubNemCriaRelatorioOuDestinatario(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	hid := "hc-pv-5"
	criaClienteCom(t, ctx, pool, "Cliente", nil, &hid)
	contador := novoHubContador(t)
	h := NewHubSyncHandler(pool, contador.cliente())

	for _, at := range []string{"2026-12-08T13:27:11.000Z", "2026-12-09T13:27:11.000Z"} {
		code, _ := enviaPosVenda(t, h, eventoPosVenda(fichaDaSpec(hid, "hubpv-5", at)))
		require.Equal(t, http.StatusOK, code)
	}
	time.Sleep(150 * time.Millisecond) // emissão seria em segundo plano

	require.Empty(t, contador.tipos(), "o espelho vindo do hub nunca volta ao hub")
	esp, rel, dest := contaPosVenda(t, ctx, pool)
	require.Equal(t, 1, esp)
	require.Zero(t, rel, "nenhum relatório próprio nasce do espelho")
	require.Zero(t, dest, "nenhum destinatário (logo, nenhum e-mail) nasce do espelho")
}

// ── GET /hub/pos-vendas ─────────────────────────────────────────────────────

func pedidoPosVendas(query, chave string) (*httptest.ResponseRecorder, *http.Request) {
	req := httptest.NewRequest(http.MethodGet, "/v1/internal/hub/pos-vendas"+query, nil)
	if chave != "" {
		req.Header.Set("X-Hub-Platform-Key", chave)
	}
	return httptest.NewRecorder(), req
}

func TestHubPosVendas_SemChaveEChaveErradaSao401(t *testing.T) {
	h := NewHubSyncHandler(nil, hubConfigurado())
	for _, chave := range []string{"", "pk_outra"} {
		rec, req := pedidoPosVendas("", chave)
		h.ListPosVendas(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code)
	}
}

type respostaPosVendas struct {
	Items      []json.RawMessage `json:"items"`
	NextCursor *string           `json:"nextCursor"`
}

// enviadoProprio cria um pós-venda enviado de verdade (via repositório) e um
// rascunho, ambos do cliente dado.
func enviadoProprio(t *testing.T, ctx context.Context, pool *pgxpool.Pool, repo *postsale.Repo, clienteID uuid.UUID, titulo string) uuid.UUID {
	t.Helper()
	camp, err := catalog.NewCampaigns(pool).Create(ctx, catalog.CreateCampaignInput{
		Name: "C-" + uuid.NewString()[:8], ClientID: clienteID,
		StartDate: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), EndDate: time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC),
		TargetStations: []uuid.UUID{},
	})
	require.NoError(t, err)
	rep, err := repo.CreateDraft(ctx, postsale.CreateDraftInput{ClientID: clienteID, Title: titulo})
	require.NoError(t, err)
	require.NoError(t, repo.ReplaceBlocks(ctx, rep.ID, []postsale.BlockRow{{
		CampaignID: camp.ID, From: time.Date(2026, 6, 5, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC),
	}}))
	_, err = repo.CreateRecipients(ctx, rep.ID, []postsale.RecipientInput{
		{Email: "x-" + uuid.NewString()[:6] + "@empresa.com", Name: "X", Token: "tok-" + uuid.NewString()},
	})
	require.NoError(t, err)
	require.NoError(t, repo.MarkSent(ctx, rep.ID, []byte(`{"version":1}`)))
	return rep.ID
}

func TestHubPosVendas_SoProprioEnviado_PaginaPorCursor_ContratoDaFicha(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	hid := "hc-pv-6"
	cliID := uuid.MustParse(criaClienteCom(t, ctx, pool, "Cliente", nil, &hid))
	repo := postsale.NewRepo(pool)
	repo.SetHub(nil, "https://e-monitor.online")
	h := NewHubSyncHandler(pool, hubConfigurado()).ComPosVenda(repo)

	a := enviadoProprio(t, ctx, pool, repo, cliID, "Pós A")
	b := enviadoProprio(t, ctx, pool, repo, cliID, "Pós B")
	c := enviadoProprio(t, ctx, pool, repo, cliID, "Pós C")
	rascunho, err := repo.CreateDraft(ctx, postsale.CreateDraftInput{ClientID: cliID, Title: "rascunho"})
	require.NoError(t, err)
	// Um espelho do hub NUNCA aparece aqui.
	code, _ := enviaPosVenda(t, h, eventoPosVenda(fichaDaSpec(hid, "hubpv-nao-volta", "2026-12-08T13:27:11.000Z")))
	require.Equal(t, http.StatusOK, code)

	esperados := map[string]bool{a.String(): true, b.String(): true, c.String(): true}
	achados := map[string]bool{}
	cursor := ""
	paginas := 0
	for {
		q := "?limit=2"
		if cursor != "" {
			q += "&cursor=" + cursor
		}
		rec, req := pedidoPosVendas(q, chaveDeTeste)
		h.ListPosVendas(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var r respostaPosVendas
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &r))
		paginas++
		require.LessOrEqual(t, len(r.Items), 2)
		for _, raw := range r.Items {
			// Contrato: as chaves EXATAS do §3, nem uma a mais.
			var m map[string]any
			require.NoError(t, json.Unmarshal(raw, &m))
			chaves := make([]string, 0, len(m))
			for k := range m {
				chaves = append(chaves, k)
			}
			sort.Strings(chaves)
			require.Equal(t, []string{"aberturas", "atualizadoEm", "campanhas", "clienteId", "criadoEm",
				"enviadoEm", "id", "link", "meios", "periodo", "titulo"}, chaves)
			var f postsale.Ficha
			require.NoError(t, json.Unmarshal(raw, &f))
			require.NoError(t, f.Validar())
			require.NotEqual(t, rascunho.ID.String(), f.ID, "rascunho nunca atravessa")
			require.NotEqual(t, "hubpv-nao-volta", f.ID, "espelho do hub nunca volta")
			require.Equal(t, cliID.String(), f.ClienteID, "o clienteId é o id do cliente NA ORIGEM (o E-monitor)")
			require.Equal(t, "https://e-monitor.online/admin/pos-venda/"+f.ID, f.Link)
			require.Equal(t, []string{"radio"}, f.Meios)
			require.False(t, achados[f.ID], "repetida entre páginas")
			achados[f.ID] = true
		}
		if r.NextCursor == nil {
			break
		}
		cursor = *r.NextCursor
		require.Less(t, paginas, 100)
	}
	require.Equal(t, esperados, achados)
	require.Equal(t, 2, paginas, "3 fichas em páginas de 2")
}

func TestHubPosVendas_CursorInvalidoE400(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	_ = ctx
	h := NewHubSyncHandler(pool, hubConfigurado())
	rec, req := pedidoPosVendas("?cursor=lixo", chaveDeTeste)
	h.ListPosVendas(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}
