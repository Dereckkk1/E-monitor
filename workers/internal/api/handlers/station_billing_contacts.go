package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"radiocheck/internal/auth"
	"radiocheck/internal/catalog"
)

// BillingContactsStore é o recorte de catalog.BillingContactsRepo que a tela usa
// (interface para o teste montar o handler sem banco).
type BillingContactsStore interface {
	Get(ctx context.Context, stationID uuid.UUID) (*catalog.StationBillingContacts, error)
	Put(ctx context.Context, stationID uuid.UUID, c catalog.BillingContacts, by *uuid.UUID) (*catalog.StationBillingContacts, error)
}

// StationBillingContactsHandler serve os contatos de cobrança da emissora para
// o bloco da /stations/:id/edit (Sugestão #43, spec do hub
// 2026-12-16-cobranca-emissoras-design §5.2). Rota própria, e não o PUT
// /stations/{id}: aquele reescreve o cadastro inteiro. Mora no subgrupo
// admin/operator do router.
type StationBillingContactsHandler struct {
	Repo BillingContactsStore
}

// limiteCorpoContatos: 20 + 20 e-mails e 10 telefones cabem com folga em 64 KiB.
const limiteCorpoContatos = 64 << 10

// Get GET /v1/internal/stations/{id}/billing-contacts
func (h *StationBillingContactsHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}
	c, err := h.Repo.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// Put PUT /v1/internal/stations/{id}/billing-contacts — substitui Para, Cc e
// telefones. A recusa de e-mail/telefone volta 400 com a mensagem (a tela a mostra).
func (h *StationBillingContactsHandler) Put(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, limiteCorpoContatos)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var in catalog.BillingContacts
	if err := dec.Decode(&in); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid body: "+err.Error(), http.StatusBadRequest)
		return
	}
	n, err := catalog.NormalizeBillingContacts(in)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var by *uuid.UUID
	if c, ok := auth.ClaimsFromContext(r.Context()); ok && c != nil && c.UserID != uuid.Nil {
		u := c.UserID
		by = &u
	}
	out, err := h.Repo.Put(r.Context(), id, n, by)
	if err != nil {
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			http.Error(w, "not found", http.StatusNotFound)
		case errors.Is(err, catalog.ErrInvalidBillingContacts):
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}
	writeJSON(w, http.StatusOK, out)
}
