package catalog

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// HubFailureStatusRepo guarda a fotografia da situação das falhas que o hub manda
// (tabela hub_failure_status, migration 0078) — Sugestão #44, spec do hub
// 2026-12-16-cs-situacao-falhas-emonitor-design.md §4.1–§4.2. A leitura mora em
// DailySummaryRepo.ListByCampaign (daily_summary.go).
type HubFailureStatusRepo struct {
	pool *pgxpool.Pool
}

func NewHubFailureStatus(pool *pgxpool.Pool) *HubFailureStatusRepo {
	return &HubFailureStatusRepo{pool: pool}
}

// ReplaceOutcome diz o que o Replace fez. Os três "não troquei" viram 200
// `ignorado` no receptor, com o valor como motivo.
type ReplaceOutcome string

const (
	ReplaceApplied        ReplaceOutcome = "substituido"
	ReplaceOlder          ReplaceOutcome = "mais-velho"
	ReplaceNoCampaign     ReplaceOutcome = "campanha-inexistente"
	ReplaceClientNoBridge ReplaceOutcome = "cliente-sem-ponte"
)

// Replace troca a fotografia INTEIRA da campanha numa transação (F3): apaga as
// linhas dela e grava as novas. Days vazio só apaga.
//
//   - Campanha que não existe aqui → ReplaceNoCampaign. Cliente da campanha sem
//     `clients.hub_id` → ReplaceClientNoBridge: o hub só conhece campanha de
//     cliente com ponte, e o contrato não traz o cliente — "campanha de outro
//     cliente" (§4.2) se confere por aí.
//   - snapshot_at ANTERIOR ao da marca d'água da campanha (hub_failure_snapshots)
//     → ReplaceOlder, nada muda: um reenvio atrasado do outbox não desfaz a busca
//     mais nova. Igual ou mais novo troca (repetir a mesma fotografia é
//     idempotente) e move a marca. A marca é uma linha própria, não o
//     max(snapshot_at) das linhas: a fotografia vazia apaga as linhas e a marca
//     fica.
//   - Duas trocas da mesma campanha não se cruzam: advisory lock da transação,
//     tomado ANTES de ler a marca (sem ele, duas leem a mesma marca e a que fecha
//     por último vence, mais velha ou não).
//   - failures/paid vão como int ao COPY: o pgx recusa o que não cabe em int4 e a
//     transação volta inteira (int32() truncava calado: 2^32+1 gravava 1).
func (r *HubFailureStatusRepo) Replace(ctx context.Context, s *HubFailureSnapshot) (ReplaceOutcome, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // depois do Commit é no-op

	var comPonte bool
	err = tx.QueryRow(ctx, `
		SELECT cl.hub_id IS NOT NULL
		  FROM campaigns c JOIN clients cl ON cl.id = c.client_id
		 WHERE c.id = $1`, s.CampaignID).Scan(&comPonte)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReplaceNoCampaign, nil
	}
	if err != nil {
		return "", err
	}
	if !comPonte {
		return ReplaceClientNoBridge, nil
	}

	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended('hub_failure_status:' || ($1::uuid)::text, 0))`,
		s.CampaignID); err != nil {
		return "", err
	}

	var marca time.Time
	err = tx.QueryRow(ctx,
		`SELECT snapshot_at FROM hub_failure_snapshots WHERE campaign_id = $1`,
		s.CampaignID).Scan(&marca)
	switch {
	case errors.Is(err, pgx.ErrNoRows): // primeira fotografia da campanha
	case err != nil:
		return "", err
	case s.SnapshotAt.Before(marca):
		return ReplaceOlder, nil
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO hub_failure_snapshots (campaign_id, snapshot_at, computed_until, days)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (campaign_id) DO UPDATE
		   SET snapshot_at = EXCLUDED.snapshot_at,
		       computed_until = EXCLUDED.computed_until,
		       days = EXCLUDED.days`,
		s.CampaignID, s.SnapshotAt, s.ComputedUntil, len(s.Days)); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM hub_failure_status WHERE campaign_id = $1`, s.CampaignID); err != nil {
		return "", err
	}
	if len(s.Days) > 0 {
		linhas := make([][]any, 0, len(s.Days))
		for _, d := range s.Days {
			linhas = append(linhas, []any{
				s.CampaignID, d.StationID, d.TypeID, d.Day, d.Situation,
				d.Failures, d.Paid, d.PaidOn, d.Remainder,
				s.SnapshotAt, s.ComputedUntil,
			})
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"hub_failure_status"},
			[]string{"campaign_id", "station_id", "type_id", "day", "situation",
				"failures", "paid", "paid_on", "remainder", "snapshot_at", "computed_until"},
			pgx.CopyFromRows(linhas)); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return ReplaceApplied, nil
}
