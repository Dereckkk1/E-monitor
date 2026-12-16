package main

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestLeOpcoes_PadraoEEnsaio(t *testing.T) {
	op, dsn, err := leOpcoes([]string{"--dsn", "postgres://x"})
	require.NoError(t, err)
	require.Equal(t, "postgres://x", dsn)
	require.Equal(t, "2026-09-01", op.Corte)
	require.False(t, op.Aplicar)
	require.False(t, op.Desfazer)
	require.Nil(t, op.So)
	require.Equal(t, 200, op.Lote)
	require.Equal(t, 200*time.Millisecond, op.Pausa)
}

func TestLeOpcoes_DsnDoAmbiente(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://do-ambiente")
	_, dsn, err := leOpcoes(nil)
	require.NoError(t, err)
	require.Equal(t, "postgres://do-ambiente", dsn)

	t.Setenv("DATABASE_URL", "")
	_, _, err = leOpcoes(nil)
	require.ErrorContains(t, err, "DATABASE_URL")
}

func TestLeOpcoes_AplicarExigeAtor(t *testing.T) {
	_, _, err := leOpcoes([]string{"--dsn", "x", "--aplicar"})
	require.ErrorContains(t, err, "--ator")

	ator := uuid.New()
	op, _, err := leOpcoes([]string{"--dsn", "x", "--aplicar", "--ator", ator.String()})
	require.NoError(t, err)
	require.True(t, op.Aplicar)
	require.Equal(t, ator, op.Ator)

	// Desfazer não grava manual: não precisa de ator.
	op, _, err = leOpcoes([]string{"--dsn", "x", "--desfazer", "--aplicar"})
	require.NoError(t, err)
	require.True(t, op.Desfazer)
	require.True(t, op.Aplicar)
}

func TestLeOpcoes_Campanha(t *testing.T) {
	id := uuid.New()
	op, _, err := leOpcoes([]string{"--dsn", "x", "--campanha", id.String()})
	require.NoError(t, err)
	require.NotNil(t, op.So)
	require.Equal(t, id, *op.So)
}

func TestLeOpcoes_Recusas(t *testing.T) {
	for nome, args := range map[string][]string{
		"corte fora do formato":                              {"--dsn", "x", "--corte", "01/09/2026"},
		"corte depois de 01/09/2026 (a nota diz esse corte)": {"--dsn", "x", "--corte", "2026-09-02"},
		"campanha não é uuid":                                {"--dsn", "x", "--campanha", "uma-campanha"},
		"ator não é uuid":                                    {"--dsn", "x", "--aplicar", "--ator", "fulano"},
		"lote zero":                                          {"--dsn", "x", "--lote", "0"},
		"pausa negativa":                                     {"--dsn", "x", "--pausa", "-1s"},
		"argumento solto":                                    {"--dsn", "x", "aplicar"},
	} {
		t.Run(nome, func(t *testing.T) {
			_, _, err := leOpcoes(args)
			require.Error(t, err)
		})
	}
}

// No --desfazer o --ator é filtro (só as manuais dele) e não é obrigatório.
func TestLeOpcoes_AtorNoDesfazerEFiltro(t *testing.T) {
	ator := uuid.New()
	op, _, err := leOpcoes([]string{"--dsn", "x", "--desfazer", "--aplicar", "--ator", ator.String()})
	require.NoError(t, err)
	require.True(t, op.Desfazer)
	require.Equal(t, ator, op.Ator)
}

// Corte ANTES de 01/09/2026 pode (recortar um pedaço); depois, não: a nota
// gravada em cada manual diz "corte de 01/09/2026".
func TestLeOpcoes_CorteAteOPrimeiroDeSetembro(t *testing.T) {
	for _, corte := range []string{"2026-09-01", "2026-08-15"} {
		op, _, err := leOpcoes([]string{"--dsn", "x", "--corte", corte})
		require.NoError(t, err, corte)
		require.Equal(t, corte, op.Corte)
	}
	_, _, err := leOpcoes([]string{"--dsn", "x", "--corte", "2026-09-02"})
	require.ErrorContains(t, err, "01/09/2026")
}

// No primeiro sinal (o ctx do comando cancelado) os sinais voltam ao padrão do
// Go: o segundo Ctrl-C mata o processo na hora. O envio de um sinal de verdade
// não se testa daqui (Windows); o que se prova é que o stop é chamado quando o
// ctx cancela, e só então.
func TestSegundoSinalMata_SoltaOsSinaisNoPrimeiro(t *testing.T) {
	ctx, primeiro := context.WithCancel(context.Background())
	defer primeiro()
	soltou := make(chan struct{})
	segundoSinalMata(ctx, func() { close(soltou) })
	select {
	case <-soltou:
		t.Fatal("soltou os sinais antes do primeiro")
	case <-time.After(50 * time.Millisecond):
	}
	primeiro()
	select {
	case <-soltou:
	case <-time.After(5 * time.Second):
		t.Fatal("o primeiro sinal não devolveu os sinais ao padrão")
	}
}
