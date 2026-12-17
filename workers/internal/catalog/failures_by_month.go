package catalog

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ─── A resposta da rota /hub/campaigns/{campaignID}/failures-by-month ───

type MonthlyCampaign struct {
	ID        uuid.UUID `json:"id"`
	ClientID  uuid.UUID `json:"-"` // o handler confere o escopo por ele; não sai
	Name      string    `json:"name"`
	StartDate string    `json:"start_date"`
	EndDate   string    `json:"end_date"`
	State     string    `json:"state"` // active | ended | cancelled; "programada" entra em "active" (contrato de 3 estados)
	HubCode   *string   `json:"hub_code"`
}

type MonthlyStationInfo struct {
	ID    uuid.UUID `json:"id"`
	Name  string    `json:"name"`
	Dial  string    `json:"dial"`
	City  string    `json:"city"`
	State string    `json:"state"`
}

type MonthlyTypeInfo struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

type MonthlyTypeRow struct {
	Type              MonthlyTypeInfo `json:"type"`
	Expected          int             `json:"expected"`
	InSlot            int             `json:"in_slot"`
	Failures          int             `json:"failures"`
	FailuresAbsent    int             `json:"failures_absent"`
	FailuresOffSlot   int             `json:"failures_off_slot"`
	Compensated       int             `json:"compensated"`
	Pending           int             `json:"pending"`
	LastCompensatedOn *string         `json:"last_compensated_on"`
	FailureDays       []string        `json:"failure_days"`
	BonusGift         int             `json:"bonus_gift"`
	// Days: os dias deste mês com falha ou bônus (spec do hub 2026-12-15 §4.1);
	// sempre array, nunca null.
	Days []FailureDay `json:"days"`
}

type MonthlyStation struct {
	Station MonthlyStationInfo `json:"station"`
	Types   []MonthlyTypeRow   `json:"types"`
}

type MonthlyMonth struct {
	Month    string           `json:"month"`
	Stations []MonthlyStation `json:"stations"`
}

type MonthlyLinks struct {
	Screen *string `json:"screen"`
}

type MonthlyResult struct {
	Campaign      MonthlyCampaign `json:"campaign"`
	ComputedUntil string          `json:"computed_until"`
	Months        []MonthlyMonth  `json:"months"`
	Links         MonthlyLinks    `json:"links"`
}

// ByMonth devolve as falhas e as bonificações da campanha por mês × emissora ×
// tipo, com a compensação cronológica (CompensateByMonth). Só dias encerrados
// (for_date < hoje em São Paulo, lido uma vez na consulta). Campanha cancelada
// RESPONDE, com State "cancelled", e congela no dia do cancelamento, inclusive
// (cancelFreezeClause): a view não para sozinha depois de cancelled_at.
// Inexistente: ErrCampaignNotFound.
//
// Lê a VIEW (não a daily_play_summary_for), como o Get. O custo dessa leitura
// precisa ser medido em produção antes de ligar o job diário do hub.
func (r *CampaignFailures) ByMonth(ctx context.Context, id uuid.UUID) (*MonthlyResult, error) {
	var c MonthlyCampaign
	var start, end, computedUntil, today time.Time
	var status string
	err := r.pool.QueryRow(ctx, `
SELECT c.id, c.client_id, c.name, c.start_date, c.end_date, c.status, c.hub_code,
       CASE WHEN c.status = 'cancelada' AND c.cancelled_at IS NOT NULL
            THEN LEAST((now() AT TIME ZONE 'America/Sao_Paulo')::date - 1,
                       (c.cancelled_at AT TIME ZONE 'America/Sao_Paulo')::date)
            ELSE (now() AT TIME ZONE 'America/Sao_Paulo')::date - 1 END AS computed_until,
       (now() AT TIME ZONE 'America/Sao_Paulo')::date       AS today
FROM campaigns c
WHERE c.id = $1`, id).Scan(&c.ID, &c.ClientID, &c.Name, &start, &end, &status, &c.HubCode, &computedUntil, &today)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrCampaignNotFound
		}
		return nil, fmt.Errorf("query campaign: %w", err)
	}
	c.StartDate = dateOnly(start)
	c.EndDate = dateOnly(end)
	c.State = hubCampaignState(status, end, today)

	rows, err := r.pool.Query(ctx, `
SELECT dps.station_id, dps.type_id, to_char(dps.for_date, 'YYYY-MM-DD'),
       dps.expected::int, dps.in_slot::int, dps.deficit::int,
       dps.out_slot::int AS out_slot,
       dps.bonus::int,
       s.name, COALESCE(s.band, '') AS band,
       COALESCE(to_char(s.frequency_mhz, 'FM999990.0'), '') AS freq,
       COALESCE(s.city, '') AS city, COALESCE(TRIM(s.state), '') AS uf,
       COALESCE(mt.name, '') AS type_name
FROM daily_play_summary dps
JOIN campaigns c ON c.id = dps.campaign_id
JOIN stations s ON s.id = dps.station_id
LEFT JOIN material_types mt ON mt.id = dps.type_id
WHERE dps.campaign_id = $1
  AND dps.for_date < $2::date
  AND `+cancelFreezeClause+`
ORDER BY dps.station_id, dps.type_id, dps.for_date`, id, today)
	if err != nil {
		return nil, fmt.Errorf("query cells: %w", err)
	}
	defer rows.Close()

	stations := map[uuid.UUID]MonthlyStationInfo{}
	types := map[uuid.UUID]MonthlyTypeInfo{}
	var cells []FailureCell
	for rows.Next() {
		var fc FailureCell
		var name, band, freq, city, uf, typeName string
		if err := rows.Scan(&fc.StationID, &fc.TypeID, &fc.Day,
			&fc.Expected, &fc.InSlot, &fc.Deficit, &fc.OutSlot, &fc.Bonus,
			&name, &band, &freq, &city, &uf, &typeName); err != nil {
			return nil, fmt.Errorf("scan cells: %w", err)
		}
		cells = append(cells, fc)
		stations[fc.StationID] = MonthlyStationInfo{ID: fc.StationID, Name: name, Dial: makeDial(freq, band), City: city, State: uf}
		types[fc.TypeID] = MonthlyTypeInfo{ID: fc.TypeID, Name: typeName}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows cells: %w", err)
	}

	return &MonthlyResult{
		Campaign:      c,
		ComputedUntil: dateOnly(computedUntil),
		Months:        agrupaPorMes(CompensateByMonth(cells), stations, types),
	}, nil
}

// agrupaPorMes monta mês → emissora → tipo. Meses em ordem; dentro do mês, a
// emissora com mais pendentes primeiro, depois o nome; tipos pelo nome.
func agrupaPorMes(rows []MonthTypeFailures, stations map[uuid.UUID]MonthlyStationInfo, types map[uuid.UUID]MonthlyTypeInfo) []MonthlyMonth {
	months := []MonthlyMonth{}
	idxMes := map[string]int{}
	idxEst := map[string]map[uuid.UUID]int{}
	for _, r := range rows {
		mi, ok := idxMes[r.Month]
		if !ok {
			months = append(months, MonthlyMonth{Month: r.Month, Stations: []MonthlyStation{}})
			mi = len(months) - 1
			idxMes[r.Month] = mi
			idxEst[r.Month] = map[uuid.UUID]int{}
		}
		si, ok := idxEst[r.Month][r.StationID]
		if !ok {
			months[mi].Stations = append(months[mi].Stations, MonthlyStation{Station: stations[r.StationID], Types: []MonthlyTypeRow{}})
			si = len(months[mi].Stations) - 1
			idxEst[r.Month][r.StationID] = si
		}
		var last *string
		if r.LastCompensatedOn != "" {
			v := r.LastCompensatedOn
			last = &v
		}
		days := r.Days
		if days == nil {
			days = []FailureDay{} // o contrato com o hub: nunca null
		}
		months[mi].Stations[si].Types = append(months[mi].Stations[si].Types, MonthlyTypeRow{
			Type: types[r.TypeID], Expected: r.Expected, InSlot: r.InSlot,
			Failures: r.Failures, FailuresAbsent: r.FailuresAbsent, FailuresOffSlot: r.FailuresOffSlot,
			Compensated: r.Compensated, Pending: r.Pending, LastCompensatedOn: last,
			FailureDays: r.FailureDays, BonusGift: r.BonusGift, Days: days,
		})
	}
	pendentes := func(s MonthlyStation) int {
		n := 0
		for _, t := range s.Types {
			n += t.Pending
		}
		return n
	}
	for i := range months {
		ss := months[i].Stations
		sort.SliceStable(ss, func(a, b int) bool {
			if pa, pb := pendentes(ss[a]), pendentes(ss[b]); pa != pb {
				return pa > pb
			}
			return strings.ToLower(ss[a].Station.Name) < strings.ToLower(ss[b].Station.Name)
		})
		for j := range ss {
			ts := ss[j].Types
			sort.SliceStable(ts, func(a, b int) bool { return strings.ToLower(ts[a].Type.Name) < strings.ToLower(ts[b].Type.Name) })
		}
	}
	return months
}

// hubCampaignState: os três estados do contrato com o hub (failures-by-month e
// billing-context): cancelled | ended | active ("programada" entra em active).
// `end` e `today` são datas de calendário; `today` é o hoje de São Paulo.
func hubCampaignState(status string, end, today time.Time) string {
	switch {
	case status == "cancelada":
		return "cancelled"
	case end.Before(today):
		return "ended"
	default:
		return "active"
	}
}
