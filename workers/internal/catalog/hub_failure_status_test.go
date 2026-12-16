package catalog

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// Situação das falhas vinda do hub (Sugestão #44) — spec do hub
// 2026-12-16-cs-situacao-falhas-emonitor-design.md §4.1 (tabela) e §4.2 (troca).

var (
	hfsEstA = uuid.MustParse("aaaaaaaa-0000-4000-8000-000000000001")
	hfsEstB = uuid.MustParse("bbbbbbbb-0000-4000-8000-000000000002")
	hfsTipo = uuid.MustParse("cccccccc-0000-4000-8000-000000000003")
)

// hfsFixture: um cliente (com ou sem ponte com o hub) e uma campanha de nov/2026.
func hfsFixture(t *testing.T, comPonte bool) (context.Context, *pgxpool.Pool, uuid.UUID) {
	t.Helper()
	ctx, pool := newTestDB(t)
	cli, err := NewClients(pool).Create(ctx, CreateClientInput{Name: "hfs-" + uuid.NewString()[:8]})
	require.NoError(t, err)
	if comPonte {
		_, err = pool.Exec(ctx, `UPDATE clients SET hub_id = $2 WHERE id = $1`, cli.ID, "hc-hfs-"+uuid.NewString()[:8])
		require.NoError(t, err)
	}
	cmp, err := NewCampaigns(pool).Create(ctx, CreateCampaignInput{
		Name: "hfs-camp", ClientID: cli.ID,
		StartDate:      time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		EndDate:        time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC),
		TargetStations: []uuid.UUID{},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Exec(ctx, `DELETE FROM campaigns WHERE id = $1`, cmp.ID)
		pool.Exec(ctx, `DELETE FROM clients WHERE id = $1`, cli.ID)
	})
	return ctx, pool, cmp.ID
}

// hfsInsere grava uma linha CRUA (sem passar pelo Replace), para provar as CHECK.
func hfsInsere(ctx context.Context, pool *pgxpool.Pool, camp, est uuid.UUID, dia, situacao string,
	falhas, pagas int, pagoEm []string, resto *string) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO hub_failure_status
		  (campaign_id, station_id, type_id, day, situation, failures, paid, paid_on, remainder, snapshot_at, computed_until)
		VALUES ($1, $2, $3, $4::date, $5, $6, $7, ($8::text[])::date[], $9, '2026-12-16T13:00:00Z', '2026-12-15')`,
		camp, est, hfsTipo, dia, situacao, falhas, pagas, pagoEm, resto)
	return err
}

func hfsSQLState(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code
	}
	return ""
}

// hfsConstraint: o nome da constraint que recusou ("" se o erro não é do Postgres).
func hfsConstraint(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.ConstraintName
	}
	return ""
}

func hfsTexto(s string) *string { return &s }

func TestHubFailureStatus_TabelaECheck(t *testing.T) {
	ctx, pool, camp := hfsFixture(t, true)

	require.NoError(t, hfsInsere(ctx, pool, camp, hfsEstA, "2026-11-24", "bonificada", 2, 2,
		[]string{"2026-11-26", "2026-11-26"}, nil), "linha válida grava")
	require.NoError(t, hfsInsere(ctx, pool, camp, hfsEstA, "2026-11-25", "parcial", 2, 1,
		[]string{"2026-11-27"}, hfsTexto("falhou")))

	// Cada caso fere UMA CHECK só, e a asserção diz qual: um caso que ferisse duas
	// continuaria verde com a que ele diz provar apagada.
	recusas := map[string]struct {
		insere     func() error
		constraint string
	}{
		"situação fora do CHECK": {func() error {
			return hfsInsere(ctx, pool, camp, hfsEstB, "2026-11-24", "cobrada", 1, 0, []string{}, nil)
		}, "hub_failure_status_situation_check"},
		"paid maior que failures": {func() error {
			return hfsInsere(ctx, pool, camp, hfsEstB, "2026-11-24", "falhou", 1, 2, []string{"2026-11-25", "2026-11-26"}, nil)
		}, "hub_failure_status_paid_le_failures"},
		"paid_on com tamanho diferente de paid": {func() error {
			return hfsInsere(ctx, pool, camp, hfsEstB, "2026-11-24", "bonificada", 2, 2, []string{"2026-11-26"}, nil)
		}, "hub_failure_status_paid_on_len"},
		"paid_on no próprio dia": {func() error {
			return hfsInsere(ctx, pool, camp, hfsEstB, "2026-11-24", "bonificada", 1, 1, []string{"2026-11-24"}, nil)
		}, "hub_failure_status_paid_on_after_day"},
		"remainder fora de parcial": {func() error {
			return hfsInsere(ctx, pool, camp, hfsEstB, "2026-11-24", "falhou", 1, 0, []string{}, hfsTexto("alinhado"))
		}, "hub_failure_status_remainder_only_parcial"},
		"remainder fora do CHECK": {func() error {
			return hfsInsere(ctx, pool, camp, hfsEstB, "2026-11-24", "parcial", 2, 1, []string{"2026-11-25"}, hfsTexto("cobrada"))
		}, "hub_failure_status_remainder_check"},
		// `day < ALL (paid_on)` dá NULL (não falso) com um elemento NULL, e CHECK
		// com NULL passa: sem a paid_on_no_null, {26/11, NULL} com paid = 2 gravava.
		"paid_on com elemento NULL": {func() error {
			_, err := pool.Exec(ctx, `
				INSERT INTO hub_failure_status
				  (campaign_id, station_id, type_id, day, situation, failures, paid, paid_on, remainder, snapshot_at, computed_until)
				VALUES ($1, $2, $3, '2026-11-24', 'bonificada', 2, 2, ARRAY['2026-11-26', NULL]::date[], NULL,
				        '2026-12-16T13:00:00Z', '2026-12-15')`, camp, hfsEstB, hfsTipo)
			return err
		}, "hub_failure_status_paid_on_no_null"},
	}
	for nome, c := range recusas {
		err := c.insere()
		require.Equal(t, "23514", hfsSQLState(err), nome) // check_violation
		require.Equal(t, c.constraint, hfsConstraint(err), nome)
	}

	// failures negativo, ISOLADO. Com as outras CHECK no lugar não há linha que fira
	// só `failures >= 0`: paid >= 0 e paid <= failures já implicam failures >= 0, e
	// o (-1, 0) fere as duas. Então a paid_le_failures sai numa transação desfeita,
	// e quem recusa tem de ser a failures_check sozinha.
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck // desfeita de propósito
	_, err = tx.Exec(ctx, `ALTER TABLE hub_failure_status DROP CONSTRAINT hub_failure_status_paid_le_failures`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `
		INSERT INTO hub_failure_status
		  (campaign_id, station_id, type_id, day, situation, failures, paid, paid_on, remainder, snapshot_at)
		VALUES ($1, $2, $3, '2026-11-24', 'em_verificacao', -1, 0, '{}', NULL, '2026-12-16T13:00:00Z')`,
		camp, hfsEstB, hfsTipo)
	require.Equal(t, "23514", hfsSQLState(err), "failures negativo")
	require.Equal(t, "hub_failure_status_failures_check", hfsConstraint(err), "failures negativo")
	require.NoError(t, tx.Rollback(ctx))

	// Chave composta: o mesmo (campanha, emissora, tipo, dia) não entra duas vezes.
	require.Equal(t, "23505", hfsSQLState(
		hfsInsere(ctx, pool, camp, hfsEstA, "2026-11-24", "falhou", 1, 0, []string{}, nil)))

	// A marca d'água: uma por campanha; days não negativo.
	_, err = pool.Exec(ctx, `
		INSERT INTO hub_failure_snapshots (campaign_id, snapshot_at, computed_until, days)
		VALUES ($1, '2026-12-16T13:00:00Z', '2026-12-15', 2)`, camp)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO hub_failure_snapshots (campaign_id, snapshot_at, days) VALUES ($1, now(), 0)`, camp)
	require.Equal(t, "23505", hfsSQLState(err), "uma marca por campanha")
	_, err = pool.Exec(ctx, `UPDATE hub_failure_snapshots SET days = -1 WHERE campaign_id = $1`, camp)
	require.Equal(t, "23514", hfsSQLState(err), "days negativo")

	// ON DELETE CASCADE: campanha apagada leva a fotografia e a marca junto.
	_, err = pool.Exec(ctx, `DELETE FROM campaigns WHERE id = $1`, camp)
	require.NoError(t, err)
	var n, marcas int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM hub_failure_status WHERE campaign_id = $1`, camp).Scan(&n))
	require.Zero(t, n)
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM hub_failure_snapshots WHERE campaign_id = $1`, camp).Scan(&marcas))
	require.Zero(t, marcas)
}

// ── Replace (§4.2): troca a fotografia inteira da campanha ──────────────────

func hfsData(s string) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return d
}

func hfsDia(est uuid.UUID, dia, situacao string, falhas, pagas int, pagoEm ...string) HubFailureDay {
	d := HubFailureDay{StationID: est, TypeID: hfsTipo, Day: hfsData(dia), Situation: situacao,
		Failures: falhas, Paid: pagas, PaidOn: []time.Time{}}
	for _, p := range pagoEm {
		d.PaidOn = append(d.PaidOn, hfsData(p))
	}
	return d
}

func hfsParcial(est uuid.UUID, dia string, falhas, pagas int, resto string, pagoEm ...string) HubFailureDay {
	d := hfsDia(est, dia, SituacaoParcial, falhas, pagas, pagoEm...)
	d.Remainder = &resto
	return d
}

type hfsLinha struct {
	Est      uuid.UUID
	Dia      string
	Situacao string
	Falhas   int
	Pagas    int
	PagoEm   []string
	Resto    *string
	Em       time.Time
	Ate      *string
}

func hfsLer(t *testing.T, ctx context.Context, pool *pgxpool.Pool, camp uuid.UUID) []hfsLinha {
	t.Helper()
	rows, err := pool.Query(ctx, `
		SELECT station_id, day::text, situation, failures, paid, paid_on::text[], remainder,
		       snapshot_at, computed_until::text
		  FROM hub_failure_status WHERE campaign_id = $1
		 ORDER BY station_id, day`, camp)
	require.NoError(t, err)
	defer rows.Close()
	var out []hfsLinha
	for rows.Next() {
		var l hfsLinha
		require.NoError(t, rows.Scan(&l.Est, &l.Dia, &l.Situacao, &l.Falhas, &l.Pagas, &l.PagoEm,
			&l.Resto, &l.Em, &l.Ate))
		out = append(out, l)
	}
	require.NoError(t, rows.Err())
	return out
}

func TestHubFailureStatus_ReplaceGravaETrocaInteira(t *testing.T) {
	ctx, pool, camp := hfsFixture(t, true)
	repo := NewHubFailureStatus(pool)
	t1 := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	ate := hfsData("2026-12-15")

	res, err := repo.Replace(ctx, &HubFailureSnapshot{CampaignID: camp, SnapshotAt: t1, ComputedUntil: &ate,
		Days: []HubFailureDay{
			hfsDia(hfsEstA, "2026-11-24", SituacaoBonificada, 2, 2, "2026-11-26", "2026-11-26"),
			hfsParcial(hfsEstA, "2026-11-25", 2, 1, SituacaoFalhou, "2026-11-27"),
			hfsDia(hfsEstB, "2026-11-24", SituacaoEmVerificacao, 1, 0),
		}})
	require.NoError(t, err)
	require.Equal(t, ReplaceApplied, res)

	got := hfsLer(t, ctx, pool, camp)
	require.Len(t, got, 3)
	require.Equal(t, hfsEstA, got[0].Est)
	require.Equal(t, "2026-11-24", got[0].Dia)
	require.Equal(t, "bonificada", got[0].Situacao)
	require.Equal(t, []string{"2026-11-26", "2026-11-26"}, got[0].PagoEm)
	require.Nil(t, got[0].Resto)
	require.True(t, t1.Equal(got[0].Em))
	require.NotNil(t, got[0].Ate)
	require.Equal(t, "2026-12-15", *got[0].Ate)
	require.Equal(t, "parcial", got[1].Situacao)
	require.Equal(t, 2, got[1].Falhas)
	require.Equal(t, 1, got[1].Pagas)
	require.NotNil(t, got[1].Resto)
	require.Equal(t, "falhou", *got[1].Resto)
	require.Equal(t, hfsEstB, got[2].Est)
	require.Equal(t, "em_verificacao", got[2].Situacao)
	require.Empty(t, got[2].PagoEm)

	// A fotografia seguinte TROCA a inteira: o que não veio some.
	res, err = repo.Replace(ctx, &HubFailureSnapshot{CampaignID: camp, SnapshotAt: t1.Add(time.Hour),
		Days: []HubFailureDay{hfsDia(hfsEstB, "2026-11-24", SituacaoFalhou, 1, 0)}})
	require.NoError(t, err)
	require.Equal(t, ReplaceApplied, res)
	got = hfsLer(t, ctx, pool, camp)
	require.Len(t, got, 1)
	require.Equal(t, "falhou", got[0].Situacao)
	require.Nil(t, got[0].Ate, "computed_until nulo grava NULL")
}

func TestHubFailureStatus_ReplaceDiasVazioApaga(t *testing.T) {
	ctx, pool, camp := hfsFixture(t, true)
	repo := NewHubFailureStatus(pool)
	t1 := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)

	_, err := repo.Replace(ctx, &HubFailureSnapshot{CampaignID: camp, SnapshotAt: t1,
		Days: []HubFailureDay{hfsDia(hfsEstA, "2026-11-24", SituacaoFalhou, 1, 0)}})
	require.NoError(t, err)
	res, err := repo.Replace(ctx, &HubFailureSnapshot{CampaignID: camp, SnapshotAt: t1.Add(time.Minute),
		Days: []HubFailureDay{}})
	require.NoError(t, err)
	require.Equal(t, ReplaceApplied, res)
	require.Empty(t, hfsLer(t, ctx, pool, camp))
}

func TestHubFailureStatus_ReplaceMaisVelhoNaoTrocaERepetidoEIdempotente(t *testing.T) {
	ctx, pool, camp := hfsFixture(t, true)
	repo := NewHubFailureStatus(pool)
	t2 := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	nova := &HubFailureSnapshot{CampaignID: camp, SnapshotAt: t2, Days: []HubFailureDay{
		hfsDia(hfsEstA, "2026-11-24", SituacaoBonificada, 1, 1, "2026-11-26"),
		hfsDia(hfsEstB, "2026-11-25", SituacaoAlinhado, 2, 0),
	}}
	res, err := repo.Replace(ctx, nova)
	require.NoError(t, err)
	require.Equal(t, ReplaceApplied, res)

	// Um reenvio atrasado (mais velho) não desfaz a busca mais nova.
	res, err = repo.Replace(ctx, &HubFailureSnapshot{CampaignID: camp, SnapshotAt: t2.Add(-time.Hour),
		Days: []HubFailureDay{hfsDia(hfsEstA, "2026-11-24", SituacaoEmVerificacao, 1, 0)}})
	require.NoError(t, err)
	require.Equal(t, ReplaceOlder, res)
	got := hfsLer(t, ctx, pool, camp)
	require.Len(t, got, 2)
	require.Equal(t, "bonificada", got[0].Situacao)

	// A mesma fotografia de novo: troca pelo igual (idempotente).
	res, err = repo.Replace(ctx, nova)
	require.NoError(t, err)
	require.Equal(t, ReplaceApplied, res)
	require.Len(t, hfsLer(t, ctx, pool, camp), 2)
}

func TestHubFailureStatus_ReplaceSemCampanhaOuSemPonte(t *testing.T) {
	ctx, pool, semPonte := hfsFixture(t, false)
	repo := NewHubFailureStatus(pool)
	t1 := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	dias := []HubFailureDay{hfsDia(hfsEstA, "2026-11-24", SituacaoFalhou, 1, 0)}

	res, err := repo.Replace(ctx, &HubFailureSnapshot{CampaignID: uuid.New(), SnapshotAt: t1, Days: dias})
	require.NoError(t, err)
	require.Equal(t, ReplaceNoCampaign, res)

	res, err = repo.Replace(ctx, &HubFailureSnapshot{CampaignID: semPonte, SnapshotAt: t1, Days: dias})
	require.NoError(t, err)
	require.Equal(t, ReplaceClientNoBridge, res)
	require.Empty(t, hfsLer(t, ctx, pool, semPonte))
	require.Nil(t, hfsLerMarca(t, ctx, pool, semPonte), "sem ponte não deixa marca")
}

// ── Marca d'água por campanha (hub_failure_snapshots) ───────────────────────

type hfsMarca struct {
	Em   time.Time
	Ate  *string
	Dias int
}

// hfsLerMarca: a marca d'água da campanha; nil se não há.
func hfsLerMarca(t *testing.T, ctx context.Context, pool *pgxpool.Pool, camp uuid.UUID) *hfsMarca {
	t.Helper()
	var m hfsMarca
	err := pool.QueryRow(ctx, `
		SELECT snapshot_at, computed_until::text, days FROM hub_failure_snapshots WHERE campaign_id = $1`,
		camp).Scan(&m.Em, &m.Ate, &m.Dias)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	require.NoError(t, err)
	return &m
}

// Revisão do hub (M2): o guarda de "mais velho" lia max(snapshot_at) das LINHAS.
// Uma fotografia vazia apaga as linhas e levava o relógio junto: uma atrasada mais
// velha, chegando depois, era aceita e ressuscitava falhas já resolvidas.
func TestHubFailureStatus_MarcaDaguaSobreviveAFotografiaVazia(t *testing.T) {
	ctx, pool, camp := hfsFixture(t, true)
	repo := NewHubFailureStatus(pool)
	t1 := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	ate := hfsData("2026-12-15")

	res, err := repo.Replace(ctx, &HubFailureSnapshot{CampaignID: camp, SnapshotAt: t2, ComputedUntil: &ate,
		Days: []HubFailureDay{}})
	require.NoError(t, err)
	require.Equal(t, ReplaceApplied, res)
	require.Empty(t, hfsLer(t, ctx, pool, camp))
	m := hfsLerMarca(t, ctx, pool, camp)
	require.NotNil(t, m, "a fotografia vazia deixa a marca")
	require.True(t, t2.Equal(m.Em))
	require.NotNil(t, m.Ate)
	require.Equal(t, "2026-12-15", *m.Ate)
	require.Zero(t, m.Dias)

	// A atrasada de T1, com um dia: mais velha que a marca.
	res, err = repo.Replace(ctx, &HubFailureSnapshot{CampaignID: camp, SnapshotAt: t1,
		Days: []HubFailureDay{hfsDia(hfsEstA, "2026-11-24", SituacaoFalhou, 1, 0)}})
	require.NoError(t, err)
	require.Equal(t, ReplaceOlder, res)
	require.Empty(t, hfsLer(t, ctx, pool, camp), "a atrasada não ressuscita a fotografia apagada")
	require.True(t, t2.Equal(hfsLerMarca(t, ctx, pool, camp).Em), "a marca não volta no tempo")

	// Igual à marca: troca (repetir o mesmo envio é idempotente).
	res, err = repo.Replace(ctx, &HubFailureSnapshot{CampaignID: camp, SnapshotAt: t2,
		Days: []HubFailureDay{
			hfsDia(hfsEstA, "2026-11-24", SituacaoFalhou, 1, 0),
			hfsDia(hfsEstB, "2026-11-25", SituacaoAlinhado, 2, 0),
		}})
	require.NoError(t, err)
	require.Equal(t, ReplaceApplied, res)
	require.Len(t, hfsLer(t, ctx, pool, camp), 2)
	m = hfsLerMarca(t, ctx, pool, camp)
	require.True(t, t2.Equal(m.Em))
	require.Nil(t, m.Ate, "computed_until nulo grava NULL na marca")
	require.Equal(t, 2, m.Dias)
}

// Vinte trocas da mesma campanha ao mesmo tempo, cada uma com o seu snapshot_at:
// no fim há UMA fotografia, a do maior snapshot_at, inteira e sem mistura. Sem o
// pg_advisory_xact_lock do Replace, duas leem a mesma marca antes de uma gravar e a
// que fecha por último vence, mais velha ou não (ou a chave primária estoura).
func TestHubFailureStatus_ReplaceConcorrenteMaisNovoVence(t *testing.T) {
	ctx, pool, camp := hfsFixture(t, true)
	repo := NewHubFailureStatus(pool)
	base := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	const n = 20

	// A troca i grava (i%3)+1 dias com failures = i+1: uma linha de outra troca, ou
	// uma troca pela metade, aparece no fim.
	foto := func(em time.Time, i int) *HubFailureSnapshot {
		dias := []HubFailureDay{}
		for k := 0; k <= i%3; k++ {
			dias = append(dias, hfsDia(hfsEstA, hfsData("2026-11-10").AddDate(0, 0, k).Format(time.DateOnly),
				SituacaoFalhou, i+1, 0))
		}
		return &HubFailureSnapshot{CampaignID: camp, SnapshotAt: em, Days: dias}
	}

	for rodada := 0; rodada < 5; rodada++ {
		var (
			wg      sync.WaitGroup
			largada = make(chan struct{})
			erros   = make([]error, n)
			saidas  = make([]ReplaceOutcome, n)
		)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				f := foto(base.Add(time.Duration(rodada*n+i)*time.Second), i)
				<-largada
				saidas[i], erros[i] = repo.Replace(ctx, f)
			}(i)
		}
		close(largada)
		wg.Wait()

		for i := 0; i < n; i++ {
			require.NoError(t, erros[i], "rodada %d, troca %d", rodada, i)
			require.Contains(t, []ReplaceOutcome{ReplaceApplied, ReplaceOlder}, saidas[i])
		}
		require.Equal(t, ReplaceApplied, saidas[n-1], "rodada %d: a mais nova sempre troca", rodada)

		maior := base.Add(time.Duration(rodada*n+n-1) * time.Second)
		m := hfsLerMarca(t, ctx, pool, camp)
		require.NotNil(t, m)
		require.True(t, maior.Equal(m.Em), "rodada %d: marca %s, esperava %s", rodada, m.Em, maior)

		linhas := hfsLer(t, ctx, pool, camp)
		require.Len(t, linhas, (n-1)%3+1, "rodada %d: a fotografia da mais nova, inteira", rodada)
		require.Equal(t, m.Dias, len(linhas))
		for _, l := range linhas {
			require.True(t, maior.Equal(l.Em), "rodada %d: um único snapshot_at, o maior", rodada)
			require.Equal(t, n, l.Falhas, "rodada %d: as linhas são da mais nova", rodada)
		}
	}
}

// Defesa atrás do receptor: quem chamar o Replace sem passar pelo
// ParseHubFailureSnapshot com uma contagem que não cabe em int4 recebe erro; antes,
// int32() truncava calado (2^32+1 gravava 1).
func TestHubFailureStatus_ReplaceRecusaContagemForaDoInt4(t *testing.T) {
	ctx, pool, camp := hfsFixture(t, true)
	repo := NewHubFailureStatus(pool)
	_, err := repo.Replace(ctx, &HubFailureSnapshot{CampaignID: camp,
		SnapshotAt: time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC),
		Days:       []HubFailureDay{hfsDia(hfsEstA, "2026-11-24", SituacaoFalhou, 1<<32+1, 0)}})
	require.Error(t, err)
	require.Empty(t, hfsLer(t, ctx, pool, camp))
	require.Nil(t, hfsLerMarca(t, ctx, pool, camp), "a transação inteira volta")
}
