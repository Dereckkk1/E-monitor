package handlers

import (
	"net/http"
	"time"

	"go.uber.org/zap"

	"radiocheck/internal/catalog"
)

// Situação das falhas, lado RECEPTOR — Sugestão #44, spec do hub
// docs/superpowers/specs/2026-12-16-cs-situacao-falhas-emonitor-design.md §4.2.
//
// O hub manda a FOTOGRAFIA inteira da situação das falhas de UMA campanha depois
// de cada busca e de cada marcação da CS (F3: o hub manda, o E-monitor guarda).
// Aqui só se confere o contrato (catalog.ParseHubFailureSnapshot) e se troca a
// fotografia (catalog.HubFailureStatusRepo.Replace); a grade de /detections e a
// janela do dia leem dela pelo daily-summary. Nada volta ao hub: o `h.hub` só
// confere a chave.

const acaoSubstituido = "substituido"

// trocarSituacaoFalhas atende o `failure_status.replace`.
//
//  1. Corpo fora do contrato → 400: é defeito de quem mandou, retentar não cura.
//     O motivo vai ao log, nunca à resposta (o hub grava só o status). Inclui
//     failures acima de catalog.MaxFalhasPorDia e snapshot_at mais de
//     catalog.ToleranciaRelogioHub à frente do relógio daqui (h.agora).
//  2. Campanha inexistente, cliente sem ponte ou fotografia mais velha → 200
//     `ignorado` com o motivo: é estado normal, e 4xx/5xx faria o outbox tentar
//     oito vezes e enterrar na DLQ.
//  3. Senão → 200 `substituido`.
func (h *HubSyncHandler) trocarSituacaoFalhas(w http.ResponseWriter, r *http.Request, env syncEnvelope) {
	agora := time.Now()
	if h.agora != nil {
		agora = h.agora()
	}
	foto, err := catalog.ParseHubFailureSnapshot(env.Data, agora)
	if err != nil {
		zap.L().Warn("hub: failure_status.replace fora do contrato",
			zap.String("event_id", env.EventID), zap.Error(err))
		http.Error(w, "invalid_failure_status", http.StatusBadRequest)
		return
	}
	res, err := catalog.NewHubFailureStatus(h.db).Replace(r.Context(), foto)
	if err != nil {
		zap.L().Error("hub: failure_status.replace não gravou",
			zap.String("campaign_id", foto.CampaignID.String()), zap.Error(err))
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if res != catalog.ReplaceApplied {
		zap.L().Warn("hub: failure_status.replace ignorado",
			zap.String("campaign_id", foto.CampaignID.String()), zap.String("motivo", string(res)))
		h.respondeUsuario(w, nil, acaoIgnorado, string(res), 0)
		return
	}
	h.respondeUsuario(w, nil, acaoSubstituido, "", 0)
}
