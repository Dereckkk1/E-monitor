package postsale

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"radiocheck/internal/reportcsv"
)

// Porta do hub (spec do hub 2026-11-23 §5): o pós-venda unificado do hub
// pede ao E-monitor o bloco de rádio e os CSVs do período. Nada aqui é fórmula
// nova — HubBlock é o buildBlock, PeriodCSV são os geradores do .zip daqui.

// CSVKind escolhe qual dos dois relatórios do .zip a porta devolve.
type CSVKind int

const (
	CSVConsolidated CSVKind = iota
	CSVDetailed
)

// StationPoint é uma emissora do bloco com a coordenada, para o mapa do hub.
// Lat/Lng nil = sem geocodificação: a emissora fica fora do mapa, nunca em
// (0,0) — um ponto no Atlântico é pior que um ponto a menos.
type StationPoint struct {
	StationID uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	City      *string   `json:"city"`
	State     *string   `json:"uf"`
	Lat       *float64  `json:"lat"`
	Lng       *float64  `json:"lng"`
	LogoURL   *string   `json:"logo_url"`
}

// ErrPeriodOutOfRange: o período pedido sai das datas da própria campanha.
var ErrPeriodOutOfRange = errors.New("postsale: período fora da campanha")

// HubBlockResult é a resposta de POST /v1/internal/hub/post-sale/block.
type HubBlockResult struct {
	// Block é exatamente o que o pós-venda daqui congelaria, com os ajustes do
	// rascunho do hub aplicados.
	Block *CampaignBlock `json:"block"`
	// System são os KPIs SEM ajuste — o "sistema: X" do editor.
	System BlockKPIs `json:"system"`
	// Stations são as emissoras do período (o mesmo universo do Checking, por
	// construção: saem dos ids do StationRows do bloco).
	Stations []StationPoint `json:"stations"`
}

// HubBlock monta o bloco de rádio para o hub.
//
// O cliente vem das claims que o RequireHubKeyScoped injetou. Campanha de
// outro cliente é ErrNotFound — e não erro genérico — para a rota responder
// 404 e não virar oráculo do que existe em outro tenant. Período fora das
// datas da campanha é ErrPeriodOutOfRange.
func (s *Service) HubBlock(ctx context.Context, clientID uuid.UUID, in BlockInput) (*HubBlockResult, error) {
	if _, err := s.campaignOfClient(ctx, clientID, in.CampaignID, in.From, in.To); err != nil {
		return nil, err
	}
	block, system, ids, err := s.buildBlockWithSystem(ctx, clientID, in)
	if err != nil {
		return nil, err
	}
	pts, err := s.repo.StationPoints(ctx, ids)
	if err != nil {
		return nil, err
	}
	return &HubBlockResult{Block: block, System: system, Stations: pts}, nil
}

// PeriodCSV devolve um dos dois CSVs do período, com a janela no dia civil de
// São Paulo (ver saoPauloWindow).
func (s *Service) PeriodCSV(ctx context.Context, clientID, campaignID uuid.UUID, from, to time.Time, kind CSVKind) ([]byte, error) {
	if _, err := s.campaignOfClient(ctx, clientID, campaignID, from, to); err != nil {
		return nil, err
	}
	start, end := saoPauloWindow(from, to)
	switch kind {
	case CSVConsolidated:
		return s.consolidatedCSV(ctx, campaignID, start, end)
	case CSVDetailed:
		return s.detailedCSV(ctx, campaignID, start, end)
	default:
		return nil, fmt.Errorf("postsale: CSVKind %d desconhecido", kind)
	}
}

// campaignOfClient valida que a campanha é do cliente (senão ErrNotFound) e que
// o período cabe nas datas dela (senão ErrPeriodOutOfRange); devolve a meta.
// A comparação é por data de calendário.
func (s *Service) campaignOfClient(ctx context.Context, clientID, campaignID uuid.UUID, from, to time.Time) (*CampaignMeta, error) {
	meta, err := s.repo.CampaignBrief(ctx, campaignID)
	if err != nil {
		return nil, err // ErrNotFound atravessa
	}
	if meta.ClientID != clientID {
		return nil, ErrNotFound
	}
	if dayKey(from) < dayKey(meta.StartDate) || dayKey(to) > dayKey(meta.EndDate) {
		return nil, ErrPeriodOutOfRange
	}
	return meta, nil
}

// dayKey reduz um instante à data de calendário (YYYYMMDD) no próprio fuso dele.
func dayKey(t time.Time) int {
	return t.Year()*10000 + int(t.Month())*100 + t.Day()
}

// saoPauloWindow transforma duas datas de calendário na janela de INSTANTES
// que o SQL dos relatórios compara (`detected_at >= início AND <= fim`):
// do primeiro instante do dia `from` ao último microssegundo do dia `to`, os
// dois em São Paulo. Microssegundo porque é a precisão do timestamptz — um
// nanossegundo a menos seria truncado para o mesmo instante.
// Lê ano/mês/dia de from e to no fuso do PRÓPRIO argumento (não converte).
func saoPauloWindow(from, to time.Time) (start, end time.Time) {
	loc := reportcsv.SaoPaulo()
	start = time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc)
	end = time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, loc).
		AddDate(0, 0, 1).Add(-time.Microsecond)
	return start, end
}
