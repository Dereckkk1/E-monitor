package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/auth"
	"radiocheck/internal/catalog"
)

type contatosFake struct {
	get       *catalog.StationBillingContacts
	err       error
	gravou    *catalog.BillingContacts
	gravouPor *uuid.UUID
}

func (f *contatosFake) Get(_ context.Context, _ uuid.UUID) (*catalog.StationBillingContacts, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.get, nil
}

func (f *contatosFake) Put(_ context.Context, id uuid.UUID, c catalog.BillingContacts, by *uuid.UUID) (*catalog.StationBillingContacts, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.gravou, f.gravouPor = &c, by
	origem := "tela"
	return &catalog.StationBillingContacts{StationID: id, BillingContacts: c, Source: &origem, UpdatedBy: by}, nil
}

func pedeContatos(t *testing.T, h http.HandlerFunc, metodo, estacao, corpo string, claims *auth.Claims) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(metodo, "/v1/internal/stations/"+estacao+"/billing-contacts", strings.NewReader(corpo))
	rc := chi.NewRouteContext()
	rc.URLParams.Add("id", estacao)
	ctx := context.WithValue(r.Context(), chi.RouteCtxKey, rc)
	if claims != nil {
		ctx = auth.ContextWithClaims(ctx, claims)
	}
	rec := httptest.NewRecorder()
	h(rec, r.WithContext(ctx))
	return rec
}

func TestContatosCobranca_GetDevolveOsContatos(t *testing.T) {
	st := uuid.New()
	origem := "planilha"
	f := &contatosFake{get: &catalog.StationBillingContacts{StationID: st, Source: &origem,
		BillingContacts: catalog.BillingContacts{To: []string{"opec@radio.test"}, Cc: []string{}, Phones: []string{}}}}
	h := &StationBillingContactsHandler{Repo: f}
	rec := pedeContatos(t, h.Get, http.MethodGet, st.String(), "", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var corpo map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &corpo))
	require.Equal(t, []any{"opec@radio.test"}, corpo["to"])
	require.Equal(t, "planilha", corpo["source"])
}

func TestContatosCobranca_EmissoraInexistente404(t *testing.T) {
	h := &StationBillingContactsHandler{Repo: &contatosFake{err: pgx.ErrNoRows}}
	require.Equal(t, http.StatusNotFound, pedeContatos(t, h.Get, http.MethodGet, uuid.NewString(), "", nil).Code)
	require.Equal(t, http.StatusNotFound, pedeContatos(t, h.Put, http.MethodPut, uuid.NewString(), `{"to":["a@radio.test"]}`, nil).Code)
}

func TestContatosCobranca_IdInvalido400(t *testing.T) {
	h := &StationBillingContactsHandler{Repo: &contatosFake{}}
	require.Equal(t, http.StatusBadRequest, pedeContatos(t, h.Get, http.MethodGet, "nao-e-uuid", "", nil).Code)
	require.Equal(t, http.StatusBadRequest, pedeContatos(t, h.Put, http.MethodPut, "nao-e-uuid", `{}`, nil).Code)
}

func TestContatosCobranca_PutNormalizaEGravaQuemEditou(t *testing.T) {
	f := &contatosFake{}
	h := &StationBillingContactsHandler{Repo: f}
	quem := uuid.New()
	rec := pedeContatos(t, h.Put, http.MethodPut, uuid.NewString(),
		`{"to":[" Opec@Radio.test ","opec@radio.test"],"cc":["opec@radio.test","gerente@radio.test"],"phones":["(11)  5555-0101"]}`,
		&auth.Claims{UserID: quem, Role: "admin"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []string{"opec@radio.test"}, f.gravou.To)
	require.Equal(t, []string{"gerente@radio.test"}, f.gravou.Cc)
	require.Equal(t, []string{"(11) 5555-0101"}, f.gravou.Phones)
	require.Equal(t, quem, *f.gravouPor)
}

func TestContatosCobranca_PutEmailInvalido400ComAMensagem(t *testing.T) {
	f := &contatosFake{}
	h := &StationBillingContactsHandler{Repo: f}
	rec := pedeContatos(t, h.Put, http.MethodPut, uuid.NewString(), `{"to":["opec(at)radio.test"]}`, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), `e-mail inválido em Para: "opec(at)radio.test"`)
	require.Nil(t, f.gravou, "não chega ao repositório")
}

func TestContatosCobranca_PutCampoDesconhecido400(t *testing.T) {
	h := &StationBillingContactsHandler{Repo: &contatosFake{}}
	rec := pedeContatos(t, h.Put, http.MethodPut, uuid.NewString(), `{"para":["a@radio.test"]}`, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestContatosCobranca_PutCorpoGrande413(t *testing.T) {
	h := &StationBillingContactsHandler{Repo: &contatosFake{}}
	corpo := `{"to":["` + strings.Repeat("a", 70<<10) + `@radio.test"]}`
	require.Equal(t, http.StatusRequestEntityTooLarge, pedeContatos(t, h.Put, http.MethodPut, uuid.NewString(), corpo, nil).Code)
}

func TestContatosCobranca_ErroDoBanco500SemTextoInterno(t *testing.T) {
	h := &StationBillingContactsHandler{Repo: &contatosFake{err: errors.New("pq: senha xyz")}}
	rec := pedeContatos(t, h.Get, http.MethodGet, uuid.NewString(), "", nil)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Equal(t, "internal error\n", rec.Body.String())
	rec = pedeContatos(t, h.Put, http.MethodPut, uuid.NewString(), `{"to":["a@radio.test"]}`, nil)
	require.Equal(t, "internal error\n", rec.Body.String())
}
