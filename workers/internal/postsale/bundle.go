package postsale

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"radiocheck/internal/catalog"
	"radiocheck/internal/reportcsv"
)

// zipInput são os 4 arquivos que o cliente baixa por campanha.
type zipInput struct {
	MapPNG          []byte
	InsightsPNG     []byte
	ConsolidatedCSV []byte
	DetailedCSV     []byte
	CampaignSlug    string
}

// buildZip monta o pacote em memória.
//
// Os arquivos ficam numa pasta com o nome da campanha para que baixar dois
// pós-vendas não misture arquivos soltos na pasta de downloads.
func buildZip(in zipInput) ([]byte, error) {
	missing := ""
	switch {
	case len(in.MapPNG) == 0:
		missing = "o mapa ao vivo"
	case len(in.InsightsPNG) == 0:
		missing = "os indicadores"
	case len(in.ConsolidatedCSV) == 0:
		missing = "o relatório consolidado"
	case len(in.DetailedCSV) == 0:
		missing = "o relatório detalhado"
	}
	if missing != "" {
		return nil, fmt.Errorf("postsale: bundle incompleto, faltou %s", missing)
	}

	dir := in.CampaignSlug
	if dir == "" {
		dir = "campanha"
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := []struct {
		name string
		data []byte
	}{
		{dir + "/mapa-ao-vivo.png", in.MapPNG},
		{dir + "/indicadores.png", in.InsightsPNG},
		{dir + "/relatorio-consolidado.csv", in.ConsolidatedCSV},
		{dir + "/relatorio-detalhado.csv", in.DetailedCSV},
	}
	for _, f := range files {
		w, err := zw.Create(f.name)
		if err != nil {
			return nil, fmt.Errorf("postsale: zip create %s: %w", f.name, err)
		}
		if _, err := w.Write(f.data); err != nil {
			return nil, fmt.Errorf("postsale: zip write %s: %w", f.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("postsale: zip close: %w", err)
	}
	return buf.Bytes(), nil
}

var slugRE = regexp.MustCompile(`[^a-z0-9]+`)

// slug normaliza o nome da campanha pra virar nome de pasta dentro do zip.
func slug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = slugRE.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 60 {
		s = strings.Trim(s[:60], "-")
	}
	if s == "" {
		return "campanha"
	}
	return s
}

// assetKey monta a chave S3. Prefixo próprio (post-sale/) pra não misturar com
// evidência, que tem política de tiering e retenção diferentes.
func assetKey(reportID, campaignID uuid.UUID, name string) string {
	return fmt.Sprintf("post-sale/%s/%s/%s", reportID, campaignID, name)
}

// buildCSVs gera os dois CSVs do período do bloco, com a MESMA formatação do
// botão "Relatórios" — é o pacote reportcsv que garante isso.
//
// `b.From`/`b.To` vêm de colunas DATE e chegam como meia-noite UTC; a janela dos
// CSVs é o DIA CIVIL de São Paulo (saoPauloWindow), a mesma dos KPIs e da porta
// do hub (PeriodCSV). Corrigido em 2026-11-23 (F-129): antes passava as datas
// cruas como instantes e perdia o último dia inteiro. Só vale para publicações
// novas — o .zip já gravado no S3 não é refeito.
func (s *Service) buildCSVs(ctx context.Context, b BlockRow) (consolidated, detailed []byte, err error) {
	start, end := saoPauloWindow(b.From, b.To)
	consolidated, err = s.consolidatedCSV(ctx, b.CampaignID, start, end)
	if err != nil {
		return nil, nil, err
	}
	detailed, err = s.detailedCSV(ctx, b.CampaignID, start, end)
	if err != nil {
		return nil, nil, err
	}
	return consolidated, detailed, nil
}

// consolidatedCSV é o CSV por material × emissora entre dois INSTANTES.
func (s *Service) consolidatedCSV(ctx context.Context, campaignID uuid.UUID, from, to time.Time) ([]byte, error) {
	f := catalog.AggregateFilter{CampaignIDs: []uuid.UUID{campaignID}, StartDate: &from, EndDate: &to}
	rows, err := s.detections.AggregateByMaterialStation(ctx, f)
	if err != nil {
		return nil, fmt.Errorf("postsale: agregado consolidado: %w", err)
	}
	suffix, err := s.repo.TargetSuffix(ctx, campaignID)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := reportcsv.WriteConsolidated(&buf, rows, suffix); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// detailedCSV é o CSV tocada a tocada entre dois INSTANTES.
func (s *Service) detailedCSV(ctx context.Context, campaignID uuid.UUID, from, to time.Time) ([]byte, error) {
	pf := catalog.ListPagedFilter{
		CampaignIDs: []uuid.UUID{campaignID},
		StartDate:   &from,
		EndDate:     &to,
	}
	var buf bytes.Buffer
	err := reportcsv.WriteDetailed(&buf, func(cb func(catalog.DetectionEnriched) error) error {
		return s.detections.IterateForExport(ctx, pf, cb)
	})
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
