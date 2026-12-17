package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/auth"
	"radiocheck/internal/catalog"
)

type cobrancaFake struct {
	res     *catalog.BillingContextResult
	err     error
	pediu   uuid.UUID
	cliente uuid.UUID
	itens   []catalog.BillingContextItemIn
}

func (f *cobrancaFake) Build(_ context.Context, id, cli uuid.UUID, itens []catalog.BillingContextItemIn) (*catalog.BillingContextResult, error) {
	f.pediu, f.cliente, f.itens = id, cli, itens
	return f.res, f.err
}

func pedeCobranca(t *testing.T, h *HubBillingHandler, campanha, corpo string, cliente *uuid.UUID) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/v1/internal/hub/campaigns/"+campanha+"/billing-context", strings.NewReader(corpo))
	rc := chi.NewRouteContext()
	rc.URLParams.Add("campaignID", campanha)
	ctx := context.WithValue(r.Context(), chi.RouteCtxKey, rc)
	if cliente != nil {
		ctx = auth.ContextWithClaims(ctx, &auth.Claims{Role: "viewer", ClientIDs: []uuid.UUID{*cliente}})
	}
	rec := httptest.NewRecorder()
	h.Context(rec, r.WithContext(ctx))
	return rec
}

func corpoCobranca(dias ...string) string {
	b, _ := json.Marshal(map[string]any{"items": []map[string]any{{
		"station_id": uuid.NewString(), "type_id": uuid.NewString(), "days": dias,
	}}})
	return string(b)
}

func resultadoDe(camp, cli uuid.UUID) *catalog.BillingContextResult {
	return &catalog.BillingContextResult{
		Campaign: catalog.BillingCampaign{ID: camp, ClientID: cli, Name: "X", ClientName: "Cliente X", State: "active"},
		Stations: []catalog.BillingStation{}, Items: []catalog.BillingItem{},
	}
}

func TestHubBilling_DevolveOContextoComOsDiasEmOrdem(t *testing.T) {
	cli, camp := uuid.New(), uuid.New()
	f := &cobrancaFake{res: resultadoDe(camp, cli)}
	rec := pedeCobranca(t, &HubBillingHandler{Repo: f}, camp.String(), corpoCobranca("2026-12-16", "2026-12-14"), &cli)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, camp, f.pediu)
	require.Equal(t, cli, f.cliente, "o cliente é o das claims, nunca um parâmetro")
	require.Equal(t, []string{"2026-12-14", "2026-12-16"}, f.itens[0].Days)
	var corpo map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &corpo))
	c := corpo["campaign"].(map[string]any)
	require.Equal(t, "Cliente X", c["client_name"])
	_, vazou := c["client_id"]
	require.False(t, vazou)
}

func TestHubBilling_OutroClienteOuInexistente404(t *testing.T) {
	cli := uuid.New()
	h := &HubBillingHandler{Repo: &cobrancaFake{res: resultadoDe(uuid.New(), uuid.New())}}
	rec := pedeCobranca(t, h, uuid.NewString(), corpoCobranca("2026-12-14"), &cli)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Equal(t, "not found\n", rec.Body.String())

	h = &HubBillingHandler{Repo: &cobrancaFake{err: catalog.ErrCampaignNotFound}}
	rec = pedeCobranca(t, h, uuid.NewString(), corpoCobranca("2026-12-14"), &cli)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Equal(t, "not found\n", rec.Body.String())
}

func TestHubBilling_SemClaims403(t *testing.T) {
	require.Equal(t, http.StatusForbidden, pedeCobranca(t, &HubBillingHandler{Repo: &cobrancaFake{}}, uuid.NewString(), corpoCobranca("2026-12-14"), nil).Code)
}

func TestHubBilling_SemRepo404(t *testing.T) {
	cli := uuid.New()
	require.Equal(t, http.StatusNotFound, pedeCobranca(t, &HubBillingHandler{}, uuid.NewString(), corpoCobranca("2026-12-14"), &cli).Code)
}

func TestHubBilling_Recusas(t *testing.T) {
	cli := uuid.New()
	st, tp := uuid.NewString(), uuid.NewString()
	item := func(s, t string, dias ...string) map[string]any {
		return map[string]any{"station_id": s, "type_id": t, "days": dias}
	}
	corpo := func(itens ...map[string]any) string {
		b, _ := json.Marshal(map[string]any{"items": itens})
		return string(b)
	}
	muitos := make([]map[string]any, 501)
	for i := range muitos {
		muitos[i] = item(uuid.NewString(), tp, "2026-12-14")
	}
	diasDemais := make([]string, 32)
	for i := range diasDemais {
		diasDemais[i] = fmt.Sprintf("2026-12-%02d", i%31+1)
	}
	casos := []struct {
		nome, campanha, corpo string
		status                int
		trecho                string
	}{
		{"campaignID inválido", "nao-e-uuid", corpoCobranca("2026-12-14"), 400, "invalid campaignID"},
		{"sem itens", uuid.NewString(), `{"items":[]}`, 400, "items required"},
		{"campo desconhecido", uuid.NewString(), `{"items":[],"extra":1}`, 400, "invalid body"},
		{"lixo depois do JSON", uuid.NewString(), corpoCobranca("2026-12-14") + `{}`, 400, "trailing data"},
		{"chave sobrando no fim", uuid.NewString(), corpoCobranca("2026-12-14") + `}`, 400, "trailing data"},
		{"colchete sobrando no fim", uuid.NewString(), corpoCobranca("2026-12-14") + `]`, 400, "trailing data"},
		{"mais de 500 itens", uuid.NewString(), corpo(muitos...), 413, "too many items"},
		{"mais de 31 dias", uuid.NewString(), corpo(item(st, tp, diasDemais...)), 413, "too many days"},
		{"station_id torto", uuid.NewString(), corpo(item("x", tp, "2026-12-14")), 400, "items[0].station_id invalid"},
		{"type_id torto", uuid.NewString(), corpo(item(st, "x", "2026-12-14")), 400, "items[0].type_id invalid"},
		{"sem dias", uuid.NewString(), corpo(item(st, tp)), 400, "items[0].days required"},
		{"dia torto", uuid.NewString(), corpo(item(st, tp, "16/12/2026")), 400, "items[0].days[0] invalid"},
		{"mês 13", uuid.NewString(), corpo(item(st, tp, "2026-13-01")), 400, "items[0].days[0] invalid"},
		{"dia repetido", uuid.NewString(), corpo(item(st, tp, "2026-12-14", "2026-12-14")), 400, "items[0].days duplicated"},
		{"item repetido", uuid.NewString(), corpo(item(st, tp, "2026-12-14"), item(st, tp, "2026-12-15")), 400, "items[1] duplicated"},
		{"corpo acima de 1 MiB", uuid.NewString(), `{"items":[{"station_id":"` + strings.Repeat("a", 1<<20) + `"}]}`, 413, "body too large"},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			f := &cobrancaFake{}
			rec := pedeCobranca(t, &HubBillingHandler{Repo: f}, c.campanha, c.corpo, &cli)
			require.Equal(t, c.status, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), c.trecho)
			require.Nil(t, f.itens, "recusa não chega ao repositório")
		})
	}
}

// H2/H3: os tetos são ACEITOS no limite — o hub manda lotes de exatamente 500 itens.
func TestHubBilling_AceitaOsTetosExatos(t *testing.T) {
	cli, camp := uuid.New(), uuid.New()
	itens := make([]map[string]any, 500)
	for i := range itens {
		itens[i] = map[string]any{"station_id": uuid.NewString(), "type_id": uuid.NewString(), "days": []string{"2026-12-14"}}
	}
	b, _ := json.Marshal(map[string]any{"items": itens})
	f := &cobrancaFake{res: resultadoDe(camp, cli)}
	rec := pedeCobranca(t, &HubBillingHandler{Repo: f}, camp.String(), string(b), &cli)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, f.itens, 500)

	dias := make([]string, 31)
	for i := range dias {
		dias[i] = fmt.Sprintf("2026-12-%02d", i+1)
	}
	f = &cobrancaFake{res: resultadoDe(camp, cli)}
	rec = pedeCobranca(t, &HubBillingHandler{Repo: f}, camp.String(), corpoCobranca(dias...), &cli)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, f.itens[0].Days, 31)
}

func TestHubBilling_ErroDoBanco500SemTextoInterno(t *testing.T) {
	cli := uuid.New()
	h := &HubBillingHandler{Repo: &cobrancaFake{err: errors.New("pq: senha xyz")}}
	rec := pedeCobranca(t, h, uuid.NewString(), corpoCobranca("2026-12-14"), &cli)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Equal(t, "internal error\n", rec.Body.String())
}
