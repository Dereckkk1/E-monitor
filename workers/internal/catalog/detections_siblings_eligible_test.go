package catalog

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDetections_FindCutWithSiblings_SoElegiveisNaEmissoraEData trava o defeito
// do incidente 2026-12-03 (15s contado como 30s): a arbitragem por cobertura
// (§18.2.2-v2) recebia como candidato TODO material `ready` do cliente, inclusive
// criativo aposentado. Um gêmeo aposentado (mesma duração, short_id menor)
// empatava com o corte que realmente tocou, vencia o desempate, não tinha
// campanha viva pra resolver — e a v2 desistia, deixando a atribuição errada.
//
// Irmão só é candidato se PODE ter tocado ali: vinculado, nesta emissora, a uma
// campanha programada/ativa cuja vigência contém o dia da tocada (America/Sao_Paulo)
// — a mesma regra que evidence.resolveAttribution exige pra reatribuir.
func TestDetections_FindCutWithSiblings_SoElegiveisNaEmissoraEData(t *testing.T) {
	ctx, pool := newTestDB(t)
	suffix := uuid.NewString()[:8]

	cli, err := NewClients(pool).Create(ctx, CreateClientInput{Name: "T-elig-" + suffix})
	require.NoError(t, err)

	mkStation := func(name string) uuid.UUID {
		st, err := NewStations(pool).Create(ctx, CreateStationInput{
			Name: name + " " + suffix, Band: "FM", StreamURL: "http://example.com/elig/" + uuid.NewString(),
		})
		require.NoError(t, err)
		return st.ID
	}
	aqui, outra := mkStation("Elig Aqui"), mkStation("Elig Outra")

	mkCampaign := func(name, status string, start, end time.Time) uuid.UUID {
		c, err := NewCampaigns(pool).Create(ctx, CreateCampaignInput{
			Name: name + " " + suffix, ClientID: cli.ID, StartDate: start, EndDate: end,
			TargetStations: []uuid.UUID{},
		})
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `UPDATE campaigns SET status = $2 WHERE id = $1`, c.ID, status)
		require.NoError(t, err)
		return c.ID
	}
	jun := func(d int) time.Time { return time.Date(2026, 6, d, 0, 0, 0, 0, time.UTC) }
	viva := mkCampaign("viva", "ativa", jun(1), jun(30))
	programada := mkCampaign("programada", "programada", jun(1), jun(30))
	concluida := mkCampaign("concluida", "concluida", jun(1), jun(30))
	foraDaData := mkCampaign("fora-da-data", "ativa", jun(20), jun(30))

	var mats []uuid.UUID
	mkMaterial := func(title string, dur float64) Material {
		m, err := NewMaterials(pool).Create(ctx, CreateMaterialInput{
			ClientID: cli.ID, Title: title, DurationSeconds: dur,
			MasterStoragePath: "/tmp", MasterSHA256: "elig-" + uuid.NewString(),
		})
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `UPDATE materials SET fingerprint_status='ready' WHERE id = $1`, m.ID)
		require.NoError(t, err)
		mats = append(mats, m.ID)
		return *m
	}
	link := func(campaign uuid.UUID, m Material, stations ...uuid.UUID) {
		if stations == nil {
			stations = []uuid.UUID{}
		}
		_, err := pool.Exec(ctx,
			`INSERT INTO campaign_materials (campaign_id, material_id, target_stations) VALUES ($1, $2, $3)`,
			campaign, m.ID, stations)
		require.NoError(t, err)
	}

	// O gêmeo aposentado do incidente: continua vinculado à campanha viva, mas
	// com ZERO emissoras. Criado ANTES do novo → short_id menor, vence o empate.
	aposentado := mkMaterial("15s aposentado (0 emissoras)", 15)
	link(viva, aposentado)

	// O corte atribuído (30s) e o irmão que realmente pode tocar aqui (15s novo).
	self := mkMaterial("30s atribuido", 30)
	link(viva, self, aqui)
	novo15 := mkMaterial("15s novo", 15)
	link(viva, novo15, aqui)
	emProgramada := mkMaterial("15s em campanha programada", 15)
	link(programada, emProgramada, aqui)
	require.Less(t, aposentado.ShortID, novo15.ShortID, "pré-condição do incidente: o aposentado tem short_id menor")

	// Demais inelegíveis: outra emissora, campanha concluída, vigência que não
	// cobre o dia, e material sem vínculo nenhum.
	soOutra := mkMaterial("15s so na outra emissora", 15)
	link(viva, soOutra, outra)
	deConcluida := mkMaterial("15s de campanha concluida", 15)
	link(concluida, deConcluida, aqui)
	foraVigencia := mkMaterial("15s fora da vigencia", 15)
	link(foraDaData, foraVigencia, aqui)
	mkMaterial("15s sem vinculo", 15)

	t.Cleanup(func() {
		pool.Exec(ctx, `DELETE FROM campaign_materials WHERE material_id = ANY($1)`, mats)
		pool.Exec(ctx, `DELETE FROM campaigns WHERE id = ANY($1)`, []uuid.UUID{viva, programada, concluida, foraDaData})
		pool.Exec(ctx, `DELETE FROM materials WHERE id = ANY($1)`, mats)
		pool.Exec(ctx, `DELETE FROM stations WHERE id = ANY($1)`, []uuid.UUID{aqui, outra})
		pool.Exec(ctx, `DELETE FROM clients WHERE id = $1`, cli.ID)
	})

	dets := NewDetections(pool)
	tocouEm := time.Date(2026, 6, 15, 15, 0, 0, 0, time.UTC) // 12:00 em São Paulo

	gotSelf, sibs, err := dets.FindCutWithSiblings(ctx, self.ID, aqui, tocouEm)
	require.NoError(t, err)
	assert.Equal(t, self.ID, gotSelf.ID)

	got := map[uuid.UUID]bool{}
	for _, s := range sibs {
		got[s.ID] = true
	}
	assert.True(t, got[novo15.ID], "o 15s vinculado a esta emissora numa campanha ativa É candidato")
	assert.True(t, got[emProgramada.ID], "campanha programada também vale (mesma regra do resolveAttribution)")
	assert.False(t, got[aposentado.ID], "gêmeo aposentado (0 emissoras) NÃO pode ser candidato")
	assert.False(t, got[soOutra.ID], "material só de outra emissora NÃO pode ser candidato")
	assert.False(t, got[deConcluida.ID], "material de campanha concluída NÃO pode ser candidato")
	assert.False(t, got[foraVigencia.ID], "material cuja vigência não cobre o dia NÃO pode ser candidato")
	assert.Len(t, sibs, 2)

	// A vigência é avaliada no dia de São Paulo: 2026-06-20 02:00 UTC ainda é
	// dia 19 em SP, então a campanha que começa dia 20 ainda não vale.
	_, sibs, err = dets.FindCutWithSiblings(ctx, self.ID, aqui, time.Date(2026, 6, 20, 2, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	for _, s := range sibs {
		assert.NotEqual(t, foraVigencia.ID, s.ID, "02:00 UTC do dia 20 ainda é dia 19 em São Paulo")
	}
	_, sibs, err = dets.FindCutWithSiblings(ctx, self.ID, aqui, time.Date(2026, 6, 20, 15, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	achou := false
	for _, s := range sibs {
		achou = achou || s.ID == foraVigencia.ID
	}
	assert.True(t, achou, "dentro da vigência o material passa a ser candidato")
}
