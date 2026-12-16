package passivo

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"radiocheck/internal/calendar"
	"radiocheck/internal/catalog"
	"radiocheck/internal/db"
)

func poolDeTeste(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.New(ctx, url, zap.NewNop())
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return ctx, pool
}

// mundo é uma campanha de 01/08 a 30/09/2026 com três emissoras:
//   - A: regra de 30/08 a 02/09, 08:00–12:00, 2 por dia, material vinculado, e
//     uma tocada automática às 05:00 de 30/08 (fora da faixa: out_slot);
//   - B: nenhuma regra, só um ajuste em 20/08, 14:00–16:00, 1 por dia,
//     material vinculado;
//   - C: regra em 30/08, 1 por dia, SEM material vinculado (pulada);
//
// e uma campanha CANCELADA com déficit antes do corte (fica de fora).
// Antes do corte: A 30/08 (2), A 31/08 (2), B 20/08 (1), C 30/08 (1).
type mundo struct {
	ctx             context.Context
	pool            *pgxpool.Pool
	admin           uuid.UUID
	camp, cancelada uuid.UUID
	tipo, mat       uuid.UUID
	stA, stB, stC   uuid.UUID
	foraDaFaixa     *catalog.Detection
	prefixo         string // o prefixo dos nomes deste mundo (cliente, campanhas, emissoras)
}

func montaMundo(t *testing.T) *mundo {
	t.Helper()
	ctx, pool := poolDeTeste(t)
	w := &mundo{ctx: ctx, pool: pool}
	nome := "passivo-" + uuid.NewString()[:8]
	w.prefixo = nome

	// O admin primeiro: o Cleanup dele roda por ÚLTIMO (LIFO), depois de as
	// manuais (manual_by aponta para ele) terem saído.
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO users (email, password_hash, role) VALUES ($1, 'x', 'admin') RETURNING id`,
		nome+"@teste.local").Scan(&w.admin))
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, w.admin) })

	cli, err := catalog.NewClients(pool).Create(ctx, catalog.CreateClientInput{Name: nome})
	require.NoError(t, err)
	t.Cleanup(func() {
		bg := context.Background()
		for _, c := range []uuid.UUID{w.camp, w.cancelada} {
			pool.Exec(bg, `DELETE FROM detections WHERE campaign_id = $1`, c)
			pool.Exec(bg, `DELETE FROM campaigns WHERE id = $1`, c)
		}
		pool.Exec(bg, `DELETE FROM materials WHERE id = $1`, w.mat)
		pool.Exec(bg, `DELETE FROM material_types WHERE id = $1`, w.tipo)
		for _, s := range []uuid.UUID{w.stA, w.stB, w.stC} {
			pool.Exec(bg, `DELETE FROM stations WHERE id = $1`, s)
		}
		pool.Exec(bg, `DELETE FROM clients WHERE id = $1`, cli.ID)
	})

	campanha := func(sufixo, ini, fim string) uuid.UUID {
		c, err := catalog.NewCampaigns(pool).Create(ctx, catalog.CreateCampaignInput{
			Name: nome + " " + sufixo, ClientID: cli.ID,
			StartDate: diaCivil(ini), EndDate: diaCivil(fim), TargetStations: []uuid.UUID{},
		})
		require.NoError(t, err)
		return c.ID
	}
	w.camp = campanha("ativa", "2026-08-01", "2026-09-30")
	w.cancelada = campanha("cancelada", "2026-08-01", "2026-08-31")

	w.tipo = uuid.New()
	_, err = pool.Exec(ctx, `INSERT INTO material_types (id, name, color) VALUES ($1, $2, '#3b82f6')`,
		w.tipo, "Spot "+nome)
	require.NoError(t, err)
	mat, err := catalog.NewMaterials(pool).Create(ctx, catalog.CreateMaterialInput{
		ClientID: cli.ID, Title: nome, TypeID: &w.tipo, DurationSeconds: 30,
		MasterStoragePath: "/tmp/" + nome, MasterSHA256: nome + "-" + uuid.NewString(),
	})
	require.NoError(t, err)
	w.mat = mat.ID

	emissora := func(sufixo string) uuid.UUID {
		s, err := catalog.NewStations(pool).Create(ctx, catalog.CreateStationInput{
			Name: nome + " " + sufixo, Band: "FM", StreamURL: "http://teste/" + nome + "/" + sufixo,
		})
		require.NoError(t, err)
		return s.ID
	}
	w.stA, w.stB, w.stC = emissora("A"), emissora("B"), emissora("C")
	require.NoError(t, catalog.NewCampaignMaterials(pool).Link(ctx, w.camp, w.mat, []uuid.UUID{w.stA, w.stB}))

	regra := func(camp, st uuid.UUID, ini, fim string, porDia int16) {
		_, err := catalog.NewDistributionRules(pool).Create(ctx, catalog.CreateDistributionRuleInput{
			CampaignID: camp, TypeID: w.tipo, StationIDs: []uuid.UUID{st}, MaterialIDs: []uuid.UUID{},
			StartDate: diaCivil(ini), EndDate: diaCivil(fim), WeekdayMask: 127,
			TimeStart: "08:00", TimeEnd: "12:00", PlaysPerDay: porDia,
		})
		require.NoError(t, err)
	}
	regra(w.camp, w.stA, "2026-08-30", "2026-09-02", 2)
	regra(w.camp, w.stC, "2026-08-30", "2026-08-30", 1)
	regra(w.cancelada, w.stA, "2026-08-15", "2026-08-15", 1)
	require.NoError(t, catalog.NewDistributionOverrides(pool).Upsert(ctx, catalog.UpsertOverrideInput{
		CampaignID: w.camp, TypeID: w.tipo, StationID: w.stB, ForDate: diaCivil("2026-08-20"),
		PlaysExpected: 1, TimeStart: "14:00", TimeEnd: "16:00",
	}))
	_, err = pool.Exec(ctx, `UPDATE campaigns SET status = 'cancelada',
		cancelled_at = TIMESTAMPTZ '2026-08-20 12:00:00-03' WHERE id = $1`, w.cancelada)
	require.NoError(t, err)

	w.foraDaFaixa, err = catalog.NewDetections(pool).Create(ctx, catalog.CreateDetectionInput{
		StationID: w.stA, CommercialID: w.mat, CampaignID: w.camp,
		DetectedAt:       time.Date(2026, 8, 30, 5, 0, 0, 0, calendar.BR),
		MatchEndOffsetMs: 30000, Confidence: 0.95, HashCount: 100, TemporalCoverage: 0.85,
	})
	require.NoError(t, err)
	require.Equal(t, "out_slot", w.foraDaFaixa.Category, "cota aberta: a de fora da faixa segura o déficit")
	return w
}

func (w *mundo) deficit(t *testing.T, st uuid.UUID, dia string) int {
	t.Helper()
	var n int
	require.NoError(t, w.pool.QueryRow(w.ctx, `
		SELECT COALESCE(SUM(deficit), 0)::int FROM daily_play_summary
		WHERE campaign_id = $1 AND station_id = $2 AND for_date = $3::date`, w.camp, st, dia).Scan(&n))
	return n
}

func (w *mundo) manuaisDoPassivo(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, w.pool.QueryRow(w.ctx,
		`SELECT count(*) FROM detections WHERE campaign_id = $1 AND manual_note = $2`, w.camp, Nota).Scan(&n))
	return n
}

// categoria lê a categoria da projeção (é dela que a grade e os relatórios leem).
func (w *mundo) categoria(t *testing.T, d *catalog.Detection) string {
	t.Helper()
	var c string
	require.NoError(t, w.pool.QueryRow(w.ctx, `
		SELECT category FROM detection_campaigns
		WHERE detection_id = $1 AND detected_at = $2 AND campaign_id = $3`, d.ID, d.DetectedAt, w.camp).Scan(&c))
	return c
}

func TestLanca_EnsaioNaoGravaEContaTudo(t *testing.T) {
	w := montaMundo(t)
	op := Opcoes{Corte: "2026-09-01", So: &w.camp, Lote: 200}
	res, err := Lanca(w.ctx, w.pool, op, io.Discard)
	require.NoError(t, err)
	require.Len(t, res, 1)
	r := res[0]
	require.Equal(t, 4, r.celulas, "A 30/08 e 31/08, B 20/08, C 30/08 (setembro fica de fora)")
	require.Equal(t, 5, r.aCriar, "2 + 2 em A, 1 em B")
	require.Equal(t, 1, r.viramBonus, "a tocada fora da faixa de A em 30/08")
	require.Len(t, r.puladas, 1)
	require.Equal(t, w.stC, r.puladas[0].emissora)
	require.Equal(t, motivoSemVinculo, r.puladas[0].motivo)
	require.Zero(t, r.criadas)
	require.Zero(t, w.manuaisDoPassivo(t), "ensaio não grava nada")
	require.Equal(t, "out_slot", w.categoria(t, w.foraDaFaixa), "o ensaio não fechou a célula: a de fora da faixa segue out_slot")

	var buf bytes.Buffer
	ImprimeLancamento(&buf, op, Avisos{}, res)
	require.Contains(t, buf.String(), "ENSAIO")
	require.Contains(t, buf.String(), "manuais a criar: 5")
	require.Contains(t, buf.String(), motivoSemVinculo)
}

func TestLanca_CampanhaCanceladaFicaDeFora(t *testing.T) {
	w := montaMundo(t)
	res, err := Lanca(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", So: &w.cancelada, Lote: 200}, io.Discard)
	require.NoError(t, err)
	require.Empty(t, res)
}

func TestLanca_AplicarPreencheOsDeficitsEEReentrante(t *testing.T) {
	w := montaMundo(t)
	op := Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 2}
	res, err := Lanca(w.ctx, w.pool, op, io.Discard)
	require.NoError(t, err)
	require.Len(t, res, 1)
	require.Equal(t, 5, res[0].criadas)
	require.Empty(t, res[0].anomalias)
	require.Equal(t, 1, res[0].sobra, "só a célula de C, que não tem material vinculado")
	require.Equal(t, 1, res[0].viramBonus, "A 30/08 fechou sem anomalia: a de fora da faixa conta")

	require.Equal(t, 5, w.manuaisDoPassivo(t))
	var estranhas int
	require.NoError(t, w.pool.QueryRow(w.ctx, `
		SELECT count(*) FROM detections
		WHERE campaign_id = $1 AND manual_note = $2
		  AND (category <> 'in_slot' OR manual_by <> $3 OR evidence_status <> 'missing')`,
		w.camp, Nota, w.admin).Scan(&estranhas))
	require.Zero(t, estranhas, "todas in_slot, do ator, sem áudio")
	require.Zero(t, w.deficit(t, w.stA, "2026-08-30"))
	require.Zero(t, w.deficit(t, w.stA, "2026-08-31"))
	require.Zero(t, w.deficit(t, w.stB, "2026-08-20"))
	require.Equal(t, 2, w.deficit(t, w.stA, "2026-09-01"), "depois do corte nada muda")
	require.Equal(t, "bonus", w.categoria(t, w.foraDaFaixa), "a cota fechou: a de fora da faixa virou excedente")

	var quando time.Time
	require.NoError(t, w.pool.QueryRow(w.ctx,
		`SELECT detected_at FROM detections WHERE station_id = $1 AND manual_note = $2`, w.stB, Nota).Scan(&quando))
	require.True(t, quando.Equal(time.Date(2026, 8, 20, 15, 0, 0, 0, calendar.BR)),
		"B: a faixa do ajuste, 14:00 + 2h÷2 = 15:00 em São Paulo; got %s", quando)

	var buf bytes.Buffer
	ImprimeLancamento(&buf, op, Avisos{}, res)
	require.Contains(t, buf.String(), "manuais criadas: 5")
	require.Contains(t, buf.String(), "APLICADO")

	// Reentrante: de novo, não há o que criar.
	res, err = Lanca(w.ctx, w.pool, op, io.Discard)
	require.NoError(t, err)
	require.Len(t, res, 1)
	require.Zero(t, res[0].aCriar)
	require.Zero(t, res[0].criadas)
	require.Equal(t, 5, w.manuaisDoPassivo(t))
}

// gatilho é um io.Writer de progresso que roda f na primeira linha: com Lote 1,
// logo depois da primeira manual gravada.
type gatilho struct {
	f     func()
	feito bool
}

func (g *gatilho) Write(p []byte) (int, error) {
	if !g.feito {
		g.feito = true
		g.f()
	}
	return len(p), nil
}

// cancelaNa é um io.Writer de progresso que cancela o ctx na n-ésima linha: com
// Lote 1, logo depois da n-ésima manual gravada — o Ctrl-C do Dereck.
type cancelaNa struct {
	n       int
	cancela context.CancelFunc
}

func (c *cancelaNa) Write(p []byte) (int, error) {
	if c.n--; c.n == 0 {
		c.cancela()
	}
	return len(p), nil
}

// Ctrl-C no meio de uma célula: a célula termina (as manuais dela saem todas) e
// só então o comando para. Célula pela metade — manual do passivo com déficit —
// fica pulada como ANOMALIA na reexecução, e depois de um 130 rodar de novo tem
// de continuar de onde parou.
func TestLanca_CtrlCNoMeioDaCelulaTerminaACelula(t *testing.T) {
	w := montaMundo(t)
	ctx, cancela := context.WithCancel(w.ctx)
	defer cancela()
	aplicar := Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 1}

	_, err := Lanca(ctx, w.pool, aplicar, &cancelaNa{n: 2, cancela: cancela})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 3, w.manuaisDoPassivo(t), "B 20/08 + as DUAS de A 30/08: o Ctrl-C veio depois da primeira de A 30/08")
	require.Zero(t, w.deficit(t, w.stA, "2026-08-30"))

	aplicar.Lote = 200
	res, err := Lanca(w.ctx, w.pool, aplicar, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 2, res[0].criadas, "só A 31/08: continuou de onde parou")
	agora, antes, desatualizadas := Anomalias(res)
	require.Zero(t, agora+antes+desatualizadas)
	require.Zero(t, w.deficit(t, w.stA, "2026-08-31"))
}

// Manual da tela às 10:00:00 em A 31/08 (déficit 1): o passivo planejaria a
// dele no mesmo segundo (08:00 + 4h÷2). Vai para 10:00:01 — duas tocadas no
// mesmo segundo empatam no fechamento (no Go a nova perde o desempate; o recat
// SQL desempata por id) e parecem uma duplicata na grade.
func TestLanca_NaoGravaNoMesmoSegundoDeOutraTocadaDaCelula(t *testing.T) {
	w := montaMundo(t)
	tela, err := catalog.NewDetections(w.pool).CreateManual(w.ctx, catalog.CreateManualInput{
		StationID: w.stA, CommercialID: w.mat, CampaignID: w.camp,
		DetectedAt: time.Date(2026, 8, 31, 10, 0, 0, 0, calendar.BR), ManualBy: w.admin, ManualNote: "lançada na tela",
	})
	require.NoError(t, err)
	require.Equal(t, "in_slot", tela.Category)
	require.Equal(t, 1, w.deficit(t, w.stA, "2026-08-31"))

	res, err := Lanca(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 200}, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 4, res[0].criadas, "B 1 + A 30/08 2 + A 31/08 1")
	require.Empty(t, res[0].anomalias)

	var manual time.Time
	require.NoError(t, w.pool.QueryRow(w.ctx, `
		SELECT detected_at FROM detections
		WHERE campaign_id = $1 AND station_id = $2 AND manual_note = $3
		  AND detected_at >= TIMESTAMPTZ '2026-08-31 00:00:00-03'`, w.camp, w.stA, Nota).Scan(&manual))
	require.True(t, manual.Equal(time.Date(2026, 8, 31, 10, 0, 1, 0, calendar.BR)),
		"o segundo seguinte ao da manual da tela; got %s", manual.In(calendar.BR))
	require.Equal(t, "in_slot", w.categoria(t, tela))
	require.Zero(t, w.deficit(t, w.stA, "2026-08-31"))
}

// O déficit de A em 31/08 cai de 2 para 1 DEPOIS do planejamento (uma automática
// chega na faixa enquanto o comando grava B em 20/08). A célula é relida antes
// de gravar: entra uma manual só, e a automática continua in_slot.
func TestLanca_DeficitQueCaiuAntesDeGravarNaoRebaixaAutomatica(t *testing.T) {
	w := montaMundo(t)
	var chegou *catalog.Detection
	g := &gatilho{f: func() {
		var err error
		chegou, err = catalog.NewDetections(w.pool).Create(w.ctx, catalog.CreateDetectionInput{
			StationID: w.stA, CommercialID: w.mat, CampaignID: w.camp,
			DetectedAt:       time.Date(2026, 8, 31, 11, 50, 0, 0, calendar.BR),
			MatchEndOffsetMs: 30000, Confidence: 0.95, HashCount: 100, TemporalCoverage: 0.85,
		})
		require.NoError(t, err)
		require.Equal(t, "in_slot", chegou.Category)
	}}
	res, err := Lanca(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 1}, g)
	require.NoError(t, err)
	require.True(t, g.feito, "o gatilho rodou depois da primeira manual (B em 20/08)")
	require.Equal(t, 4, res[0].criadas, "B 1 + A 30/08 2 + A 31/08 só 1")
	require.Equal(t, 1, res[0].mudaram, "A 31/08 relida com déficit 1")
	require.Empty(t, res[0].anomalias)
	require.Equal(t, "in_slot", w.categoria(t, chegou), "ninguém rebaixado")
	require.Zero(t, w.deficit(t, w.stA, "2026-08-31"))

	var naCelula, bonus int
	require.NoError(t, w.pool.QueryRow(w.ctx, `
		SELECT count(*) FILTER (WHERE d.manual_note = $2),
		       count(*) FILTER (WHERE dc.category = 'bonus')
		FROM detections d
		JOIN detection_campaigns dc ON dc.detection_id = d.id AND dc.detected_at = d.detected_at
		WHERE d.campaign_id = $1 AND d.station_id = $3
		  AND d.detected_at >= TIMESTAMPTZ '2026-08-31 00:00:00-03'
		  AND d.detected_at <  TIMESTAMPTZ '2026-09-01 00:00:00-03'`, w.camp, Nota, w.stA).Scan(&naCelula, &bonus))
	require.Equal(t, 1, naCelula, "uma manual só em A 31/08")
	require.Zero(t, bonus, "nenhuma tocada da célula virou bonus")
}

func TestConfereAtor(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	novo := func(role string) uuid.UUID {
		var id uuid.UUID
		require.NoError(t, pool.QueryRow(ctx,
			`INSERT INTO users (email, password_hash, role) VALUES ($1, 'x', $2) RETURNING id`,
			"ator-"+uuid.NewString()+"@teste.local", role).Scan(&id))
		t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id) })
		return id
	}
	admin, operador := novo("admin"), novo("operator")
	require.NoError(t, ConfereAtor(ctx, pool, admin))
	require.ErrorContains(t, ConfereAtor(ctx, pool, operador), "não é um admin ativo")
	require.ErrorContains(t, ConfereAtor(ctx, pool, uuid.New()), "não é um admin ativo")
	_, err := pool.Exec(ctx, `UPDATE users SET is_active = false WHERE id = $1`, admin)
	require.NoError(t, err)
	require.ErrorContains(t, ConfereAtor(ctx, pool, admin), "não é um admin ativo")
}

// Déficit parcial: A em 31/08 já tem uma automática in_slot às 11:50 (déficit 1
// de 2). Entra uma manual só, antes dela na faixa, e ninguém é rebaixado.
func TestLanca_DeficitParcialComAutomaticaNaCelula(t *testing.T) {
	w := montaMundo(t)
	auto, err := catalog.NewDetections(w.pool).Create(w.ctx, catalog.CreateDetectionInput{
		StationID: w.stA, CommercialID: w.mat, CampaignID: w.camp,
		DetectedAt:       time.Date(2026, 8, 31, 11, 50, 0, 0, calendar.BR),
		MatchEndOffsetMs: 30000, Confidence: 0.95, HashCount: 100, TemporalCoverage: 0.85,
	})
	require.NoError(t, err)
	require.Equal(t, "in_slot", auto.Category)
	require.Equal(t, 1, w.deficit(t, w.stA, "2026-08-31"))

	res, err := Lanca(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 200}, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 4, res[0].criadas, "B 1 + A 30/08 2 + A 31/08 1")
	require.Empty(t, res[0].anomalias)
	require.Zero(t, res[0].mudaram, "o déficit relido é o do planejamento")
	require.Equal(t, "in_slot", w.categoria(t, auto), "a automática não foi rebaixada")
	require.Zero(t, w.deficit(t, w.stA, "2026-08-31"))

	var manual time.Time
	require.NoError(t, w.pool.QueryRow(w.ctx, `
		SELECT detected_at FROM detections
		WHERE campaign_id = $1 AND station_id = $2 AND manual_note = $3
		  AND detected_at >= TIMESTAMPTZ '2026-08-31 00:00:00-03'`, w.camp, w.stA, Nota).Scan(&manual))
	require.True(t, manual.Equal(time.Date(2026, 8, 31, 10, 0, 0, 0, calendar.BR)),
		"uma manual, no meio da faixa (08:00 + 4h÷2); got %s", manual)
}

// Faixa tardia: a regra de A passa a 22:00–23:59. As manuais de 30/08 e 31/08
// ficam no próprio dia em São Paulo (nada em setembro), todas in_slot, e
// setembro não muda.
func TestLanca_FaixaTardiaFicaNoDiaEmSaoPaulo(t *testing.T) {
	w := montaMundo(t)
	_, err := w.pool.Exec(w.ctx, `UPDATE distribution_rules SET time_start = '22:00', time_end = '23:59'
		WHERE campaign_id = $1 AND $2 = ANY(station_ids)`, w.camp, w.stA)
	require.NoError(t, err)

	res, err := Lanca(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 200}, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 5, res[0].criadas)
	require.Empty(t, res[0].anomalias)

	rows, err := w.pool.Query(w.ctx, `
		SELECT to_char(d.detected_at AT TIME ZONE 'America/Sao_Paulo', 'YYYY-MM-DD HH24:MI:SS'), dc.category
		FROM detections d
		JOIN detection_campaigns dc ON dc.detection_id = d.id AND dc.detected_at = d.detected_at
		WHERE d.campaign_id = $1 AND d.station_id = $2 AND d.manual_note = $3
		ORDER BY d.detected_at`, w.camp, w.stA, Nota)
	require.NoError(t, err)
	defer rows.Close()
	var dias []string
	for rows.Next() {
		var quando, cat string
		require.NoError(t, rows.Scan(&quando, &cat))
		require.Equal(t, "in_slot", cat, quando)
		require.GreaterOrEqual(t, quando[11:], "22:00:00", quando)
		require.LessOrEqual(t, quando[11:], "23:59:00", quando)
		dias = append(dias, quando[:10])
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{"2026-08-30", "2026-08-30", "2026-08-31", "2026-08-31"}, dias)
	require.Equal(t, 2, w.deficit(t, w.stA, "2026-09-01"), "setembro intacto")
}
