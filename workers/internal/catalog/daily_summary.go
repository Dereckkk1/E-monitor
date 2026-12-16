package catalog

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DailySummaryRow is one row from the daily_play_summary view.
// Migration 0019: one row per (campaign, TYPE, station, day) — not per material.
// The 6 metric counts:
//   - expected: programmed plays (gray) — sum of rules' plays_per_day or override
//   - in_slot:  actual plays inside time slot (green)
//   - deficit:  max(0, expected - in_slot) (red, "still owed") — migration 0065:
//     out_slot NÃO abate o contrato (spec 2026-08-14 D3). Tocada fora da faixa
//     contratada não fecha a obrigação.
//   - bonus:    contagem da categoria 'bonus' (blue) — migration 0065: o
//     categorizador é a fonte única (in_slot <= expected por construção, então
//     o antigo max(0, in_slot - expected) era sempre 0).
//   - out_slot: plays in-date but out-of-slot (yellow)
//   - out_date: plays out of campaign date range (purple)
//
// E, desde a Sugestão #44 (migration 0078), hub_status: a situação da falha que
// o hub mandou para a célula-dia — só em célula com déficit (F5); null nas outras.
type DailySummaryRow struct {
	CampaignID uuid.UUID     `json:"campaign_id"`
	TypeID     uuid.UUID     `json:"type_id"`
	StationID  uuid.UUID     `json:"station_id"`
	ForDate    time.Time     `json:"for_date"`
	Expected   int32         `json:"expected"`
	InSlot     int32         `json:"in_slot"`
	Deficit    int32         `json:"deficit"`
	Bonus      int32         `json:"bonus"`
	OutSlot    int32         `json:"out_slot"`
	OutDate    int32         `json:"out_date"`
	HubStatus  *HubDayStatus `json:"hub_status"`
}

// HubDayStatus é a linha de hub_failure_status de uma célula-dia, no formato que
// a tela lê (frontend/src/utils/hubFailureStatus.js). Spec do hub
// 2026-12-16-cs-situacao-falhas-emonitor-design.md §4.3.
type HubDayStatus struct {
	Situation  string    `json:"situation"`
	Failures   int32     `json:"failures"`
	Paid       int32     `json:"paid"`
	PaidOn     []string  `json:"paid_on"` // AAAA-MM-DD, em ordem; nunca null
	Remainder  *string   `json:"remainder"`
	SnapshotAt time.Time `json:"snapshot_at"` // o "atualizado em" da tela (UTC)
}

type DailySummaryRepo struct {
	pool *pgxpool.Pool
}

func NewDailySummary(pool *pgxpool.Pool) *DailySummaryRepo {
	return &DailySummaryRepo{pool: pool}
}

// ListByCampaign returns the daily summary rows for the given campaign
// where for_date is between `from` and `to` inclusive.
//
// The underlying view is defined in migration 0018. As of migration 0052,
// reads go through daily_play_summary_for(from, to, campaigns) — a
// parametrized function semantically byte-identical to the view but with
// filter pushdown (partition pruning) instead of scanning the full live
// distribution_rules + distribution_overrides + detections history on every
// call. See follow-up F-84.
//
// A situação vinda do hub entra por LEFT JOIN com `dps.deficit > 0` NO `ON`: a
// célula sem déficit nunca recebe situação (F5 — se a CS lançou a manual e a falha
// sumiu, o (i) some junto), e a regra fica provada aqui, não só na tela.
func (ds *DailySummaryRepo) ListByCampaign(ctx context.Context,
	campaignID uuid.UUID, from, to time.Time) ([]DailySummaryRow, error) {

	// Congelamento na data de cancelamento (política "manter e marcar"): para
	// campanhas canceladas, dias após cancelled_at não geram mais programado/
	// déficit — a obrigação acabou no cancelamento. Campanhas não-canceladas
	// (cancelled_at NULL) e canceladas legadas sem timestamp passam intactas.
	rows, err := ds.pool.Query(ctx, `
		SELECT dps.campaign_id, dps.type_id, dps.station_id, dps.for_date,
		       dps.expected, dps.in_slot, dps.deficit, dps.bonus, dps.out_slot, dps.out_date,
		       hfs.situation, hfs.failures, hfs.paid, hfs.paid_on, hfs.remainder, hfs.snapshot_at
		FROM daily_play_summary_for($2::date, $3::date, ARRAY[$1]::uuid[]) dps
		JOIN campaigns c ON c.id = dps.campaign_id
		LEFT JOIN hub_failure_status hfs
		       ON hfs.campaign_id = dps.campaign_id
		      AND hfs.station_id  = dps.station_id
		      AND hfs.type_id     = dps.type_id
		      AND hfs.day         = dps.for_date
		      AND dps.deficit > 0
		WHERE `+cancelFreezeClause+`
		ORDER BY dps.station_id, dps.type_id, dps.for_date`,
		campaignID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DailySummaryRow
	for rows.Next() {
		var (
			r               DailySummaryRow
			situacao, resto *string
			falhas, pagas   *int32
			pagoEm          []time.Time
			em              *time.Time
		)
		if err := rows.Scan(&r.CampaignID, &r.TypeID, &r.StationID, &r.ForDate,
			&r.Expected, &r.InSlot, &r.Deficit, &r.Bonus,
			&r.OutSlot, &r.OutDate,
			&situacao, &falhas, &pagas, &pagoEm, &resto, &em); err != nil {
			return nil, err
		}
		if situacao != nil && falhas != nil && pagas != nil && em != nil {
			datas := make([]string, 0, len(pagoEm))
			for _, d := range pagoEm {
				datas = append(datas, d.Format(time.DateOnly))
			}
			r.HubStatus = &HubDayStatus{
				Situation: *situacao, Failures: *falhas, Paid: *pagas,
				PaidOn: datas, Remainder: resto, SnapshotAt: em.UTC(),
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
