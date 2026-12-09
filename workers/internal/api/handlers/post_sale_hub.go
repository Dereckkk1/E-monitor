package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"radiocheck/internal/auth"
	"radiocheck/internal/postsale"
)

// PostSaleHubHandler é a porta do pós-venda do hub (spec do hub 2026-11-23 §5):
// o hub monta o documento unificado (rádio + OOH) e pede ao E-monitor o bloco
// de rádio e os CSVs do período. Só leitura — o POST do bloco leva os ajustes
// do rascunho do hub no corpo, mas não grava nada.
//
// Mora no grupo `/v1/internal/hub`, atrás do RequireHubKeyScoped: o cliente é
// o das claims que o middleware injeta, nunca um parâmetro da requisição.
type PostSaleHubHandler struct {
	svc postSaleHubService
	log *zap.Logger
}

type postSaleHubService interface {
	HubBlock(ctx context.Context, clientID uuid.UUID, in postsale.BlockInput) (*postsale.HubBlockResult, error)
	PeriodCSV(ctx context.Context, clientID, campaignID uuid.UUID, from, to time.Time, kind postsale.CSVKind) ([]byte, error)
}

func NewPostSaleHubHandler(svc *postsale.Service, log *zap.Logger) *PostSaleHubHandler {
	if log == nil {
		log = zap.NewNop()
	}
	return &PostSaleHubHandler{svc: svc, log: log}
}

type hubBlockRequest struct {
	CampaignID     string                `json:"campaign_id"`
	From           string                `json:"from"`
	To             string                `json:"to"`
	CheckingText   string                `json:"checking_text"`
	CheckingRows   []postsale.StationRow `json:"checking_rows"`
	CheckingEdited bool                  `json:"checking_edited"`
	KPIOverrides   postsale.KPIOverrides `json:"kpi_overrides"`
}

// Block POST /v1/internal/hub/post-sale/block
func (h *PostSaleHubHandler) Block(w http.ResponseWriter, r *http.Request) {
	clientID, ok := hubScopeClient(w, r)
	if !ok {
		return
	}
	var in hubBlockRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	// Estrito: um campo digitado errado (ex.: kpi_override) descartado em
	// silêncio viraria um documento de cliente sem o ajuste. Melhor um 400.
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if dec.More() {
		http.Error(w, "invalid body: trailing data", http.StatusBadRequest)
		return
	}
	campaignID, from, to, ok := parseHubPeriod(w, in.CampaignID, in.From, in.To)
	if !ok {
		return
	}
	res, err := h.svc.HubBlock(r.Context(), clientID, postsale.BlockInput{
		CampaignID:     campaignID,
		From:           from,
		To:             to,
		CheckingText:   in.CheckingText,
		CheckingRows:   in.CheckingRows,
		CheckingEdited: in.CheckingEdited,
		KPIOverrides:   in.KPIOverrides,
		// O .zip do documento do hub é montado e guardado pelo hub.
		HasBundle: false,
	})
	if err != nil {
		h.fail(w, err, "block", clientID, campaignID)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ConsolidatedCSV GET /v1/internal/hub/post-sale/consolidated.csv?campaign_id&from&to
func (h *PostSaleHubHandler) ConsolidatedCSV(w http.ResponseWriter, r *http.Request) {
	h.csv(w, r, postsale.CSVConsolidated, "relatorio-consolidado.csv")
}

// DetailedCSV GET /v1/internal/hub/post-sale/detailed.csv?campaign_id&from&to
func (h *PostSaleHubHandler) DetailedCSV(w http.ResponseWriter, r *http.Request) {
	h.csv(w, r, postsale.CSVDetailed, "relatorio-detalhado.csv")
}

func (h *PostSaleHubHandler) csv(w http.ResponseWriter, r *http.Request, kind postsale.CSVKind, name string) {
	clientID, ok := hubScopeClient(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	campaignID, from, to, ok := parseHubPeriod(w, q.Get("campaign_id"), q.Get("from"), q.Get("to"))
	if !ok {
		return
	}
	body, err := h.svc.PeriodCSV(r.Context(), clientID, campaignID, from, to, kind)
	if err != nil {
		h.fail(w, err, "csv", clientID, campaignID)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (h *PostSaleHubHandler) fail(w http.ResponseWriter, err error, op string, clientID, campaignID uuid.UUID) {
	if errors.Is(err, postsale.ErrNotFound) {
		http.Error(w, "not_found", http.StatusNotFound)
		return
	}
	if errors.Is(err, postsale.ErrPeriodOutOfRange) {
		http.Error(w, "period_out_of_range", http.StatusBadRequest)
		return
	}
	fields := []zap.Field{
		zap.String("op", op),
		zap.String("client_id", clientID.String()),
		zap.String("campaign_id", campaignID.String()),
		zap.Error(err),
	}
	if errors.Is(err, context.Canceled) {
		// O hub desistiu da requisição: não é falha do servidor.
		h.log.Warn("postsale hub: requisição cancelada", fields...)
	} else {
		h.log.Error("postsale hub: "+op, fields...)
	}
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// hubScopeClient é o cliente ÚNICO das claims do RequireHubKeyScoped. Sem
// claims (rota montada fora do grupo, por engano) é 403: falha fechada.
func hubScopeClient(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok || claims == nil || len(claims.ClientIDs) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return uuid.Nil, false
	}
	return claims.ClientIDs[0], true
}

// parseHubPeriod lê campanha + período como o pós-venda daqui lê o do bloco
// (time.Parse em UTC). Para o bloco isso é correto (o Insights e o
// daily_play_summary trabalham com a DATA); para os CSVs, PeriodCSV converte
// para a janela de São Paulo.
func parseHubPeriod(w http.ResponseWriter, campaign, fromS, toS string) (uuid.UUID, time.Time, time.Time, bool) {
	id, err := uuid.Parse(campaign)
	if err != nil {
		http.Error(w, "invalid campaign_id", http.StatusBadRequest)
		return uuid.Nil, time.Time{}, time.Time{}, false
	}
	from, err := time.Parse("2006-01-02", fromS)
	if err != nil {
		http.Error(w, "invalid from (use YYYY-MM-DD)", http.StatusBadRequest)
		return uuid.Nil, time.Time{}, time.Time{}, false
	}
	to, err := time.Parse("2006-01-02", toS)
	if err != nil {
		http.Error(w, "invalid to (use YYYY-MM-DD)", http.StatusBadRequest)
		return uuid.Nil, time.Time{}, time.Time{}, false
	}
	if to.Before(from) {
		http.Error(w, "to must be >= from", http.StatusBadRequest)
		return uuid.Nil, time.Time{}, time.Time{}, false
	}
	return id, from, to, true
}
