package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"radiocheck/internal/catalog"
)

// HubFailuresRepo é o recorte do catalog.CampaignFailures que a rota usa
// (interface para o teste montar o handler sem banco).
type HubFailuresRepo interface {
	ByMonth(ctx context.Context, id uuid.UUID) (*catalog.MonthlyResult, error)
}

// HubFailuresHandler serve GET /v1/internal/hub/campaigns/{campaignID}/failures-by-month
// (spec do hub 2026-12-14-cs-falhas-emonitor-design §5): as falhas e as
// bonificações por mês, com a compensação cronológica, para a pauta do CS do
// hub. Só leitura.
//
// Mora no grupo /hub, atrás do RequireHubKeyScoped: o cliente é o das claims
// (um só), nunca um parâmetro. Campanha de outro cliente responde 404, igual a
// inexistente (anti-oráculo, como o /campaigns/{id}).
type HubFailuresHandler struct {
	Repo HubFailuresRepo
	// Portal: a origem do portal (NOTIFICATIONS_BASE_URL), a mesma que o MCP
	// usa nos links de tela. Vazio = `links.screen` sai null.
	Portal string
	Log    *zap.Logger
}

// ByMonth GET /v1/internal/hub/campaigns/{campaignID}/failures-by-month
func (h *HubFailuresHandler) ByMonth(w http.ResponseWriter, r *http.Request) {
	clientID, ok := hubScopeClient(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "campaignID"))
	if err != nil {
		http.Error(w, "invalid campaignID", http.StatusBadRequest)
		return
	}
	if h.Repo == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	res, err := h.Repo.ByMonth(r.Context(), id)
	if err != nil {
		if errors.Is(err, catalog.ErrCampaignNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if h.Log != nil {
			fields := []zap.Field{
				zap.String("op", "failures_by_month"),
				zap.String("campaign_id", id.String()),
				zap.String("client_id", clientID.String()),
				zap.Error(err),
			}
			if errors.Is(err, context.Canceled) {
				// O hub desistiu da requisição: não é falha do servidor.
				h.Log.Warn("hub failures: requisição cancelada", fields...)
			} else {
				h.Log.Error("hub failures: failures_by_month", fields...)
			}
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if res.Campaign.ClientID != clientID {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	// Cancelada: a tela de falhas por emissora (Get) responde 404 para ela, então
	// o link levaria a lugar nenhum — fica null.
	if h.Portal != "" && res.Campaign.State != "cancelled" {
		u := strings.TrimRight(h.Portal, "/") + "/admin/station-failures?campaign=" + id.String() + "&view=by_campaign"
		res.Links.Screen = &u
	}
	writeJSON(w, http.StatusOK, res)
}
