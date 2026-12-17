package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"radiocheck/internal/catalog"
	"radiocheck/internal/db"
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

func emissora(t *testing.T, ctx context.Context, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO stations (name, band, stream_url) VALUES ($1, 'FM', $2) RETURNING id`,
		"cmd-cob-"+uuid.NewString()[:8], "http://teste.cmd/"+uuid.NewString()).Scan(&id))
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM stations WHERE id = $1`, id) })
	return id
}

func csvEm(t *testing.T, linhas ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "revisao-contatos.csv")
	require.NoError(t, os.WriteFile(p, []byte(strings.Join(append([]string{"emissora_id,emails,telefones,situacao"}, linhas...), "\n")+"\n"), 0o600))
	return p
}

func roda(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	codigo := executa(context.Background(), args, &out, &errOut)
	return codigo, out.String(), errOut.String()
}

func paraDe(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) ([]string, string) {
	t.Helper()
	var to []string
	var origem string
	err := pool.QueryRow(ctx, `SELECT emails_to, source FROM station_billing_contacts WHERE station_id = $1`, id).Scan(&to, &origem)
	if err != nil {
		return nil, ""
	}
	return to, origem
}

func TestExecuta_EnsaioNaoGravaEAplicarGrava(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	a, b := emissora(t, ctx, pool), emissora(t, ctx, pool)
	arq := csvEm(t, a.String()+`,"opec@a.test;vendas@a.test","(11) 5555-0101",casou`, b.String()+`,opec@b.test,,escolher`)

	codigo, out, errOut := roda(t, "--dsn", url, "--csv", arq)
	require.Equal(t, saiOK, codigo, errOut)
	require.Contains(t, out, "ENSAIO")
	require.Contains(t, out, "gravaria 2")
	to, _ := paraDe(t, ctx, pool, a)
	require.Nil(t, to, "ensaio não grava")

	codigo, out, errOut = roda(t, "--dsn", url, "--csv", arq, "--aplicar")
	require.Equal(t, saiOK, codigo, errOut)
	require.Contains(t, out, "GRAVADO: 2")
	to, origem := paraDe(t, ctx, pool, a)
	require.Equal(t, []string{"opec@a.test", "vendas@a.test"}, to)
	require.Equal(t, "planilha", origem)
}

func TestExecuta_NuncaSobrescreve(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	a := emissora(t, ctx, pool)
	_, err := pool.Exec(ctx, `INSERT INTO station_billing_contacts (station_id, emails_to, source) VALUES ($1, '{tela@a.test}', 'tela')`, a)
	require.NoError(t, err)
	arq := csvEm(t, a.String()+`,planilha@a.test,,casou`)

	codigo, out, errOut := roda(t, "--dsn", url, "--csv", arq, "--aplicar")
	require.Equal(t, saiOK, codigo, errOut)
	require.Contains(t, out, "GRAVADO: 0")
	require.Contains(t, out, "1 pulada")
	to, origem := paraDe(t, ctx, pool, a)
	require.Equal(t, []string{"tela@a.test"}, to)
	require.Equal(t, "tela", origem)
}

func TestExecuta_ProblemaNoCSVNaoGravaNada(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	a := emissora(t, ctx, pool)
	inexistente := uuid.New()
	arq := csvEm(t, a.String()+`,opec@a.test,,casou`, inexistente.String()+`,opec@x.test,,casou`)

	codigo, _, errOut := roda(t, "--dsn", url, "--csv", arq, "--aplicar")
	require.Equal(t, saiCSV, codigo)
	require.Contains(t, errOut, "não existe no catálogo")
	require.Contains(t, errOut, "NADA foi gravado")
	to, _ := paraDe(t, ctx, pool, a)
	require.Nil(t, to, "a linha boa também não entra: tudo ou nada")
}

func TestExecuta_Uso(t *testing.T) {
	codigo, _, _ := roda(t, "--csv", "x.csv", "--dsn", "")
	require.Equal(t, saiUso, codigo)
	codigo, _, errOut := roda(t, "--dsn", "postgres://x", "--csv", filepath.Join(t.TempDir(), "nao-existe.csv"))
	require.Equal(t, saiErro, codigo)
	require.Contains(t, errOut, "não consegui ler")
}

// O ensaio e o --aplicar contam igual, para o mesmo CSV e o mesmo banco: o que
// o ensaio promete é o que a carga faz (inclusive com contato vazio e emissora
// que já tinha contato).
func TestExecuta_EnsaioEAplicarMostramOsMesmosNumeros(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	nova, comTela, vazia := emissora(t, ctx, pool), emissora(t, ctx, pool), emissora(t, ctx, pool)
	_, err := pool.Exec(ctx, `INSERT INTO station_billing_contacts (station_id, emails_to, source) VALUES ($1, '{tela@a.test}', 'tela')`, comTela)
	require.NoError(t, err)
	arq := csvEm(t,
		nova.String()+`,nova@a.test,,casou`,
		comTela.String()+`,planilha@a.test,,casou`,
		vazia.String()+`," ; ",,casou`,
		`,sem-id@a.test,,nao_achou`,
	)

	_, ensaio, errOut := roda(t, "--dsn", url, "--csv", arq)
	require.Contains(t, ensaio, "ENSAIO", errOut)
	_, aplicado, errOut := roda(t, "--dsn", url, "--csv", arq, "--aplicar")
	require.Contains(t, aplicado, "GRAVADO", errOut)

	num := func(re, s string) string {
		m := regexp.MustCompile(re).FindStringSubmatch(s)
		require.Len(t, m, 2, "sem %q em %q", re, s)
		return m[1]
	}
	require.Equal(t, "1", num(`gravaria (\d+)`, ensaio))
	require.Equal(t, "1", num(`pularia (\d+)`, ensaio))
	require.Equal(t, num(`gravaria (\d+)`, ensaio), num(`GRAVADO: (\d+)`, aplicado))
	require.Equal(t, num(`pularia (\d+)`, ensaio), num(`; (\d+) pulada`, aplicado))
	require.Equal(t, "2", num(`; (\d+) linha\(s\) ignorada`, ensaio))
	require.Equal(t, num(`; (\d+) linha\(s\) ignorada`, ensaio), num(`; (\d+) linha\(s\) ignorada`, aplicado))

	para, origem := paraDe(t, ctx, pool, nova)
	require.Equal(t, []string{"nova@a.test"}, para)
	require.Equal(t, "planilha", origem)
	para, _ = paraDe(t, ctx, pool, vazia)
	require.Nil(t, para, "contato vazio não grava linha")
}

// A gravação toma as emissoras em ordem de emissora_id, qualquer que seja a
// ordem do CSV: duas cargas ao mesmo tempo não se travam em deadlock.
func TestExecuta_GravaEmOrdemDeEmissoraID(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	ids := []uuid.UUID{emissora(t, ctx, pool), emissora(t, ctx, pool), emissora(t, ctx, pool), emissora(t, ctx, pool)}
	// CSV na ordem inversa da esperada.
	esperada := ordemDeGravacao(ids)
	var linhas []string
	for i := len(esperada) - 1; i >= 0; i-- {
		linhas = append(linhas, esperada[i].String()+`,opec@o.test,,casou`)
	}
	var vistas []uuid.UUID
	orig := insereContato
	insereContato = func(ctx context.Context, tx pgx.Tx, id uuid.UUID, c catalog.BillingContacts) (bool, error) {
		vistas = append(vistas, id)
		return orig(ctx, tx, id, c)
	}
	t.Cleanup(func() { insereContato = orig })

	codigo, _, errOut := roda(t, "--dsn", url, "--csv", csvEm(t, linhas...), "--aplicar")
	require.Equal(t, saiOK, codigo, errOut)
	require.Equal(t, esperada, vistas)
	require.True(t, slices.IsSortedFunc(vistas, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) }))
}

func rodaCtx(t *testing.T, ctx context.Context, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	codigo := executa(ctx, args, &out, &errOut)
	return codigo, out.String(), errOut.String()
}

// A saída é colada no chat: nenhum e-mail nem telefone do CSV pode aparecer nela,
// no ensaio, no --aplicar nem nos problemas.
func TestExecuta_SaidaNaoTrazDadoPessoal(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	a, b, c := emissora(t, ctx, pool), emissora(t, ctx, pool), emissora(t, ctx, pool)
	sensiveis := []string{"fulano@radio-a.test", "ciclano@radio-a.test", "unico@radio-z.test", "5555-0101", "5555-0102", "55550103"}
	arq := csvEm(t,
		a.String()+`,"fulano@radio-a.test;ciclano@radio-a.test;unico@radio-z.test","(11) 5555-0101;11 5555-0102",casou`,
		b.String()+`,,55550103,escolher`,
		c.String()+`,,,ignorar`,
	)
	for _, args := range [][]string{{"--dsn", url, "--csv", arq}, {"--dsn", url, "--csv", arq, "--aplicar"}} {
		codigo, out, errOut := roda(t, args...)
		require.Equal(t, saiOK, codigo, errOut)
		for _, s := range sensiveis {
			require.NotContains(t, out+errOut, s)
		}
	}
	// o ensaio mostra contagens e domínios
	_, ensaio, _ := roda(t, "--dsn", url, "--csv", csvEm(t, a.String()+`,"fulano@radio-a.test;ciclano@radio-a.test;unico@radio-z.test","(11) 5555-0101;11 5555-0102",casou`, b.String()+`,,55550103,escolher`))
	require.Contains(t, ensaio, "para: 3 e-mail(s) (@radio-a.test ×2, @radio-z.test) · telefones: 2")
	require.Contains(t, ensaio, "SEM PARA")
	require.Contains(t, ensaio, "1 sem e-mail no Para")

	// problemas: valor mascarado, nunca cru
	ruins := csvEm(t,
		a.String()+`,fulano@semponto,,casou`,
		a.String()+`,ok@radio-a.test,"(11) 5555-01xx",casou`,
		`uuid-torto-ciclano@radio-a.test,ok@radio-a.test,,casou`,
		uuid.NewString()+`,ok@radio-a.test,,casou`,
	)
	codigo, out, errOut := roda(t, "--dsn", url, "--csv", ruins, "--aplicar")
	require.Equal(t, saiCSV, codigo)
	for _, s := range []string{"fulano@semponto", "5555-01xx", "uuid-torto", "ciclano"} {
		require.NotContains(t, out+errOut, s)
	}
	require.Contains(t, errOut, "e-mail inválido: f***@semponto")
	require.Contains(t, errOut, "telefone inválido: ***01")
}

func TestExecuta_SituacaoInvalidaEhCodigo3(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	a := emissora(t, ctx, pool)
	codigo, _, errOut := roda(t, "--dsn", url, "--csv", csvEm(t, a.String()+`,opec@radio-a.test,,ignorado`), "--aplicar")
	require.Equal(t, saiCSV, codigo)
	require.Contains(t, errOut, "não reconhecida")
	to, _ := paraDe(t, ctx, pool, a)
	require.Nil(t, to)
}

// Tudo ou nada: se a 3ª emissora falha, as duas primeiras (já inseridas na
// transação) não ficam. Quem commitasse por emissora reprovaria aqui.
func TestExecuta_FalhaNaTerceiraNaoGravaAsDuasPrimeiras(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	ids := []uuid.UUID{emissora(t, ctx, pool), emissora(t, ctx, pool), emissora(t, ctx, pool)}
	var linhas []string
	for _, id := range ids {
		linhas = append(linhas, id.String()+`,opec@radio-a.test,,casou`)
	}
	chamadas := 0
	orig := insereContato
	insereContato = func(ctx context.Context, tx pgx.Tx, id uuid.UUID, c catalog.BillingContacts) (bool, error) {
		chamadas++
		if chamadas == 3 {
			return false, errors.New("falha simulada na terceira")
		}
		return orig(ctx, tx, id, c)
	}
	t.Cleanup(func() { insereContato = orig })

	codigo, _, errOut := roda(t, "--dsn", url, "--csv", csvEm(t, linhas...), "--aplicar")
	require.Equal(t, saiErro, codigo)
	require.Equal(t, 3, chamadas)
	require.Contains(t, errOut, "falha simulada na terceira")
	require.Contains(t, errOut, "NADA foi gravado")
	for _, id := range ids {
		to, _ := paraDe(t, ctx, pool, id)
		require.Nil(t, to)
	}
}

// Ctrl-C: 130, como o passivo-plataforma-anterior, e a mensagem diz que nada foi gravado.
func TestExecuta_CtrlCSai130(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	a := emissora(t, ctx, pool)
	cancelado, cancela := context.WithCancel(context.Background())
	cancela()
	codigo, _, errOut := rodaCtx(t, cancelado, "--dsn", url, "--csv", csvEm(t, a.String()+`,opec@radio-a.test,,casou`), "--aplicar")
	require.Equal(t, 130, codigo)
	require.Contains(t, errOut, "interrompido")
	require.Contains(t, errOut, "nada foi gravado")
	to, _ := paraDe(t, ctx, pool, a)
	require.Nil(t, to)
}

// Cancelado no meio da gravação (depois de inserir): 130 também, e nada fica.
func TestExecuta_CtrlCNoMeioDaGravacaoSai130(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	a, b := emissora(t, ctx, pool), emissora(t, ctx, pool)
	cancelado, cancela := context.WithCancel(context.Background())
	chamadas := 0
	orig := insereContato
	insereContato = func(c context.Context, tx pgx.Tx, id uuid.UUID, ct catalog.BillingContacts) (bool, error) {
		chamadas++
		if chamadas == 2 {
			cancela()
			return false, context.Canceled
		}
		return orig(c, tx, id, ct)
	}
	t.Cleanup(func() { insereContato = orig; cancela() })
	codigo, _, errOut := rodaCtx(t, cancelado, "--dsn", url, "--csv", csvEm(t, a.String()+`,opec@radio-a.test,,casou`, b.String()+`,opec@radio-b.test,,casou`), "--aplicar")
	require.Equal(t, 130, codigo)
	require.Contains(t, errOut, "nada foi gravado")
	for _, id := range []uuid.UUID{a, b} {
		to, _ := paraDe(t, ctx, pool, id)
		require.Nil(t, to)
	}
}

// Falha no Commit: o banco pode ter gravado, então a mensagem não afirma "NADA
// foi gravado": diz que o resultado é incerto e que rodar de novo é seguro.
func TestExecuta_FalhaNoCommitDizResultadoIncerto(t *testing.T) {
	ctx, pool, url := bancoDeTeste(t)
	a := emissora(t, ctx, pool)
	orig := commita
	commita = func(ctx context.Context, tx pgx.Tx) error { return errors.New("conexão caiu") }
	t.Cleanup(func() { commita = orig })

	codigo, _, errOut := roda(t, "--dsn", url, "--csv", csvEm(t, a.String()+`,opec@radio-a.test,,casou`), "--aplicar")
	require.Equal(t, saiErro, codigo)
	require.Contains(t, errOut, "o resultado é incerto")
	require.Contains(t, errOut, "rodar de novo é seguro")
	require.NotContains(t, errOut, "NADA foi gravado")
}

// Erro do Postgres sobre uma linha traz o conteúdo dela no Detail: a saída só
// leva código e mensagem.
func TestDescreve_PostgresSemDetail(t *testing.T) {
	err := fmt.Errorf("x: %w", &pgconn.PgError{Code: "23514", Message: `new row violates check constraint "c"`, Detail: "Failing row contains (fulano@radio-a.test)"})
	s := descreve(err)
	require.Equal(t, `postgres 23514: new row violates check constraint "c"`, s)
	require.NotContains(t, s, "fulano")
	require.Equal(t, "contato inválido (valor omitido)", descreve(fmt.Errorf("%w: e-mail inválido: %q", catalog.ErrInvalidBillingContacts, "fulano@x")))
}
