package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"radiocheck/internal/calendar"
	"radiocheck/internal/catalog"
	"radiocheck/internal/db"
	"radiocheck/internal/passivo"
)

// Testes com banco: PULAM sem TEST_DATABASE_URL.

func bancoDeTeste(t *testing.T) (context.Context, *pgxpool.Pool, string) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.New(ctx, url, zap.NewNop())
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return ctx, pool, url
}

// cenario: uma campanha de agosto/2026 com uma emissora, um material vinculado
// e uma regra em 20/08, 08:00–12:00, 2 por dia (déficit 2 antes do corte).
type cenario struct {
	admin, operador, camp uuid.UUID
	st, mat               uuid.UUID
}

func montaCenario(t *testing.T, ctx context.Context, pool *pgxpool.Pool) *cenario {
	t.Helper()
	c := &cenario{}
	nome := "cmd-passivo-" + uuid.NewString()[:8]
	usuario := func(role string) uuid.UUID {
		var id uuid.UUID
		require.NoError(t, pool.QueryRow(ctx,
			`INSERT INTO users (email, password_hash, role) VALUES ($1, 'x', $2) RETURNING id`,
			role+"-"+nome+"@teste.local", role).Scan(&id))
		t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id) })
		return id
	}
	c.admin, c.operador = usuario("admin"), usuario("operator")

	cli, err := catalog.NewClients(pool).Create(ctx, catalog.CreateClientInput{Name: nome})
	require.NoError(t, err)
	camp, err := catalog.NewCampaigns(pool).Create(ctx, catalog.CreateCampaignInput{
		Name: nome, ClientID: cli.ID, TargetStations: []uuid.UUID{},
		StartDate: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), EndDate: time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	c.camp = camp.ID
	tipo := uuid.New()
	_, err = pool.Exec(ctx, `INSERT INTO material_types (id, name, color) VALUES ($1, $2, '#3b82f6')`, tipo, "Spot "+nome)
	require.NoError(t, err)
	mat, err := catalog.NewMaterials(pool).Create(ctx, catalog.CreateMaterialInput{
		ClientID: cli.ID, Title: nome, TypeID: &tipo, DurationSeconds: 30,
		MasterStoragePath: "/tmp/" + nome, MasterSHA256: nome + "-" + uuid.NewString(),
	})
	require.NoError(t, err)
	st, err := catalog.NewStations(pool).Create(ctx, catalog.CreateStationInput{
		Name: nome, Band: "FM", StreamURL: "http://teste/" + nome,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		bg := context.Background()
		pool.Exec(bg, `DELETE FROM detections WHERE campaign_id = $1`, c.camp)
		pool.Exec(bg, `DELETE FROM campaigns WHERE id = $1`, c.camp)
		pool.Exec(bg, `DELETE FROM materials WHERE id = $1`, mat.ID)
		pool.Exec(bg, `DELETE FROM material_types WHERE id = $1`, tipo)
		pool.Exec(bg, `DELETE FROM stations WHERE id = $1`, st.ID)
		pool.Exec(bg, `DELETE FROM clients WHERE id = $1`, cli.ID)
	})
	c.st, c.mat = st.ID, mat.ID
	require.NoError(t, catalog.NewCampaignMaterials(pool).Link(ctx, c.camp, mat.ID, []uuid.UUID{st.ID}))
	_, err = catalog.NewDistributionRules(pool).Create(ctx, catalog.CreateDistributionRuleInput{
		CampaignID: c.camp, TypeID: tipo, StationIDs: []uuid.UUID{st.ID}, MaterialIDs: []uuid.UUID{},
		StartDate: time.Date(2026, 8, 20, 0, 0, 0, 0, time.UTC), EndDate: time.Date(2026, 8, 20, 0, 0, 0, 0, time.UTC),
		WeekdayMask: 127, TimeStart: "08:00", TimeEnd: "12:00", PlaysPerDay: 2,
	})
	require.NoError(t, err)
	return c
}

func (c *cenario) manuais(t *testing.T, ctx context.Context, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM detections WHERE campaign_id = $1 AND manual_note = $2`, c.camp, passivo.Nota).Scan(&n))
	return n
}

// O ensaio abre o pool com default_transaction_read_only = on: qualquer escrita
// — inclusive o caminho de gravação do passivo inteiro — falha no banco (25006)
// e nada muda. O --aplicar abre o pool normal.
func TestAbrePool_EnsaioSoLe(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	c := montaCenario(t, ctx, pool)

	ensaio, err := abrePool(ctx, url, false)
	require.NoError(t, err)
	defer ensaio.Close()
	var ro string
	require.NoError(t, ensaio.QueryRow(ctx, `SHOW default_transaction_read_only`).Scan(&ro))
	require.Equal(t, "on", ro)
	var app string
	require.NoError(t, ensaio.QueryRow(ctx, `SHOW application_name`).Scan(&app))
	require.Equal(t, "passivo-plataforma-anterior", app, "o runbook acha o processo vivo pelo pg_stat_activity")

	_, err = ensaio.Exec(ctx, `UPDATE campaigns SET name = name WHERE id = $1`, c.camp)
	var pgErr *pgconn.PgError
	require.True(t, errors.As(err, &pgErr), "uma escrita no ensaio falha no banco: %v", err)
	require.Equal(t, "25006", pgErr.Code, "read_only_sql_transaction")

	// O caminho de gravação inteiro (trava, relê, CreateManual) no pool do ensaio:
	// recusa no INSERT, nada grava.
	_, err = passivo.Lanca(ctx, ensaio, passivo.Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: c.admin, So: &c.camp, Lote: 200}, &bytes.Buffer{})
	require.True(t, errors.As(err, &pgErr), "%v", err)
	require.Equal(t, "25006", pgErr.Code)
	require.Zero(t, c.manuais(t, ctx, pool))

	aplicar, err := abrePool(ctx, url, true)
	require.NoError(t, err)
	defer aplicar.Close()
	require.NoError(t, aplicar.QueryRow(ctx, `SHOW default_transaction_read_only`).Scan(&ro))
	require.Equal(t, "off", ro)

	// Os limites de espera: só no --aplicar (o ensaio só lê e o Ctrl-C o para).
	limites := func(p *pgxpool.Pool) [2]string {
		var lock, stmt string
		require.NoError(t, p.QueryRow(ctx, `SHOW lock_timeout`).Scan(&lock))
		require.NoError(t, p.QueryRow(ctx, `SHOW statement_timeout`).Scan(&stmt))
		return [2]string{lock, stmt}
	}
	require.Equal(t, [2]string{"30s", "5min"}, limites(aplicar))
	require.Equal(t, [2]string{"0", "0"}, limites(ensaio))
}

// Banco travado na célula em curso: outra conexão pega LOCK TABLE detections IN
// SHARE MODE logo depois da primeira manual; a segunda espera o lock. O
// lock_timeout do --aplicar (encurtado aqui) faz o banco desistir sozinho: o
// comando sai 1 com o erro (55P03), diz que a célula ficou pela metade e manda
// não rodar de novo — em vez de ficar preso. A reexecução pula a célula como
// ANOMALIA (sai 3) e não grava nada nela.
func TestExecuta_BancoTravadoNaCelulaSaiPeloLockTimeout(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	c := montaCenario(t, ctx, pool)
	antes := limiteDeLock
	limiteDeLock = "1s"
	t.Cleanup(func() { limiteDeLock = antes })

	outra, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer outra.Release()
	var trava pgx.Tx
	out := &gatilhoOut{f: func() {
		var err error
		trava, err = outra.Begin(ctx)
		require.NoError(t, err)
		_, err = trava.Exec(ctx, `LOCK TABLE detections IN SHARE MODE`)
		require.NoError(t, err)
	}}
	args := []string{"--dsn", url, "--aplicar", "--ator", c.admin.String(), "--campanha", c.camp.String(), "--lote", "1"}
	var errOut bytes.Buffer
	inicio := time.Now()
	codigo := executa(ctx, args, out, &errOut)
	require.True(t, out.feito)
	require.NoError(t, trava.Rollback(ctx))
	t.Logf("código %d em %s; saída de erro:\n%s", codigo, time.Since(inicio).Round(10*time.Millisecond), errOut.String())
	require.Less(t, time.Since(inicio), 30*time.Second, "saiu pelo lock_timeout, não por soltar o lock")
	require.Equal(t, saiErro, codigo, errOut.String())
	require.Contains(t, errOut.String(), "55P03", "lock_not_available")
	require.Contains(t, errOut.String(), "1 de 2 manuais da célula gravadas")
	require.Contains(t, errOut.String(), "pela metade")
	require.Contains(t, errOut.String(), "NÃO rode de novo")
	require.Equal(t, 1, c.manuais(t, ctx, pool))

	var out2 bytes.Buffer
	errOut.Reset()
	codigo = executa(ctx, args, &out2, &errOut)
	require.Equal(t, saiAnomalia, codigo, "%s\n%s", out2.String(), errOut.String())
	require.Contains(t, out2.String(), "ANOMALIA em execução anterior")
	require.Equal(t, 1, c.manuais(t, ctx, pool), "a reexecução não gravou nada na célula")
}

// ANOMALIA e depois Ctrl-C: a anomalia vence. A regra muda (sem recat) depois
// da primeira manual e o Ctrl-C vem junto; a segunda manual entra fora de
// in_slot (ANOMALIA) e o comando para na pausa com o ctx cancelado. Sai 3 e
// manda não rodar de novo — não 130 com "continua de onde parou".
func TestExecuta_AnomaliaEDepoisCtrlCSaiComCodigoDeAnomalia(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	c := montaCenario(t, ctx, pool)
	cmdCtx, ctrlC := context.WithCancel(ctx)
	defer ctrlC()
	out := &gatilhoOut{f: func() {
		_, err := pool.Exec(ctx, `UPDATE distribution_rules SET time_start = '13:00', time_end = '14:00' WHERE campaign_id = $1`, c.camp)
		require.NoError(t, err)
		ctrlC()
	}}
	var errOut bytes.Buffer
	codigo := executa(cmdCtx, []string{"--dsn", url, "--aplicar", "--ator", c.admin.String(),
		"--campanha", c.camp.String(), "--lote", "1", "--pausa", "1h"}, out, &errOut)
	require.True(t, out.feito)
	require.Equal(t, saiAnomalia, codigo, errOut.String())
	require.Contains(t, out.String(), "ANOMALIA:")
	require.Contains(t, errOut.String(), "context canceled", "o erro aparece")
	require.Contains(t, errOut.String(), "NÃO rode de novo")
	require.NotContains(t, errOut.String(), "continua de onde parou")
	require.Equal(t, 2, c.manuais(t, ctx, pool))
}

// --ator também é conferido no ensaio (não só no --aplicar).
func TestExecuta_AtorConferidoNoEnsaio(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	c := montaCenario(t, ctx, pool)
	var out, errOut bytes.Buffer
	codigo := executa(ctx, []string{"--dsn", url, "--campanha", c.camp.String(), "--ator", c.operador.String()}, &out, &errOut)
	require.Equal(t, saiErro, codigo)
	require.Contains(t, errOut.String(), "não é um admin ativo")

	out.Reset()
	errOut.Reset()
	codigo = executa(ctx, []string{"--dsn", url, "--campanha", c.camp.String(), "--ator", c.admin.String()}, &out, &errOut)
	require.Equal(t, saiOK, codigo, errOut.String())
	require.Contains(t, out.String(), "ENSAIO")
}

// gatilhoOut guarda a saída e roda f na primeira escrita: com --lote 1, a
// linha de progresso depois da primeira manual gravada.
type gatilhoOut struct {
	bytes.Buffer
	f     func()
	feito bool
}

func (g *gatilhoOut) Write(p []byte) (int, error) {
	if !g.feito {
		g.feito = true
		g.f()
	}
	return g.Buffer.Write(p)
}

// ANOMALIA sai com código ≠ 0 e manda não rodar de novo — na execução que a
// causou e na seguinte (a célula fica nas puladas, e a saída continua ≠ 0). O
// gatilho: a regra muda para 13:00–14:00 (sem recat) depois da primeira manual,
// como uma edição na tela no meio da execução; a segunda sai na faixa velha.
func TestExecuta_AnomaliaSaiComCodigoDeAnomalia(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	c := montaCenario(t, ctx, pool)
	args := []string{"--dsn", url, "--aplicar", "--ator", c.admin.String(), "--campanha", c.camp.String(), "--lote", "1"}

	out := &gatilhoOut{f: func() {
		_, err := pool.Exec(ctx, `UPDATE distribution_rules SET time_start = '13:00', time_end = '14:00' WHERE campaign_id = $1`, c.camp)
		require.NoError(t, err)
	}}
	var errOut bytes.Buffer
	codigo := executa(ctx, args, out, &errOut)
	require.True(t, out.feito)
	require.Equal(t, saiAnomalia, codigo, errOut.String())
	require.Contains(t, out.String(), "ANOMALIA:")
	require.Contains(t, errOut.String(), "NÃO rode de novo")
	require.Equal(t, 2, c.manuais(t, ctx, pool))

	var out2 bytes.Buffer
	errOut.Reset()
	codigo = executa(ctx, args, &out2, &errOut)
	require.Equal(t, saiAnomalia, codigo)
	require.Contains(t, out2.String(), "ANOMALIA em execução anterior")
	require.Equal(t, 2, c.manuais(t, ctx, pool), "a reexecução não gravou nada")
}

// Categoria gravada desatualizada (a revisão final reproduziu num clone): regra
// 08:00–12:00, 2 por dia; uma automática às 14:00 ficou in_slot com a categoria
// velha (o recat best-effort falhou depois de uma edição de regra). A view
// mostra déficit 1, mas pelas regras de agora a automática é out_slot: a
// manual fecharia a célula rebaixando-a. A conferência de antes de gravar pega:
// o ensaio já sai 3 (o Dereck vê antes), o --aplicar sai 3 sem gravar nada na
// célula, e a reexecução também.
func TestExecuta_CategoriaGravadaDesatualizada(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	c := montaCenario(t, ctx, pool)
	_, err := pool.Exec(ctx, `UPDATE distribution_rules SET time_start = '13:00', time_end = '15:00' WHERE campaign_id = $1`, c.camp)
	require.NoError(t, err)
	auto, err := catalog.NewDetections(pool).Create(ctx, catalog.CreateDetectionInput{
		StationID: c.st, CommercialID: c.mat, CampaignID: c.camp,
		DetectedAt:       time.Date(2026, 8, 20, 14, 0, 0, 0, calendar.BR),
		MatchEndOffsetMs: 30000, Confidence: 0.95, HashCount: 100, TemporalCoverage: 0.85,
	})
	require.NoError(t, err)
	require.Equal(t, "in_slot", auto.Category)
	_, err = pool.Exec(ctx, `UPDATE distribution_rules SET time_start = '08:00', time_end = '12:00' WHERE campaign_id = $1`, c.camp)
	require.NoError(t, err)

	ensaio := []string{"--dsn", url, "--campanha", c.camp.String()}
	aplicar := append(append([]string{}, ensaio...), "--aplicar", "--ator", c.admin.String())
	for _, args := range [][]string{ensaio, aplicar, aplicar} {
		var out, errOut bytes.Buffer
		codigo := executa(ctx, args, &out, &errOut)
		require.Equal(t, saiAnomalia, codigo, "%v\n%s\n%s", args, out.String(), errOut.String())
		require.Contains(t, out.String(), "categoria gravada desatualizada (o fechamento mudaria tocadas que não são do passivo)")
		require.Contains(t, out.String(), "14:00:00 gravada in_slot, pelas regras de agora out_slot")
		require.Contains(t, errOut.String(), "1 célula(s) puladas por categoria gravada desatualizada")
		require.Contains(t, errOut.String(), "NÃO rode de novo")
		require.Zero(t, c.manuais(t, ctx, pool), "%v: nada gravado na célula", args)
	}
}

// --campanha fora do escopo (inexistente ou cancelada): mensagem clara e código
// 1, no ensaio e no --aplicar — antes saía 0 com um relatório vazio. No
// --desfazer a cancelada vale (o que foi lançado sai mesmo depois de cancelar);
// a inexistente, não.
func TestExecuta_CampanhaForaDoEscopo(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	c := montaCenario(t, ctx, pool)
	roda := func(extra ...string) (int, string) {
		var out, errOut bytes.Buffer
		codigo := executa(ctx, append([]string{"--dsn", url}, extra...), &out, &errOut)
		return codigo, errOut.String()
	}
	lancar := func(camp string) [][]string {
		return [][]string{
			{"--campanha", camp},
			{"--campanha", camp, "--aplicar", "--ator", c.admin.String()},
		}
	}

	inexistente := uuid.NewString()
	for _, extra := range lancar(inexistente) {
		codigo, msg := roda(extra...)
		require.Equal(t, saiErro, codigo, "%v", extra)
		require.Contains(t, msg, "campanha não encontrada ou cancelada: fora do escopo", "%v", extra)
	}
	codigo, msg := roda("--desfazer", "--campanha", inexistente)
	require.Equal(t, saiErro, codigo)
	require.Contains(t, msg, "campanha não encontrada")

	_, err := pool.Exec(ctx, `UPDATE campaigns SET status = 'cancelada', cancelled_at = now() WHERE id = $1`, c.camp)
	require.NoError(t, err)
	for _, extra := range lancar(c.camp.String()) {
		codigo, msg := roda(extra...)
		require.Equal(t, saiErro, codigo, "%v", extra)
		require.Contains(t, msg, "campanha não encontrada ou cancelada: fora do escopo", "%v", extra)
	}
	require.Zero(t, c.manuais(t, ctx, pool))
	codigo, msg = roda("--desfazer", "--campanha", c.camp.String())
	require.Equal(t, saiOK, codigo, msg)
}

// Com outra execução viva, o --aplicar recusa sem gravar, sem relatório de
// "APLICADO" e sem dizer para rodar de novo.
func TestExecuta_OutraExecucaoViva(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	c := montaCenario(t, ctx, pool)
	conn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	_, err = conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended('passivo-plataforma-anterior', 0))`)
	require.NoError(t, err)
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtextextended('passivo-plataforma-anterior', 0))`)

	for _, extra := range [][]string{
		{"--aplicar", "--ator", c.admin.String()},
		{"--desfazer", "--aplicar"},
	} {
		var out, errOut bytes.Buffer
		codigo := executa(ctx, append([]string{"--dsn", url, "--campanha", c.camp.String()}, extra...), &out, &errOut)
		require.Equal(t, saiErro, codigo, "%v", extra)
		require.Contains(t, errOut.String(), "outra execução do passivo em andamento")
		require.NotContains(t, errOut.String(), "continua de onde parou")
		require.NotContains(t, out.String(), "APLICADO")
		require.NotContains(t, out.String(), "DESFEITO")
	}
	require.Zero(t, c.manuais(t, ctx, pool))
}

// A mensagem de cada parada diz se rodar de novo é seguro: só a interrupção
// (Ctrl-C, SIGTERM) "continua de onde parou".
func TestFalhou_MensagemPorCausa(t *testing.T) {
	cancelado, cancela := context.WithCancel(context.Background())
	cancela()
	// O limite da célula estourou com 1 de 2 manuais gravadas (o erro do Lanca).
	pelaMetade := fmt.Errorf("x: 1 de 2 manuais da célula gravadas: %w: %w", passivo.ErrCelulaPelaMetade, context.DeadlineExceeded)
	casos := []struct {
		nome   string
		ctx    context.Context
		err    error
		codigo int
		diz    string
		naoDiz string
	}{
		{"Ctrl-C", cancelado, context.Canceled, saiInterrompido, "continua de onde parou", "NÃO rode"},
		{"erro de banco depois do Ctrl-C", cancelado, fmt.Errorf("x: %w", errors.New("conn closed")), saiInterrompido, "continua de onde parou", "NÃO rode"},
		{"outra execução", context.Background(), passivo.ErrOutraExecucao, saiErro, "outra execução do passivo em andamento", "continua de onde parou"},
		{"erro qualquer", context.Background(), errors.New("23514"), saiErro, "NÃO rode de novo", "continua de onde parou"},
		{"célula pela metade", context.Background(), pelaMetade, saiErro, "sai 3", "continua de onde parou"},
		{"célula pela metade depois do Ctrl-C", cancelado, pelaMetade, saiInterrompido, "sai 3", "Rodar o mesmo comando de novo continua"},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			var errOut bytes.Buffer
			require.Equal(t, c.codigo, falhou(c.ctx, &errOut, "lançamento", c.err))
			require.Contains(t, errOut.String(), c.diz)
			require.NotContains(t, errOut.String(), c.naoDiz)
		})
	}
}
