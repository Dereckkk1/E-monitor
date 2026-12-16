package catalog

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// liga vincula o material da célula à emissora na campanha: o CreateManual exige.
func (f *cellFixture) liga(t *testing.T) {
	t.Helper()
	require.NoError(t, NewCampaignMaterials(f.pool).Link(f.ctx, f.camp, f.mat, []uuid.UUID{f.station}))
	// Roda ANTES do Cleanup do fixture (LIFO): o vínculo segura o material (RESTRICT).
	t.Cleanup(func() {
		f.pool.Exec(context.Background(), `DELETE FROM campaign_materials WHERE campaign_id = $1`, f.camp)
	})
}

// deficitDoDia lê o déficit da célula em 10/06/2026 na view que as telas leem.
func (f *cellFixture) deficitDoDia(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, f.pool.QueryRow(f.ctx, `
		SELECT COALESCE(SUM(deficit), 0)::int FROM daily_play_summary
		WHERE campaign_id = $1 AND station_id = $2 AND for_date = '2026-06-10'`, f.camp, f.station).Scan(&n))
	return n
}

// Apagar a manual devolve a vaga: o déficit volta e a tocada fora da faixa, que
// tinha virado excedente quando a manual fechou a meta, volta a out_slot — na
// base e na projeção, sem depender do projrecon (que só olha 48 h).
func TestDeleteManual_DevolveODeficitERefechaACelula(t *testing.T) {
	ctx, pool := newTestDB(t)
	user := seedUser(t, ctx, pool) // primeiro: o Cleanup dele roda por último
	f := newCellFixture(t, ctx, pool, "delmanual", 1)
	f.liga(t)

	fora := f.play(t, 3, 0)
	require.Equal(t, "out_slot", f.cat(t, fora), "meta aberta: a de fora da faixa segura o déficit")
	require.Equal(t, 1, f.deficitDoDia(t))

	sp, err := time.LoadLocation("America/Sao_Paulo")
	require.NoError(t, err)
	man, err := f.dets.CreateManual(ctx, CreateManualInput{
		StationID: f.station, CommercialID: f.mat, CampaignID: f.camp,
		DetectedAt: time.Date(2026, 6, 10, 11, 0, 0, 0, sp), ManualBy: user, ManualNote: "teste",
	})
	require.NoError(t, err)
	require.Equal(t, "in_slot", man.Category)
	require.Equal(t, "bonus", f.cat(t, fora), "a manual fechou a meta: a de fora vira excedente")
	require.Zero(t, f.deficitDoDia(t))

	require.NoError(t, f.dets.DeleteManual(ctx, man.ID, man.DetectedAt))

	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM detections WHERE id = $1`, man.ID).Scan(&n))
	require.Zero(t, n)
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM detection_campaigns WHERE detection_id = $1`, man.ID).Scan(&n))
	require.Zero(t, n, "a projeção cai junto (ON DELETE CASCADE)")
	require.Equal(t, "out_slot", f.cat(t, fora), "a cota reabriu: a de fora volta a segurar o déficit")
	require.Equal(t, "out_slot", f.projCat(t, fora), "a projeção anda junto da base")
	require.Equal(t, 1, f.deficitDoDia(t))
}

func TestDeleteManual_RecusaAutomaticaSemApagar(t *testing.T) {
	ctx, pool := newTestDB(t)
	f := newCellFixture(t, ctx, pool, "delauto", 1)
	auto := f.play(t, 10, 30)
	require.ErrorIs(t, f.dets.DeleteManual(ctx, auto.ID, auto.DetectedAt), ErrNotManual)
	require.Equal(t, "in_slot", f.cat(t, auto), "nada foi apagado")
}

func TestDeleteManual_InexistenteENoOp(t *testing.T) {
	ctx, pool := newTestDB(t)
	require.NoError(t, NewDetections(pool).DeleteManual(ctx, uuid.New(),
		time.Date(2026, 6, 10, 15, 0, 0, 0, time.UTC)))
}
