package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"radiocheck/internal/catalog"
)

// HubBillingRepo é o recorte de catalog.BillingContextRepo que a rota usa.
type HubBillingRepo interface {
	Build(ctx context.Context, campaignID, clientID uuid.UUID, items []catalog.BillingContextItemIn) (*catalog.BillingContextResult, error)
}

// HubBillingHandler serve POST /v1/internal/hub/campaigns/{campaignID}/billing-context
// (spec do hub 2026-12-16-cobranca-emissoras-design §5.3): para os dias que o hub
// vai cobrar das emissoras, o contato de cada emissora e, por dia, os spots que
// podiam tocar e as faixas. POST porque leva a lista; não grava nada.
//
// Mora no grupo /hub, atrás do RequireHubKeyScoped: o cliente é o das claims (um
// só). Campanha de outro cliente responde 404, igual a inexistente. JSON
// estrito, como o post-sale/block.
type HubBillingHandler struct {
	Repo HubBillingRepo
	Log  *zap.Logger
}

const (
	maxItensCobranca    = 500
	maxDiasPorItem      = 31
	limiteCorpoCobranca = 1 << 20
)

type hubBillingRequest struct {
	Items []hubBillingItem `json:"items"`
}

type hubBillingItem struct {
	StationID string   `json:"station_id"`
	TypeID    string   `json:"type_id"`
	Days      []string `json:"days"`
}

// Context POST /v1/internal/hub/campaigns/{campaignID}/billing-context
func (h *HubBillingHandler) Context(w http.ResponseWriter, r *http.Request) {
	clientID, ok := hubScopeClient(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "campaignID"))
	if err != nil {
		http.Error(w, "invalid campaignID", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, limiteCorpoCobranca)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var in hubBillingRequest
	if err := dec.Decode(&in); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid body: "+err.Error(), http.StatusBadRequest)
		return
	}
	// Depois do objeto só pode vir o fim do corpo: More() não pega "}" nem "]" sobrando.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		http.Error(w, "invalid body: trailing data", http.StatusBadRequest)
		return
	}
	items, status, msg := validaItensCobranca(in.Items)
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	if h.Repo == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	res, err := h.Repo.Build(r.Context(), id, clientID, items)
	if err != nil {
		if errors.Is(err, catalog.ErrCampaignNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if h.Log != nil {
			fields := []zap.Field{
				zap.String("op", "billing_context"),
				zap.String("campaign_id", id.String()),
				zap.String("client_id", clientID.String()),
				zap.Error(err),
			}
			if errors.Is(err, context.Canceled) {
				h.Log.Warn("hub billing: requisição cancelada", fields...)
			} else {
				h.Log.Error("hub billing: billing_context", fields...)
			}
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if res.Campaign.ClientID != clientID { // cinto e suspensório: o Build já confere
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// validaItensCobranca: 413 acima dos tetos; 400 para o resto. Devolve os dias em
// ordem crescente.
func validaItensCobranca(itens []hubBillingItem) ([]catalog.BillingContextItemIn, int, string) {
	if len(itens) == 0 {
		return nil, http.StatusBadRequest, "items required"
	}
	if len(itens) > maxItensCobranca {
		return nil, http.StatusRequestEntityTooLarge, fmt.Sprintf("too many items (max %d)", maxItensCobranca)
	}
	out := make([]catalog.BillingContextItemIn, 0, len(itens))
	vistos := map[[2]uuid.UUID]bool{}
	for i, it := range itens {
		st, err := uuid.Parse(it.StationID)
		if err != nil {
			return nil, http.StatusBadRequest, fmt.Sprintf("items[%d].station_id invalid", i)
		}
		tp, err := uuid.Parse(it.TypeID)
		if err != nil {
			return nil, http.StatusBadRequest, fmt.Sprintf("items[%d].type_id invalid", i)
		}
		if vistos[[2]uuid.UUID{st, tp}] {
			return nil, http.StatusBadRequest, fmt.Sprintf("items[%d] duplicated (station_id, type_id)", i)
		}
		vistos[[2]uuid.UUID{st, tp}] = true
		if len(it.Days) == 0 {
			return nil, http.StatusBadRequest, fmt.Sprintf("items[%d].days required", i)
		}
		if len(it.Days) > maxDiasPorItem {
			return nil, http.StatusRequestEntityTooLarge, fmt.Sprintf("items[%d] has too many days (max %d)", i, maxDiasPorItem)
		}
		dias := slices.Clone(it.Days)
		for j, d := range dias {
			if t, err := time.Parse("2006-01-02", d); err != nil || t.Format("2006-01-02") != d {
				return nil, http.StatusBadRequest, fmt.Sprintf("items[%d].days[%d] invalid (use YYYY-MM-DD)", i, j)
			}
		}
		slices.Sort(dias)
		if len(slices.Compact(slices.Clone(dias))) != len(dias) {
			return nil, http.StatusBadRequest, fmt.Sprintf("items[%d].days duplicated", i)
		}
		out = append(out, catalog.BillingContextItemIn{StationID: st, TypeID: tp, Days: dias})
	}
	return out, 0, ""
}
