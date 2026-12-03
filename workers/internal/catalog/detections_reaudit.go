package catalog

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// ReauditFilter escopa a listagem de ListApprovedWithEvidence (ponteiro nil = sem
// aquele filtro). Limit=0 → sem limite (evite sem escopo).
type ReauditFilter struct {
	CampaignID *uuid.UUID
	MaterialID *uuid.UUID
	StationID  *uuid.UUID
	Since      *time.Time
	Until      *time.Time
	Limit      int
}

// ReauditDetection é uma detecção candidata a re-arbitragem por cobertura: está
// no conjunto aprovado, foi detectada automaticamente e tem o clipe salvo.
type ReauditDetection struct {
	ID           uuid.UUID
	DetectedAt   time.Time
	StationID    uuid.UUID
	CommercialID uuid.UUID
	ShortID      int32
	EvidenceKey  string
}

// ListApprovedWithEvidence lista as detecções APROVADAS (ApprovedDetectionsFilter),
// automáticas e com evidence_key — a matéria-prima do cmd/redisambiguate-coverage,
// que baixa o clipe e refaz a arbitragem por cobertura (§18.2.2 v2).
//
// Veiculação lançada à mão fica de fora de propósito: quem a lançou escolheu o
// material ouvindo o áudio, e a máquina não tem por que rever isso. Só materials
// (o JOIN): commercial legado não tem irmãos pra arbitrar. Ordem cronológica.
// Read-only.
func (d *Detections) ListApprovedWithEvidence(ctx context.Context, f ReauditFilter) ([]ReauditDetection, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT d.id, d.detected_at, d.station_id, d.commercial_id, m.short_id, d.evidence_key
		FROM detections d
		JOIN materials m ON m.id = d.commercial_id
		WHERE d.evidence_key IS NOT NULL AND d.evidence_key <> ''
		  AND d.manual_at IS NULL
		  AND `+ApprovedDetectionsFilter+`
		  AND ($1::uuid IS NULL OR d.campaign_id = $1)
		  AND ($2::uuid IS NULL OR d.commercial_id = $2)
		  AND ($3::uuid IS NULL OR d.station_id = $3)
		  AND ($4::timestamptz IS NULL OR d.detected_at >= $4)
		  AND ($5::timestamptz IS NULL OR d.detected_at <= $5)
		ORDER BY d.detected_at ASC, d.id ASC
		LIMIT CASE WHEN $6::bigint > 0 THEN $6::bigint ELSE NULL END
	`, f.CampaignID, f.MaterialID, f.StationID, f.Since, f.Until, int64(f.Limit))
	if err != nil {
		return nil, fmt.Errorf("catalog: list approved with evidence: %w", err)
	}
	defer rows.Close()

	var out []ReauditDetection
	for rows.Next() {
		var r ReauditDetection
		if err := rows.Scan(&r.ID, &r.DetectedAt, &r.StationID, &r.CommercialID, &r.ShortID, &r.EvidenceKey); err != nil {
			return nil, fmt.Errorf("catalog: scan approved with evidence: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
