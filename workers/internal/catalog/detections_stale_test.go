package catalog

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// StaleCellDayCategories é a conferência SÓ DE LEITURA do fechamento: roda o
// categorizer.Settle sobre a célula-dia com as regras e o override de agora e
// devolve as tocadas gravadas cuja categoria o fechamento mudaria — nos dois
// sentidos (in_slot gravada que as regras de agora põem fora da faixa, e
// out_slot gravada que elas põem dentro) e também quando só a tocada-base
// diverge. Célula coerente (inclusive a out_slot com a cota aberta) não acusa
// nada, e a conferência não grava nada.
func TestStaleCellDayCategories(t *testing.T) {
	ctx, pool := newTestDB(t)

	cli, err := NewClients(pool).Create(ctx, CreateClientInput{Name: "stale-cli"})
	require.NoError(t, err)
	cmp, err := NewCampaigns(pool).Create(ctx, CreateCampaignInput{
		Name: "stale-cmp", ClientID: cli.ID,
		StartDate:      time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		EndDate:        time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC),
		TargetStations: []uuid.UUID{},
	})
	require.NoError(t, err)
	typeID := seedType(t, ctx, pool, "stale-spot")
	mat, err := NewMaterials(pool).Create(ctx, CreateMaterialInput{
		ClientID: cli.ID, Title: "stale-M", TypeID: &typeID, DurationSeconds: 30,
		MasterStoragePath: "/tmp/stale", MasterSHA256: "stale-" + uuid.NewString(),
	})
	require.NoError(t, err)
	stat, err := NewStations(pool).Create(ctx, CreateStationInput{
		Name: "Stale FM", Band: "FM", StreamURL: "http://example.com/stale/" + uuid.NewString(),
	})
	require.NoError(t, err)
	rule, err := NewDistributionRules(pool).Create(ctx, CreateDistributionRuleInput{
		CampaignID: cmp.ID, TypeID: typeID,
		StationIDs: []uuid.UUID{stat.ID}, MaterialIDs: []uuid.UUID{},
		StartDate: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), EndDate: time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC),
		WeekdayMask: 127, TimeStart: "10:00", TimeEnd: "12:00", PlaysPerDay: 2,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Exec(ctx, `DELETE FROM detection_campaigns dc USING detections d
		                WHERE dc.detection_id = d.id AND dc.detected_at = d.detected_at
		                  AND d.campaign_id = $1`, cmp.ID)
		pool.Exec(ctx, `DELETE FROM detections WHERE campaign_id = $1`, cmp.ID)
		pool.Exec(ctx, `DELETE FROM distribution_rules WHERE campaign_id = $1`, cmp.ID)
		pool.Exec(ctx, `DELETE FROM materials WHERE id = $1`, mat.ID)
		pool.Exec(ctx, `DELETE FROM campaigns WHERE id = $1`, cmp.ID)
		pool.Exec(ctx, `DELETE FROM clients WHERE id = $1`, cli.ID)
		pool.Exec(ctx, `DELETE FROM stations WHERE id = $1`, stat.ID)
	})

	sp, _ := time.LoadLocation("America/Sao_Paulo")
	dets := NewDetections(pool)
	mk := func(day, h, m int) *Detection {
		d, err := dets.Create(ctx, CreateDetectionInput{
			StationID: stat.ID, CommercialID: mat.ID, CampaignID: cmp.ID,
			DetectedAt:       time.Date(2026, 6, day, h, m, 0, 0, sp),
			MatchEndOffsetMs: 30000, Confidence: 0.95, HashCount: 100, TemporalCoverage: 0.85,
		})
		require.NoError(t, err)
		return d
	}
	faixa := func(ini, fim string) {
		_, err := pool.Exec(ctx, `UPDATE distribution_rules SET time_start = $2::time, time_end = $3::time WHERE id = $1`,
			rule.ID, ini, fim)
		require.NoError(t, err)
	}
	categorias := func() map[uuid.UUID][2]string {
		rows, err := pool.Query(ctx, `
			SELECT d.id, d.category, dc.category FROM detections d
			JOIN detection_campaigns dc ON dc.detection_id = d.id AND dc.detected_at = d.detected_at
			WHERE d.campaign_id = $1`, cmp.ID)
		require.NoError(t, err)
		defer rows.Close()
		out := map[uuid.UUID][2]string{}
		for rows.Next() {
			var id uuid.UUID
			var base, proj string
			require.NoError(t, rows.Scan(&id, &base, &proj))
			out[id] = [2]string{base, proj}
		}
		require.NoError(t, rows.Err())
		return out
	}
	confere := func(day int) []StaleCategory {
		s, err := dets.StaleCellDayCategories(ctx, cmp.ID, typeID, stat.ID, time.Date(2026, 6, day, 0, 0, 0, 0, sp))
		require.NoError(t, err)
		return s
	}

	// 10/06: coerente. A das 03:00 é out_slot com a cota aberta — o fechamento
	// a mantém out_slot (não é falso positivo); a das 10:30 é in_slot.
	cedo, dentro := mk(10, 3, 0), mk(10, 10, 30)
	require.Equal(t, "out_slot", cedo.Category)
	require.Equal(t, "in_slot", dentro.Category)
	require.Empty(t, confere(10))

	// 11/06: uma tocada às 14:00, gravada out_slot com a faixa de 10:00–12:00.
	tarde := mk(11, 14, 0)
	require.Equal(t, "out_slot", tarde.Category)
	require.Empty(t, confere(11))

	// A faixa passa a 13:00–15:00 SEM recat (o recat best-effort falhou).
	faixa("13:00", "15:00")
	antes := categorias()

	// Sentido 1: a in_slot das 10:30 cai fora da faixa de agora.
	s := confere(10)
	require.Len(t, s, 1)
	require.Equal(t, dentro.ID, s[0].DetectionID)
	require.True(t, s[0].DetectedAt.Equal(dentro.DetectedAt))
	require.Equal(t, "in_slot", s[0].Projection)
	require.Equal(t, "in_slot", s[0].Base, "a projeção é a canônica: a base também seria reescrita")
	require.Equal(t, "out_slot", s[0].Settled)

	// Sentido 2 (o inverso): a out_slot das 14:00 cai dentro da faixa de agora.
	s = confere(11)
	require.Len(t, s, 1)
	require.Equal(t, tarde.ID, s[0].DetectionID)
	require.Equal(t, "out_slot", s[0].Projection)
	require.Equal(t, "in_slot", s[0].Settled)

	require.Equal(t, antes, categorias(), "a conferência só lê")

	// Só a tocada-base diverge (a projeção está certa): o fechamento a
	// reescreveria, então também acusa.
	faixa("10:00", "12:00")
	require.Empty(t, confere(10))
	_, err = pool.Exec(ctx, `UPDATE detections SET category = 'bonus' WHERE id = $1 AND detected_at = $2`,
		cedo.ID, cedo.DetectedAt)
	require.NoError(t, err)
	s = confere(10)
	require.Len(t, s, 1)
	require.Equal(t, cedo.ID, s[0].DetectionID)
	require.Equal(t, "out_slot", s[0].Projection)
	require.Equal(t, "bonus", s[0].Base)
	require.Equal(t, "out_slot", s[0].Settled)
}
