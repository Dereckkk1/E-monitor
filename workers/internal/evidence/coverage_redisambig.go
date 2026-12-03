package evidence

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"

	"radiocheck/internal/audit"
)

// Reparo histórico da arbitragem por cobertura (§18.2.2 v2) — usado pelo CLI
// cmd/redisambiguate-coverage. Reprocessa uma detecção JÁ gravada a partir do
// clipe de evidência salvo, com a mesma decisão e os mesmos guards do pass-path
// vivo (evaluateByCoverage + reattributeByCoverage): co-fire, projeção
// sincronizada, célula-dia refechada. Nunca um UPDATE cru.
//
// Existe por causa do incidente 2026-12-03: enquanto um gêmeo aposentado travava
// a arbitragem, tocadas de 15s ficaram gravadas como 30s (ou em dobro). Depois
// do fix, as tocadas novas saem certas; as já gravadas precisam deste repasse.

// Ações de CoveragePreview.Action.
const (
	CoverageKeep             = "keep"              // o corte atribuído já é o que o clipe cobre
	CoverageReattribute      = "reattribute"       // re-aponta a row pro corte vencedor (ele não tem row contando)
	CoverageRetractDuplicate = "retract_duplicate" // o vencedor já conta a tocada: esta row é duplicata
	CoverageRestoreWinner    = "restore_winner"    // o vencedor estava retratado com evidência: restaura e retrata esta
	CoverageUnresolvable     = "unresolvable"      // o vencedor não resolve pra campanha viva: fica como está
)

// CoveragePreview é o que a arbitragem faria com uma detecção, sem escrever.
type CoveragePreview struct {
	Action         string
	SelfShortID    int32
	SelfCoverage   float64
	WinnerShortID  int32 // 0 quando Action == keep
	WinnerCoverage float64
}

// PreviewCoverageDecision audita o clipe contra o corte atribuído e os irmãos
// elegíveis e devolve a decisão, SEM aplicar. Erro só em falha de infraestrutura
// na auditoria do próprio corte (sem ela não há cobertura de referência).
func (s *Service) PreviewCoverageDecision(
	ctx context.Context,
	detectionID uuid.UUID,
	detectedAt time.Time,
	stationID, attributedID uuid.UUID,
	pcm []float32,
) (CoveragePreview, error) {
	res, err := s.auditor.AuditEvidence(ctx, attributedID, pcm)
	if err != nil {
		return CoveragePreview{}, fmt.Errorf("audit do corte atribuído: %w", err)
	}
	verdict, ok := s.evaluateByCoverage(ctx, detectionID, detectedAt, stationID, attributedID, res.Coverage, pcm)
	if !ok {
		return CoveragePreview{Action: CoverageKeep, SelfCoverage: res.Coverage}, nil
	}
	p := CoveragePreview{
		SelfShortID:    verdict.Self.ShortID,
		SelfCoverage:   res.Coverage,
		WinnerShortID:  verdict.Winner.ShortID,
		WinnerCoverage: verdict.Winner.Coverage,
	}
	switch verdict.Action {
	case cofireRetractSelf:
		p.Action = CoverageRetractDuplicate
	case cofireRestoreThenRetractSelf:
		p.Action = CoverageRestoreWinner
	default:
		// cofireReattribute só se concretiza se o vencedor resolve pra uma
		// campanha viva nesta emissora/data (mesma checagem do caminho que aplica).
		if _, _, rerr := resolveAttribution(ctx, s.db, verdict.Winner.ShortID, stationID, detectedAt); rerr != nil {
			p.Action = CoverageUnresolvable
		} else {
			p.Action = CoverageReattribute
		}
	}
	return p, nil
}

// RedisambiguateByCoverage decide (como o preview) e APLICA pelo mesmo caminho do
// pass-path vivo. Devolve o preview da decisão e se algo foi de fato escrito.
func (s *Service) RedisambiguateByCoverage(
	ctx context.Context,
	detectionID uuid.UUID,
	detectedAt time.Time,
	stationID, attributedID uuid.UUID,
	pcm []float32,
) (CoveragePreview, bool, error) {
	p, err := s.PreviewCoverageDecision(ctx, detectionID, detectedAt, stationID, attributedID, pcm)
	if err != nil || p.Action == CoverageKeep || p.Action == CoverageUnresolvable {
		return p, false, err
	}
	changed := s.reattributeByCoverage(ctx, detectionID, detectedAt, stationID, attributedID, p.SelfCoverage, pcm)
	return p, changed, nil
}

// LoadEvidencePCM baixa o clipe de evidência salvo (m4a) e decodifica pro PCM
// pelo MESMO decoder do audit vivo — sem loudnorm, pra cobertura sair comparável
// à que o §9.9 mediu na hora da tocada. O clipe é gravado com +faststart
// (encodeToM4A), então o ffmpeg consegue lê-lo de um pipe.
func (s *Service) LoadEvidencePCM(ctx context.Context, key string) ([]float32, error) {
	if s.store == nil {
		return nil, errors.New("evidence: storage não configurado")
	}
	rc, _, _, err := s.store.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("evidence: ler clipe %s: %w", key, err)
	}
	pcm, err := audit.DecodeM4AToPCM(data)
	if err != nil {
		return nil, fmt.Errorf("evidence: decodificar clipe %s: %w", key, err)
	}
	if len(pcm) == 0 {
		return nil, fmt.Errorf("evidence: clipe %s decodificou vazio", key)
	}
	return pcm, nil
}
