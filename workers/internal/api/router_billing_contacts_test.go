package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/api/handlers"
	"radiocheck/internal/catalog"
)

// Prova EXISTÊNCIA e o nome do parâmetro (chi.Walk), e que a rota está no grupo
// com JWT (401 sem token). O papel admin/operator é do subgrupo B do router,
// o mesmo dos writes de /stations.
func TestRotas_ContatosDeCobrancaRegistradas(t *testing.T) {
	h := NewRouter(Deps{StationBillingContacts: &handlers.StationBillingContactsHandler{}})
	r, ok := h.(Router)
	require.True(t, ok)
	registradas := map[string]bool{}
	require.NoError(t, chi.Walk(r.Mux, func(metodo, rota string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		registradas[metodo+" "+rota] = true
		return nil
	}))
	require.True(t, registradas["GET /v1/internal/stations/{id}/billing-contacts"])
	require.True(t, registradas["PUT /v1/internal/stations/{id}/billing-contacts"])

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/internal/stations/"+uuid.NewString()+"/billing-contacts", nil))
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

type contatosSemEmissora struct{}

func (contatosSemEmissora) Get(context.Context, uuid.UUID) (*catalog.StationBillingContacts, error) {
	return nil, pgx.ErrNoRows
}

func (contatosSemEmissora) Put(context.Context, uuid.UUID, catalog.BillingContacts, *uuid.UUID) (*catalog.StationBillingContacts, error) {
	return nil, pgx.ErrNoRows
}

// O papel: contato de cobrança é dado interno. Viewer (usuário de cliente) leva
// 403 na leitura e na escrita; admin e operator chegam ao handler (aqui, 404 da
// emissora inexistente).
func TestRotas_ContatosDeCobrancaSoAdminEOperator(t *testing.T) {
	viewer, admin, operator := issue(t, "viewer"), issue(t, "admin"), issue(t, "operator")
	h := NewRouter(Deps{StationBillingContacts: &handlers.StationBillingContactsHandler{Repo: contatosSemEmissora{}}})
	caminho := "/v1/internal/stations/" + uuid.NewString() + "/billing-contacts"
	for _, m := range []string{http.MethodGet, http.MethodPut} {
		require.Equal(t, http.StatusForbidden, do(t, h, m, caminho, viewer), "viewer "+m)
		require.Equal(t, http.StatusNotFound, do(t, h, m, caminho, admin), "admin "+m)
		require.Equal(t, http.StatusNotFound, do(t, h, m, caminho, operator), "operator "+m)
	}
}
