package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"radiocheck/internal/auth"
	"radiocheck/internal/postsale"
)

type posVendaHubFalso struct {
	gotClient   uuid.UUID
	gotBlock    postsale.BlockInput
	gotCampaign uuid.UUID
	gotFrom     time.Time
	gotTo       time.Time
	gotKind     postsale.CSVKind
	err         error
}

func (f *posVendaHubFalso) HubBlock(_ context.Context, clientID uuid.UUID, in postsale.BlockInput) (*postsale.HubBlockResult, error) {
	f.gotClient, f.gotBlock = clientID, in
	if f.err != nil {
		return nil, f.err
	}
	return &postsale.HubBlockResult{
		Block:    &postsale.CampaignBlock{CampaignID: in.CampaignID, Name: "Campanha X"},
		System:   postsale.BlockKPIs{ValorEntregue: 100},
		Stations: []postsale.StationPoint{},
	}, nil
}

func (f *posVendaHubFalso) PeriodCSV(_ context.Context, clientID, campaignID uuid.UUID, from, to time.Time, kind postsale.CSVKind) ([]byte, error) {
	f.gotClient, f.gotCampaign, f.gotFrom, f.gotTo, f.gotKind = clientID, campaignID, from, to, kind
	if f.err != nil {
		return nil, f.err
	}
	return []byte("a;b\n1;2\n"), nil
}

func comCliente(r *http.Request, cliente uuid.UUID) *http.Request {
	return r.WithContext(auth.ContextWithClaims(r.Context(), &auth.Claims{
		Role: "viewer", ClientID: &cliente, ClientIDs: []uuid.UUID{cliente},
	}))
}

func TestPostSaleHub_BlockRepassaOsAjustesEOClienteDasClaims(t *testing.T) {
	svc := &posVendaHubFalso{}
	h := &PostSaleHubHandler{svc: svc, log: zap.NewNop()}
	cliente, campanha := uuid.New(), uuid.New()
	corpo := `{"campaign_id":"` + campanha.String() + `","from":"2026-10-01","to":"2026-10-31",
	  "checking_text":"texto","checking_edited":true,"checking_rows":[],
	  "kpi_overrides":{"valor_entregue":1234.5}}`
	r := comCliente(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(corpo)), cliente)
	rec := httptest.NewRecorder()
	h.Block(rec, r)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, cliente, svc.gotClient)
	require.Equal(t, campanha, svc.gotBlock.CampaignID)
	require.Equal(t, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), svc.gotBlock.From)
	require.Equal(t, time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC), svc.gotBlock.To)
	require.Equal(t, "texto", svc.gotBlock.CheckingText)
	require.True(t, svc.gotBlock.CheckingEdited)
	require.NotNil(t, svc.gotBlock.KPIOverrides.ValorEntregue)
	require.Equal(t, 1234.5, *svc.gotBlock.KPIOverrides.ValorEntregue)
	require.False(t, svc.gotBlock.HasBundle, "o .zip do hub é do hub")

	var res map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res))
	require.Contains(t, res, "block")
	require.Contains(t, res, "system")
	require.Contains(t, res, "stations")
}

func TestPostSaleHub_BlockRecusaEntradaRuimCom400(t *testing.T) {
	h := &PostSaleHubHandler{svc: &posVendaHubFalso{}, log: zap.NewNop()}
	id := uuid.NewString()
	casos := map[string]string{
		"corpo quebrado":    `{`,
		"campanha ruim":     `{"campaign_id":"x","from":"2026-10-01","to":"2026-10-31"}`,
		"from ruim":         `{"campaign_id":"` + id + `","from":"01/10/2026","to":"2026-10-31"}`,
		"to ruim":           `{"campaign_id":"` + id + `","from":"2026-10-01","to":""}`,
		"período invertido": `{"campaign_id":"` + id + `","from":"2026-10-31","to":"2026-10-01"}`,
	}
	for nome, corpo := range casos {
		r := comCliente(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(corpo)), uuid.New())
		rec := httptest.NewRecorder()
		h.Block(rec, r)
		require.Equal(t, http.StatusBadRequest, rec.Code, nome)
	}
}

func TestPostSaleHub_SemClaimsEh403(t *testing.T) {
	h := &PostSaleHubHandler{svc: &posVendaHubFalso{}, log: zap.NewNop()}
	rec := httptest.NewRecorder()
	h.Block(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`)))
	require.Equal(t, http.StatusForbidden, rec.Code)
}

func TestPostSaleHub_NotFoundViraOMesmo404(t *testing.T) {
	h := &PostSaleHubHandler{svc: &posVendaHubFalso{err: postsale.ErrNotFound}, log: zap.NewNop()}
	id := uuid.NewString()
	r := comCliente(httptest.NewRequest(http.MethodPost, "/",
		strings.NewReader(`{"campaign_id":"`+id+`","from":"2026-10-01","to":"2026-10-31"}`)), uuid.New())
	rec := httptest.NewRecorder()
	h.Block(rec, r)
	require.Equal(t, http.StatusNotFound, rec.Code)

	r = comCliente(httptest.NewRequest(http.MethodGet,
		"/?campaign_id="+id+"&from=2026-10-01&to=2026-10-31", nil), uuid.New())
	rec = httptest.NewRecorder()
	h.DetailedCSV(rec, r)
	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestPostSaleHub_CSVsDevolvemOsBytesComONomeCerto(t *testing.T) {
	svc := &posVendaHubFalso{}
	h := &PostSaleHubHandler{svc: svc, log: zap.NewNop()}
	cliente, campanha := uuid.New(), uuid.New()
	q := "/?campaign_id=" + campanha.String() + "&from=2026-10-01&to=2026-10-31"

	rec := httptest.NewRecorder()
	h.ConsolidatedCSV(rec, comCliente(httptest.NewRequest(http.MethodGet, q, nil), cliente))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, postsale.CSVConsolidated, svc.gotKind)
	require.Equal(t, cliente, svc.gotClient)
	require.Equal(t, campanha, svc.gotCampaign)
	require.Equal(t, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), svc.gotFrom)
	require.Equal(t, time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC), svc.gotTo)
	require.Equal(t, "text/csv; charset=utf-8", rec.Header().Get("Content-Type"))
	require.Equal(t, `attachment; filename="relatorio-consolidado.csv"`, rec.Header().Get("Content-Disposition"))
	require.Equal(t, "a;b\n1;2\n", rec.Body.String())

	rec = httptest.NewRecorder()
	h.DetailedCSV(rec, comCliente(httptest.NewRequest(http.MethodGet, q, nil), cliente))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, postsale.CSVDetailed, svc.gotKind)
	require.Equal(t, "text/csv; charset=utf-8", rec.Header().Get("Content-Type"))
	require.Equal(t, `attachment; filename="relatorio-detalhado.csv"`, rec.Header().Get("Content-Disposition"))

	rec = httptest.NewRecorder()
	h.DetailedCSV(rec, comCliente(httptest.NewRequest(http.MethodGet,
		"/?campaign_id="+campanha.String()+"&from=2026-10-31&to=2026-10-01", nil), cliente))
	require.Equal(t, http.StatusBadRequest, rec.Code, "período invertido")
}

func TestPostSaleHub_PeriodoForaDaCampanhaEh400(t *testing.T) {
	h := &PostSaleHubHandler{svc: &posVendaHubFalso{err: postsale.ErrPeriodOutOfRange}, log: zap.NewNop()}
	id := uuid.NewString()
	r := comCliente(httptest.NewRequest(http.MethodPost, "/",
		strings.NewReader(`{"campaign_id":"`+id+`","from":"2026-10-01","to":"2026-10-31"}`)), uuid.New())
	rec := httptest.NewRecorder()
	h.Block(rec, r)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "period_out_of_range")

	r = comCliente(httptest.NewRequest(http.MethodGet,
		"/?campaign_id="+id+"&from=2026-10-01&to=2026-10-31", nil), uuid.New())
	rec = httptest.NewRecorder()
	h.ConsolidatedCSV(rec, r)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "period_out_of_range")
}

func TestPostSaleHub_ClienteDasClaimsTemQueSerUmSo(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	casos := map[string][]uuid.UUID{"nenhum": nil, "dois": {a, b}}
	id := uuid.NewString()
	for nome, ids := range casos {
		svc := &posVendaHubFalso{}
		h := &PostSaleHubHandler{svc: svc, log: zap.NewNop()}
		claims := func(r *http.Request) *http.Request {
			return r.WithContext(auth.ContextWithClaims(r.Context(), &auth.Claims{Role: "viewer", ClientIDs: ids}))
		}
		rec := httptest.NewRecorder()
		h.Block(rec, claims(httptest.NewRequest(http.MethodPost, "/",
			strings.NewReader(`{"campaign_id":"`+id+`","from":"2026-10-01","to":"2026-10-31"}`))))
		require.Equal(t, http.StatusForbidden, rec.Code, nome+" block")
		rec = httptest.NewRecorder()
		h.DetailedCSV(rec, claims(httptest.NewRequest(http.MethodGet,
			"/?campaign_id="+id+"&from=2026-10-01&to=2026-10-31", nil)))
		require.Equal(t, http.StatusForbidden, rec.Code, nome+" csv")
		require.Equal(t, uuid.Nil, svc.gotClient, nome+": o serviço não pode ser chamado")
	}
}

func TestPostSaleHub_BlockRepassaOCorpoTodo(t *testing.T) {
	svc := &posVendaHubFalso{}
	h := &PostSaleHubHandler{svc: svc, log: zap.NewNop()}
	est := uuid.New()
	corpo := `{"campaign_id":"` + uuid.NewString() + `","from":"2026-10-01","to":"2026-10-31",
	  "checking_rows":[{"station_id":"` + est.String() + `","name":"Radio X","kind":"compensation","note":"obs","delivery_pct":70}],
	  "kpi_overrides":{"valor_entregue":10.5,"impactos":2000,"bonificacao":33.25}}`
	rec := httptest.NewRecorder()
	h.Block(rec, comCliente(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(corpo)), uuid.New()))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Len(t, svc.gotBlock.CheckingRows, 1)
	row := svc.gotBlock.CheckingRows[0]
	require.Equal(t, est, row.StationID)
	require.Equal(t, "Radio X", row.Name)
	require.Equal(t, postsale.RowKind("compensation"), row.Kind)
	require.Equal(t, "obs", row.Note)
	require.NotNil(t, row.DeliveryPct)
	require.Equal(t, 70, *row.DeliveryPct)
	o := svc.gotBlock.KPIOverrides
	require.NotNil(t, o.ValorEntregue)
	require.NotNil(t, o.Impactos)
	require.NotNil(t, o.Bonificacao)
	require.Equal(t, 10.5, *o.ValorEntregue)
	require.Equal(t, int64(2000), *o.Impactos)
	require.Equal(t, 33.25, *o.Bonificacao)
}

func TestPostSaleHub_BlockRecusaCampoDesconhecido(t *testing.T) {
	svc := &posVendaHubFalso{}
	h := &PostSaleHubHandler{svc: svc, log: zap.NewNop()}
	corpo := `{"campaign_id":"` + uuid.NewString() + `","from":"2026-10-01","to":"2026-10-31","kpi_override":{"impactos":1}}`
	rec := httptest.NewRecorder()
	h.Block(rec, comCliente(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(corpo)), uuid.New()))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, uuid.Nil, svc.gotClient, "nada chega ao serviço")
	require.Contains(t, rec.Body.String(), "unknown field")
}

func TestPostSaleHub_BlockRecusaDadosDepoisDoJSON(t *testing.T) {
	svc := &posVendaHubFalso{}
	h := &PostSaleHubHandler{svc: svc, log: zap.NewNop()}
	corpo := `{"campaign_id":"` + uuid.NewString() + `","from":"2026-10-01","to":"2026-10-31"}{"x":1}`
	rec := httptest.NewRecorder()
	h.Block(rec, comCliente(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(corpo)), uuid.New()))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "trailing data")
	require.Equal(t, uuid.Nil, svc.gotClient, "nada chega ao serviço")
}

func TestPostSaleHub_CorpoGrandeDemaisEh413(t *testing.T) {
	h := &PostSaleHubHandler{svc: &posVendaHubFalso{}, log: zap.NewNop()}
	corpo := `{"checking_text":"` + strings.Repeat("a", (1<<20)+10) + `"}`
	rec := httptest.NewRecorder()
	h.Block(rec, comCliente(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(corpo)), uuid.New()))
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
}

func TestPostSaleHub_ErroGenericoEh500SemVazarOTexto(t *testing.T) {
	h := &PostSaleHubHandler{svc: &posVendaHubFalso{err: errors.New("pg: segredo")}, log: zap.NewNop()}
	id := uuid.NewString()
	rec := httptest.NewRecorder()
	h.DetailedCSV(rec, comCliente(httptest.NewRequest(http.MethodGet,
		"/?campaign_id="+id+"&from=2026-10-01&to=2026-10-31", nil), uuid.New()))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.NotContains(t, rec.Body.String(), "segredo")
}
