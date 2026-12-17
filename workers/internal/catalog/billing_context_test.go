package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// Cenário: campanha de novembro/2026 (já encerrada); emissora st com contatos e
// semContato sem; um spot do tipo vinculado às duas em 25/10, fingerprint pronta;
// regra 08:00–20:00 o mês todo; ajuste em 10/11 de 06:00 a 24:00 só na st.
func TestBillingContext_Build(t *testing.T) {
	ctx, pool := newTestDB(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	nomeCliente := "Cob-Cli-" + uuid.NewString()[:8]
	client := insSeedClient(t, ctx, pool, nomeCliente)
	camp := insSeedCampaign(t, ctx, pool, client, "2026-11-01", "2026-11-30")
	typeID, matID := insSeedTypeAndMaterial(t, ctx, pool, client, "SpotCob")
	st := insSeedStationNoProfile(t, ctx, pool, "Cob-Est-"+uuid.NewString()[:8])
	semContato := insSeedStationNoProfile(t, ctx, pool, "Cob-Sem-"+uuid.NewString()[:8])
	exec(`UPDATE campaigns SET target_stations = $2 WHERE id = $1`, camp, []uuid.UUID{st, semContato})
	exec(`UPDATE stations SET city = 'Cidadela', state = 'SC', frequency_mhz = 100.9 WHERE id = $1`, st)
	exec(`UPDATE materials SET fingerprint_status = 'ready', fingerprint_generated_at = '2026-10-20T12:00:00Z' WHERE id = $1`, matID)
	exec(`INSERT INTO campaign_materials (campaign_id, material_id, target_stations, added_at)
	      VALUES ($1, $2, $3, '2026-10-25T12:00:00Z')`, camp, matID, []uuid.UUID{st, semContato})
	insSeedDistributionRule(t, ctx, pool, camp, typeID, st, "2026-11-01", "2026-11-30", 0b1111111, "08:00", "20:00", 2)
	insSeedDistributionRule(t, ctx, pool, camp, typeID, semContato, "2026-11-01", "2026-11-30", 0b1111111, "08:00", "20:00", 1)
	exec(`INSERT INTO distribution_overrides (campaign_id, type_id, station_id, for_date, plays_expected, time_start, time_end)
	      VALUES ($1, $2, $3, '2026-11-10', 3, '06:00', '24:00')`, camp, typeID, st)
	exec(`INSERT INTO station_billing_contacts (station_id, emails_to, emails_cc, phones, source)
	      VALUES ($1, '{opec@radio.test}', '{gerente@radio.test}', '{"(11) 5555-0101"}', 'planilha')`, st)
	// Registrado por último: roda primeiro. Sem isto o vínculo (RESTRICT no
	// material) e o ajuste (FK sem cascade na emissora) seguram as limpezas.
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DELETE FROM distribution_overrides WHERE campaign_id = $1`, camp)
		pool.Exec(context.Background(), `DELETE FROM campaign_materials WHERE campaign_id = $1`, camp)
	})

	itens := []BillingContextItemIn{
		{StationID: st, TypeID: typeID, Days: []string{"2026-11-03", "2026-11-10"}},
		{StationID: semContato, TypeID: typeID, Days: []string{"2026-11-03"}},
	}
	res, err := NewBillingContext(pool).Build(ctx, camp, client, itens)
	require.NoError(t, err)

	require.Equal(t, camp, res.Campaign.ID)
	require.Equal(t, client, res.Campaign.ClientID)
	require.Equal(t, nomeCliente, res.Campaign.ClientName)
	require.Equal(t, "ended", res.Campaign.State)

	require.Len(t, res.Stations, 2)
	porID := map[uuid.UUID]BillingStation{}
	for _, s := range res.Stations {
		porID[s.ID] = s
	}
	require.Equal(t, "100.9 FM", porID[st].Dial)
	require.Equal(t, "Cidadela", porID[st].City)
	require.Equal(t, "SC", porID[st].State)
	require.Equal(t, BillingContacts{To: []string{"opec@radio.test"}, Cc: []string{"gerente@radio.test"}, Phones: []string{"(11) 5555-0101"}}, porID[st].Contacts)
	require.Equal(t, BillingContacts{To: []string{}, Cc: []string{}, Phones: []string{}}, porID[semContato].Contacts)

	require.Len(t, res.Items, 2)
	it := res.Items[0]
	require.Equal(t, st, it.StationID)
	require.NotEmpty(t, it.TypeName)
	require.Equal(t, BillingDay{Day: "2026-11-03", HasMaterial: true,
		Materials: []BillingMaterial{{ID: matID, Title: "SpotCob"}},
		Slots:     []BillingSlot{{Start: "08:00", End: "20:00"}}}, it.Days[0])
	require.Equal(t, []BillingSlot{{Start: "06:00", End: "24:00"}}, it.Days[1].Slots, "o ajuste do dia substitui a regra; 24:00 como gravado")
	require.True(t, it.Days[1].HasMaterial)
	require.True(t, res.Items[1].Days[0].HasMaterial)

	// O contrato JSON (§5.3): client_name sai, client_id não; listas vazias são [].
	b, err := json.Marshal(res)
	require.NoError(t, err)
	var corpo map[string]any
	require.NoError(t, json.Unmarshal(b, &corpo))
	camp0 := corpo["campaign"].(map[string]any)
	require.Equal(t, nomeCliente, camp0["client_name"])
	_, vazou := camp0["client_id"]
	require.False(t, vazou)
	require.Contains(t, string(b), `"contacts":{"to":[],"cc":[],"phones":[]}`)
	require.Contains(t, string(b), `"has_material":true`)
}

func TestBillingContext_BuildOutroClienteOuInexistente(t *testing.T) {
	ctx, pool := newTestDB(t)
	client := insSeedClient(t, ctx, pool, "Cob-Esc-"+uuid.NewString()[:8])
	camp := insSeedCampaign(t, ctx, pool, client, "2026-11-01", "2026-11-30")
	itens := []BillingContextItemIn{{StationID: uuid.New(), TypeID: uuid.New(), Days: []string{"2026-11-03"}}}
	repo := NewBillingContext(pool)

	_, err := repo.Build(ctx, camp, uuid.New(), itens)
	require.True(t, errors.Is(err, ErrCampaignNotFound), "outro cliente = inexistente (anti-oráculo)")
	_, err = repo.Build(ctx, uuid.New(), client, itens)
	require.True(t, errors.Is(err, ErrCampaignNotFound))
}

func TestBillingContext_BuildCanceladaEEmissoraDesconhecida(t *testing.T) {
	ctx, pool := newTestDB(t)
	client := insSeedClient(t, ctx, pool, "Cob-Can-"+uuid.NewString()[:8])
	camp := insSeedCampaign(t, ctx, pool, client, "2026-11-01", "2026-11-30")
	_, err := pool.Exec(ctx, `UPDATE campaigns SET status = 'cancelada', cancelled_at = '2026-11-15T12:00:00Z' WHERE id = $1`, camp)
	require.NoError(t, err)
	desconhecida := uuid.New()
	res, err := NewBillingContext(pool).Build(ctx, camp, client,
		[]BillingContextItemIn{{StationID: desconhecida, TypeID: uuid.New(), Days: []string{"2026-11-03"}}})
	require.NoError(t, err)
	require.Equal(t, "cancelled", res.Campaign.State)
	require.Empty(t, res.Stations, "emissora fora do catálogo não aparece em stations")
	require.Equal(t, "", res.Items[0].TypeName)
	require.False(t, res.Items[0].Days[0].HasMaterial)
}

func titulosCob(d BillingDay) []string {
	out := []string{}
	for _, m := range d.Materials {
		out = append(out, m.Title)
	}
	return out
}

// insMatCob cria um material do cliente, do tipo dado, com a fingerprint no estado dado
// (fp: "ready" | "pending"; quando pronta, fpAt é o instante, "" = NULL).
func insMatCob(t *testing.T, ctx context.Context, pool *pgxpool.Pool, client, typeID uuid.UUID, title, fp, fpAt string) uuid.UUID {
	t.Helper()
	m, err := NewMaterials(pool).Create(ctx, CreateMaterialInput{
		ClientID: client, Title: title, TypeID: &typeID, DurationSeconds: 30,
		MasterStoragePath: "/tmp/" + title, MasterSHA256: "cob-" + uuid.NewString(),
	})
	require.NoError(t, err)
	t.Cleanup(func() { pool.Exec(context.Background(), "DELETE FROM materials WHERE id = $1", m.ID) })
	var at any
	if fpAt != "" {
		at = fpAt
	}
	_, err = pool.Exec(ctx, `UPDATE materials SET fingerprint_status = $2, fingerprint_generated_at = $3::timestamptz WHERE id = $1`, m.ID, fp, at)
	require.NoError(t, err)
	return m.ID
}

// Os portões do SQL, um a um: cada material "fora" tem de ficar FORA de materials.
// Dia 17/11/2026 (terça) e 18/11. A e B são da campanha; C tem vínculo e regra mas saiu
// de campaigns.target_stations. A e B têm faixas DIFERENTES (08–20 e 10–12).
func TestBillingContext_BuildPortoesDoSQL(t *testing.T) {
	ctx, pool := newTestDB(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	client := insSeedClient(t, ctx, pool, "Cob-Gate-"+uuid.NewString()[:8])
	camp := insSeedCampaign(t, ctx, pool, client, "2026-11-01", "2026-11-30")
	tipo, matOk := insSeedTypeAndMaterial(t, ctx, pool, client, "Gate-Ok")
	outroTipo, _ := insSeedTypeAndMaterial(t, ctx, pool, client, "Gate-Outro")
	a := insSeedStationNoProfile(t, ctx, pool, "Cob-A-"+uuid.NewString()[:8])
	b := insSeedStationNoProfile(t, ctx, pool, "Cob-B-"+uuid.NewString()[:8])
	c := insSeedStationNoProfile(t, ctx, pool, "Cob-C-"+uuid.NewString()[:8])
	exec(`UPDATE campaigns SET target_stations = $2 WHERE id = $1`, camp, []uuid.UUID{a, b})
	exec(`UPDATE materials SET fingerprint_status = 'ready', fingerprint_generated_at = '2026-10-20T12:00:00Z' WHERE id = $1`, matOk)
	pendente := insMatCob(t, ctx, pool, client, tipo, "Gate-Pendente", "pending", "")
	tarde := insMatCob(t, ctx, pool, client, tipo, "Gate-Tarde", "ready", "2026-10-20T12:00:00Z")
	soB := insMatCob(t, ctx, pool, client, tipo, "Gate-SoB", "ready", "2026-10-20T12:00:00Z")
	semData := insMatCob(t, ctx, pool, client, tipo, "Gate-SemData", "ready", "")
	fpTarde := insMatCob(t, ctx, pool, client, tipo, "Gate-FpTarde", "ready", "2026-11-17T17:00:00Z") // fingerprint pronta às 14h SP do dia 17
	doOutroTipo := insMatCob(t, ctx, pool, client, outroTipo, "Gate-OutroTipo", "ready", "2026-10-20T12:00:00Z")
	vincula := func(mat uuid.UUID, em string, ests ...uuid.UUID) {
		exec(`INSERT INTO campaign_materials (campaign_id, material_id, target_stations, added_at) VALUES ($1, $2, $3, $4::timestamptz)`, camp, mat, ests, em)
	}
	const antes = "2026-10-25T12:00:00Z"
	vincula(matOk, antes, a, b, c)
	vincula(pendente, antes, a, b, c)
	vincula(tarde, "2026-11-17T17:00:00Z", a, b, c) // 14h em SP do dia 17
	vincula(soB, antes, b)
	vincula(semData, antes, a, b, c)
	vincula(fpTarde, antes, a, b, c) // vinculado antes; só a fingerprint chega depois de o dia 17 começar
	vincula(doOutroTipo, antes, a, b, c)
	insSeedDistributionRule(t, ctx, pool, camp, tipo, a, "2026-11-01", "2026-11-30", 0b1111111, "08:00", "20:00", 1)
	insSeedDistributionRule(t, ctx, pool, camp, tipo, b, "2026-11-01", "2026-11-30", 0b1111111, "10:00", "12:00", 1)
	insSeedDistributionRule(t, ctx, pool, camp, tipo, c, "2026-11-01", "2026-11-30", 0b1111111, "08:00", "20:00", 1)
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM campaign_materials WHERE campaign_id = $1`, camp) })

	dias := []string{"2026-11-17", "2026-11-18"}
	res, err := NewBillingContext(pool).Build(ctx, camp, client, []BillingContextItemIn{
		{StationID: a, TypeID: tipo, Days: dias}, {StationID: b, TypeID: tipo, Days: dias}, {StationID: c, TypeID: tipo, Days: dias},
	})
	require.NoError(t, err)

	ia, ib, ic := res.Items[0], res.Items[1], res.Items[2]
	// A: fica de fora o material com fingerprint pendente, o vinculado às 14h do dia 17, o de
	// fingerprint pronta só às 14h do dia 17 (fingerprint_generated_at), o que nomeia só a B e o
	// de outro tipo. No dia 18 o vínculo e a fingerprint das 14h do dia 17 já contam.
	require.Equal(t, []string{"Gate-Ok", "Gate-SemData"}, titulosCob(ia.Days[0]))
	require.Equal(t, []string{"Gate-FpTarde", "Gate-Ok", "Gate-SemData", "Gate-Tarde"}, titulosCob(ia.Days[1]), "no dia seguinte o vínculo e a fingerprint das 14h contam")
	require.Equal(t, []string{"Gate-Ok", "Gate-SemData", "Gate-SoB"}, titulosCob(ib.Days[0]))
	require.Equal(t, []string{"Gate-FpTarde", "Gate-Ok", "Gate-SemData", "Gate-SoB", "Gate-Tarde"}, titulosCob(ib.Days[1]))
	// Cada emissora só vê as faixas das regras dela.
	require.Equal(t, []BillingSlot{{Start: "08:00", End: "20:00"}}, ia.Days[0].Slots)
	require.Equal(t, []BillingSlot{{Start: "10:00", End: "12:00"}}, ib.Days[0].Slots)
	// Fora de campaigns.target_stations: a faixa sai, o spot não, e não há cobrança.
	require.False(t, ic.Days[0].HasMaterial)
	require.Equal(t, []BillingMaterial{}, ic.Days[0].Materials)
	require.Equal(t, []BillingSlot{{Start: "08:00", End: "20:00"}}, ic.Days[0].Slots)
	require.True(t, ia.Days[0].HasMaterial)
}
