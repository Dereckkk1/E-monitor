package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"radiocheck/internal/mcp/mcptest"
)

// Situação das falhas, lado receptor — Sugestão #44, spec do hub
// 2026-12-16-cs-situacao-falhas-emonitor-design.md §4.2 (failure_status.replace).

const (
	sfEstA = "aaaaaaaa-0000-4000-8000-000000000001"
	sfEstB = "bbbbbbbb-0000-4000-8000-000000000002"
	sfTipo = "cccccccc-0000-4000-8000-000000000003"
)

// sfFotoDoContrato é o payload do CONTRATO combinado com o plano do hub. Se um
// nome ou tipo mudar de um lado só, este teste quebra.
func sfFotoDoContrato(campanha, snapshotAt string) string {
	return `{
  "campaign_id": "` + campanha + `",
  "snapshot_at": "` + snapshotAt + `",
  "computed_until": "2026-12-15",
  "days": [
    { "station_id": "` + sfEstA + `", "type_id": "` + sfTipo + `", "day": "2026-11-24",
      "situation": "bonificada", "failures": 2, "paid": 2, "paid_on": ["2026-11-26", "2026-11-26"], "remainder": null },
    { "station_id": "` + sfEstA + `", "type_id": "` + sfTipo + `", "day": "2026-11-25",
      "situation": "parcial", "failures": 2, "paid": 1, "paid_on": ["2026-11-27"], "remainder": "falhou" },
    { "station_id": "` + sfEstB + `", "type_id": "` + sfTipo + `", "day": "2026-11-24",
      "situation": "em_verificacao", "failures": 1, "paid": 0, "paid_on": [], "remainder": null }
  ]
}`
}

// sfEvento embrulha o payload no envelope do canal (o mesmo do post_sale.upsert):
// { eventId, event, occurredAt, data } — syncWorker.ts do hub.
func sfEvento(dados string) string {
	return `{"eventId":"` + uuid.NewString() + `","event":"failure_status.replace",` +
		`"occurredAt":"2026-12-16T13:00:01.000Z","data":` + dados + `}`
}

func sfEnvia(t *testing.T, h *HubSyncHandler, corpo string) (int, respUsuario) {
	t.Helper()
	rec, req := pedidoSync(corpo, chaveDeTeste)
	h.Receive(rec, req)
	var r respUsuario
	if rec.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &r))
		// O worker do hub só dá o evento por entregue com `res.ok && corpo.ok === true`.
		require.True(t, r.OK, rec.Body.String())
	}
	return rec.Code, r
}

// sfCampanha: um cliente (hubID nil = sem ponte) e uma campanha de nov/2026.
func sfCampanha(t *testing.T, ctx context.Context, pool *pgxpool.Pool, hubID *string) string {
	t.Helper()
	cliente := criaClienteCom(t, ctx, pool, "Cliente Echo", nil, hubID)
	return mcptest.Campanha(t, ctx, pool, uuid.MustParse(cliente), "Cliente Echo | Ref. 11/26", "2026-11-01", "2026-11-30").String()
}

type sfLinha struct {
	Est, Dia, Situacao string
	Falhas, Pagas      int
	PagoEm             []string
	Resto              *string
}

func sfLer(t *testing.T, ctx context.Context, pool *pgxpool.Pool, campanha string) []sfLinha {
	t.Helper()
	rows, err := pool.Query(ctx, `
		SELECT station_id::text, day::text, situation, failures, paid, paid_on::text[], remainder
		  FROM hub_failure_status WHERE campaign_id = $1::uuid
		 ORDER BY station_id, day`, campanha)
	require.NoError(t, err)
	defer rows.Close()
	var out []sfLinha
	for rows.Next() {
		var l sfLinha
		require.NoError(t, rows.Scan(&l.Est, &l.Dia, &l.Situacao, &l.Falhas, &l.Pagas, &l.PagoEm, &l.Resto))
		out = append(out, l)
	}
	require.NoError(t, rows.Err())
	return out
}

func TestSituacaoFalhas_SemChaveE401(t *testing.T) {
	h := NewHubSyncHandler(nil, hubConfigurado())
	rec, req := pedidoSync(sfEvento(sfFotoDoContrato(uuid.NewString(), "2026-12-16T13:00:00.000Z")), "")
	h.Receive(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestSituacaoFalhas_GravaAFotografiaDoContrato(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	hid := "hc-sf-1"
	camp := sfCampanha(t, ctx, pool, &hid)
	h := NewHubSyncHandler(pool, hubConfigurado())

	code, r := sfEnvia(t, h, sfEvento(sfFotoDoContrato(camp, "2026-12-16T13:00:00.000Z")))
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "substituido", r.Acao)
	require.Empty(t, r.Motivo)

	got := sfLer(t, ctx, pool, camp)
	require.Len(t, got, 3)
	require.Equal(t, sfLinha{Est: sfEstA, Dia: "2026-11-24", Situacao: "bonificada", Falhas: 2, Pagas: 2,
		PagoEm: []string{"2026-11-26", "2026-11-26"}}, got[0])
	falhou := "falhou"
	require.Equal(t, sfLinha{Est: sfEstA, Dia: "2026-11-25", Situacao: "parcial", Falhas: 2, Pagas: 1,
		PagoEm: []string{"2026-11-27"}, Resto: &falhou}, got[1])
	require.Equal(t, sfEstB, got[2].Est)
	require.Equal(t, "em_verificacao", got[2].Situacao)
	require.Empty(t, got[2].PagoEm)

	var em time.Time
	var ate string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT DISTINCT snapshot_at, computed_until::text FROM hub_failure_status WHERE campaign_id = $1::uuid`,
		camp).Scan(&em, &ate))
	require.True(t, time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC).Equal(em))
	require.Equal(t, "2026-12-15", ate)
}

func TestSituacaoFalhas_TrocaInteiraEDiasVazioApaga(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	hid := "hc-sf-2"
	camp := sfCampanha(t, ctx, pool, &hid)
	h := NewHubSyncHandler(pool, hubConfigurado())

	code, _ := sfEnvia(t, h, sfEvento(sfFotoDoContrato(camp, "2026-12-16T13:00:00.000Z")))
	require.Equal(t, http.StatusOK, code)
	require.Len(t, sfLer(t, ctx, pool, camp), 3)

	um := `{"campaign_id":"` + camp + `","snapshot_at":"2026-12-16T14:00:00.000Z","computed_until":null,"days":[` +
		`{"station_id":"` + sfEstB + `","type_id":"` + sfTipo + `","day":"2026-11-24","situation":"falhou",` +
		`"failures":1,"paid":0,"paid_on":[],"remainder":null}]}`
	code, r := sfEnvia(t, h, sfEvento(um))
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "substituido", r.Acao)
	got := sfLer(t, ctx, pool, camp)
	require.Len(t, got, 1, "a fotografia troca a INTEIRA: o que não veio some")
	require.Equal(t, "falhou", got[0].Situacao)

	vazio := `{"campaign_id":"` + camp + `","snapshot_at":"2026-12-16T15:00:00.000Z","computed_until":"2026-12-15","days":[]}`
	code, r = sfEnvia(t, h, sfEvento(vazio))
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "substituido", r.Acao)
	require.Empty(t, sfLer(t, ctx, pool, camp), "days vazio apaga a fotografia")
}

func TestSituacaoFalhas_MaisVelhoE200IgnoradoERepetidoEIdempotente(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	hid := "hc-sf-3"
	camp := sfCampanha(t, ctx, pool, &hid)
	h := NewHubSyncHandler(pool, hubConfigurado())
	nova := sfEvento(sfFotoDoContrato(camp, "2026-12-16T14:00:00.000Z"))

	code, r := sfEnvia(t, h, nova)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "substituido", r.Acao)

	velha := `{"campaign_id":"` + camp + `","snapshot_at":"2026-12-16T13:00:00.000Z","computed_until":null,"days":[]}`
	code, r = sfEnvia(t, h, sfEvento(velha))
	require.Equal(t, http.StatusOK, code, "ignorar é 2xx: senão o outbox tenta 8 vezes e vai à DLQ")
	require.Equal(t, "ignorado", r.Acao)
	require.Equal(t, "mais-velho", r.Motivo)
	require.Len(t, sfLer(t, ctx, pool, camp), 3, "a mais velha não apagou a mais nova")

	code, r = sfEnvia(t, h, nova)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "substituido", r.Acao)
	require.Len(t, sfLer(t, ctx, pool, camp), 3)
}

func TestSituacaoFalhas_CampanhaInexistenteOuSemPonteE200Ignorado(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	h := NewHubSyncHandler(pool, hubConfigurado())

	code, r := sfEnvia(t, h, sfEvento(sfFotoDoContrato(uuid.NewString(), "2026-12-16T13:00:00.000Z")))
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "ignorado", r.Acao)
	require.Equal(t, "campanha-inexistente", r.Motivo)

	semPonte := sfCampanha(t, ctx, pool, nil)
	code, r = sfEnvia(t, h, sfEvento(sfFotoDoContrato(semPonte, "2026-12-16T13:00:00.000Z")))
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "ignorado", r.Acao)
	require.Equal(t, "cliente-sem-ponte", r.Motivo)
	require.Empty(t, sfLer(t, ctx, pool, semPonte))
}

func TestSituacaoFalhas_ForaDoContratoE400ENaoGrava(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	hid := "hc-sf-4"
	camp := sfCampanha(t, ctx, pool, &hid)
	h := NewHubSyncHandler(pool, hubConfigurado())
	boa := sfFotoDoContrato(camp, "2026-12-16T13:00:00.000Z")

	casos := map[string]string{
		"data nao e objeto":       `{"eventId":"e","event":"failure_status.replace","data":"texto"}`,
		"sem data":                `{"eventId":"e","event":"failure_status.replace"}`,
		"sem days":                sfEvento(`{"campaign_id":"` + camp + `","snapshot_at":"2026-12-16T13:00:00.000Z","computed_until":null}`),
		"situacao antiga":         sfEvento(strings.Replace(boa, `"situation": "bonificada"`, `"situation": "cobrada"`, 1)),
		"paid_on antes do dia":    sfEvento(strings.Replace(boa, `["2026-11-27"]`, `["2026-11-20"]`, 1)),
		"paid maior que failures": sfEvento(strings.Replace(boa, `"failures": 1, "paid": 0`, `"failures": 1, "paid": 2`, 1)),
		"campaign_id torto":       sfEvento(strings.Replace(boa, camp, "nao-e-uuid", 1)),
		// Antes do teto: 2^32+1 gravava 1 calado; 2^31 dava 500 e DLQ no hub.
		"failures 2^32+1": sfEvento(strings.Replace(boa, `"failures": 1, "paid": 0`, `"failures": 4294967297, "paid": 0`, 1)),
		"failures 2^31":   sfEvento(strings.Replace(boa, `"failures": 1, "paid": 0`, `"failures": 2147483648, "paid": 0`, 1)),
	}
	nomes := make([]string, 0, len(casos))
	for n := range casos {
		nomes = append(nomes, n)
	}
	sort.Strings(nomes)
	for _, nome := range nomes {
		code, _ := sfEnvia(t, h, casos[nome])
		require.Equal(t, http.StatusBadRequest, code, nome)
	}
	require.Empty(t, sfLer(t, ctx, pool, camp), "fotografia fora do contrato não grava nada")
}

// Relógio do hub adiantado: snapshot_at mais de 10 min à frente do relógio daqui é
// 400 e não grava. Aceito, congelaria a campanha — a marca ficaria no futuro e toda
// fotografia sincera seguinte seria "mais velha".
func TestSituacaoFalhas_RelogioAdiantadoE400ENaoGrava(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	hid := "hc-sf-6"
	camp := sfCampanha(t, ctx, pool, &hid)
	h := NewHubSyncHandler(pool, hubConfigurado())
	h.agora = func() time.Time { return time.Date(2026, 12, 16, 12, 50, 0, 0, time.UTC) }

	code, r := sfEnvia(t, h, sfEvento(sfFotoDoContrato(camp, "2026-12-16T13:00:00.000Z")))
	require.Equal(t, http.StatusOK, code, "exatamente 10 min à frente ainda passa")
	require.Equal(t, "substituido", r.Acao)

	vazio := `{"campaign_id":"` + camp + `","snapshot_at":"2026-12-16T13:00:00.001Z","computed_until":null,"days":[]}`
	code, _ = sfEnvia(t, h, sfEvento(vazio))
	require.Equal(t, http.StatusBadRequest, code)
	require.Len(t, sfLer(t, ctx, pool, camp), 3, "a adiantada não apagou nada")
	var marca time.Time
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT snapshot_at FROM hub_failure_snapshots WHERE campaign_id = $1::uuid`, camp).Scan(&marca))
	require.True(t, time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC).Equal(marca), "a marca não foi ao futuro")
}

// Corpo acima do teto do /hub/sync (8 MiB) é 413, não 400 "bad request": o hub e o
// log distinguem "grande demais" de "torto". O aviso leva o tamanho e o limite.
func TestHubSync_CorpoAcimaDoTetoE413(t *testing.T) {
	core, logs := observer.New(zapcore.WarnLevel)
	restaura := zap.ReplaceGlobals(zap.New(core))
	defer restaura()
	h := NewHubSyncHandler(nil, hubConfigurado())

	// Um único valor JSON de `total` bytes: o decoder só cruza o teto se o valor
	// não fechar antes dele. Evento desconhecido: dentro do teto, 200 do default.
	corpo := func(total int) string {
		cabeca := `{"eventId":"e","event":"evento.futuro","data":"`
		pe := `"}`
		return cabeca + strings.Repeat("a", total-len(cabeca)-len(pe)) + pe
	}

	rec, req := pedidoSync(corpo(limiteCorpoSync), chaveDeTeste)
	h.Receive(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "8 MiB exatos ainda passam")
	require.Empty(t, logs.All())

	rec, req = pedidoSync(corpo(limiteCorpoSync+1), chaveDeTeste)
	h.Receive(rec, req)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	avisos := logs.FilterMessage("hub: corpo do /hub/sync acima do teto").All()
	require.Len(t, avisos, 1)
	campos := avisos[0].ContextMap()
	require.EqualValues(t, limiteCorpoSync, campos["limite"])
	require.EqualValues(t, limiteCorpoSync+1, campos["content_length"])
}

// sfFotoGrande monta uma fotografia de n dias (100 por emissora, a partir de 01/09).
func sfFotoGrande(t *testing.T, campanha string, n int) string {
	t.Helper()
	inicio := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	tipo := uuid.NewString()
	dias := make([]map[string]any, 0, n)
	for len(dias) < n {
		est := uuid.NewString()
		for d := 0; d < 100 && len(dias) < n; d++ {
			dias = append(dias, map[string]any{
				"station_id": est, "type_id": tipo, "day": inicio.AddDate(0, 0, d).Format(time.DateOnly),
				"situation": "em_verificacao", "failures": 1, "paid": 0, "paid_on": []string{}, "remainder": nil,
			})
		}
	}
	b, err := json.Marshal(map[string]any{
		"campaign_id": campanha, "snapshot_at": "2026-12-16T13:00:00.000Z",
		"computed_until": "2026-12-15", "days": dias,
	})
	require.NoError(t, err)
	return string(b)
}

func TestSituacaoFalhas_FotografiaMaiorQue1MiBPassa(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	hid := "hc-sf-5"
	camp := sfCampanha(t, ctx, pool, &hid)
	h := NewHubSyncHandler(pool, hubConfigurado())

	dados := sfFotoGrande(t, camp, 7000)
	require.Greater(t, len(dados), 1<<20, "a fotografia do teste precisa passar do teto antigo de 1 MiB")
	code, r := sfEnvia(t, h, sfEvento(dados))
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "substituido", r.Acao)
	var n int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM hub_failure_status WHERE campaign_id = $1::uuid`, camp).Scan(&n))
	require.Equal(t, 7000, n)
}
