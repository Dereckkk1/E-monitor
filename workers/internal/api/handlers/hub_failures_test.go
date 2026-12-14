package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"radiocheck/internal/auth"
	"radiocheck/internal/catalog"
)

type repoFalhasFake struct {
	res   *catalog.MonthlyResult
	err   error
	pediu uuid.UUID
}

func (f *repoFalhasFake) ByMonth(_ context.Context, id uuid.UUID) (*catalog.MonthlyResult, error) {
	f.pediu = id
	return f.res, f.err
}

// pedeFalhas monta a requisição como o grupo /hub a entrega: claims de viewer
// com UM cliente (o RequireHubKeyScoped faz isso) e o {campaignID} do chi.
func pedeFalhas(t *testing.T, h *HubFailuresHandler, campanha string, cliente *uuid.UUID) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/v1/internal/hub/campaigns/"+campanha+"/failures-by-month", nil)
	rc := chi.NewRouteContext()
	rc.URLParams.Add("campaignID", campanha)
	ctx := context.WithValue(r.Context(), chi.RouteCtxKey, rc)
	if cliente != nil {
		ctx = auth.ContextWithClaims(ctx, &auth.Claims{Role: "viewer", ClientIDs: []uuid.UUID{*cliente}})
	}
	rec := httptest.NewRecorder()
	h.ByMonth(rec, r.WithContext(ctx))
	return rec
}

func TestHubFailures_DevolveOResultadoComOLinkDaTela(t *testing.T) {
	cli := uuid.New()
	camp := uuid.New()
	repo := &repoFalhasFake{res: &catalog.MonthlyResult{
		Campaign:      catalog.MonthlyCampaign{ID: camp, ClientID: cli, Name: "X", State: "active"},
		ComputedUntil: "2026-12-13", Months: []catalog.MonthlyMonth{},
	}}
	h := &HubFailuresHandler{Repo: repo, Portal: "https://e-monitor.online/"}
	rec := pedeFalhas(t, h, camp.String(), &cli)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body %s", rec.Code, rec.Body.String())
	}
	var corpo map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &corpo); err != nil {
		t.Fatal(err)
	}
	links := corpo["links"].(map[string]any)
	want := "https://e-monitor.online/admin/station-failures?campaign=" + camp.String() + "&view=by_campaign"
	if links["screen"] != want {
		t.Fatalf("screen = %v; want %s", links["screen"], want)
	}
	if _, vazou := corpo["campaign"].(map[string]any)["client_id"]; vazou {
		t.Fatalf("client_id não pode sair na resposta")
	}
	if repo.pediu != camp {
		t.Fatalf("repo recebeu %s", repo.pediu)
	}
}

func TestHubFailures_SemPortalOLinkENull(t *testing.T) {
	cli := uuid.New()
	camp := uuid.New()
	h := &HubFailuresHandler{Repo: &repoFalhasFake{res: &catalog.MonthlyResult{
		Campaign: catalog.MonthlyCampaign{ID: camp, ClientID: cli}, Months: []catalog.MonthlyMonth{},
	}}}
	rec := pedeFalhas(t, h, camp.String(), &cli)
	var corpo map[string]any
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &corpo); err != nil {
		t.Fatal(err)
	}
	if corpo["links"].(map[string]any)["screen"] != nil {
		t.Fatalf("screen = %v; want null", corpo["links"])
	}
}

// Anti-oráculo: campanha de OUTRO cliente responde igual a inexistente.
func TestHubFailures_OutroCliente404(t *testing.T) {
	dono := uuid.New()
	outro := uuid.New()
	h := &HubFailuresHandler{Repo: &repoFalhasFake{res: &catalog.MonthlyResult{
		Campaign: catalog.MonthlyCampaign{ID: uuid.New(), ClientID: dono},
	}}}
	rec := pedeFalhas(t, h, uuid.NewString(), &outro)
	if rec.Code != http.StatusNotFound || rec.Body.String() != "not found\n" {
		t.Fatalf("status = %d, body %q; want 404 \"not found\\n\"", rec.Code, rec.Body.String())
	}
}

func TestHubFailures_Inexistente404(t *testing.T) {
	cli := uuid.New()
	h := &HubFailuresHandler{Repo: &repoFalhasFake{err: catalog.ErrCampaignNotFound}}
	rec := pedeFalhas(t, h, uuid.NewString(), &cli)
	if rec.Code != http.StatusNotFound || rec.Body.String() != "not found\n" {
		t.Fatalf("status = %d, body %q; want 404 \"not found\\n\"", rec.Code, rec.Body.String())
	}
}

func TestHubFailures_SemRepo404(t *testing.T) {
	cli := uuid.New()
	h := &HubFailuresHandler{}
	if rec := pedeFalhas(t, h, uuid.NewString(), &cli); rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d; want 404", rec.Code)
	}
}

func TestHubFailures_IdInvalido400(t *testing.T) {
	cli := uuid.New()
	h := &HubFailuresHandler{Repo: &repoFalhasFake{}}
	if rec := pedeFalhas(t, h, "nao-e-uuid", &cli); rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d; want 400", rec.Code)
	}
}

func TestHubFailures_SemClaims403(t *testing.T) {
	h := &HubFailuresHandler{Repo: &repoFalhasFake{}}
	if rec := pedeFalhas(t, h, uuid.NewString(), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d; want 403", rec.Code)
	}
}

func TestHubFailures_ErroDoBanco500SemTextoInterno(t *testing.T) {
	cli := uuid.New()
	h := &HubFailuresHandler{Repo: &repoFalhasFake{err: errors.New("pq: senha do banco xyz")}}
	rec := pedeFalhas(t, h, uuid.NewString(), &cli)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d; want 500", rec.Code)
	}
	if got := rec.Body.String(); got != "internal error\n" {
		t.Fatalf("body = %q; não pode vazar o erro interno", got)
	}
}

// Cancelada: a tela de falhas por emissora responde 404 para ela; sem link.
func TestHubFailures_CanceladaSemLink(t *testing.T) {
	cli := uuid.New()
	camp := uuid.New()
	h := &HubFailuresHandler{Portal: "https://e-monitor.online/", Repo: &repoFalhasFake{res: &catalog.MonthlyResult{
		Campaign: catalog.MonthlyCampaign{ID: camp, ClientID: cli, State: "cancelled"}, Months: []catalog.MonthlyMonth{},
	}}}
	rec := pedeFalhas(t, h, camp.String(), &cli)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body %s", rec.Code, rec.Body.String())
	}
	var corpo map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &corpo); err != nil {
		t.Fatal(err)
	}
	if corpo["links"].(map[string]any)["screen"] != nil {
		t.Fatalf("screen = %v; want null", corpo["links"])
	}
}
