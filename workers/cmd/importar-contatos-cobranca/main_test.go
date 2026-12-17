package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLeOpcoes(t *testing.T) {
	op, err := leOpcoes([]string{"--dsn", "postgres://x", "--csv", "/tmp/r.csv"})
	require.NoError(t, err)
	require.Equal(t, opcoes{DSN: "postgres://x", CSV: "/tmp/r.csv"}, op)

	op, err = leOpcoes([]string{"--dsn", "x", "--csv", "r.csv", "--aplicar"})
	require.NoError(t, err)
	require.True(t, op.Aplicar)

	t.Setenv("DATABASE_URL", "postgres://do-ambiente")
	op, err = leOpcoes([]string{"--csv", "r.csv"})
	require.NoError(t, err)
	require.Equal(t, "postgres://do-ambiente", op.DSN)

	_, err = leOpcoes([]string{"--dsn", "x"})
	require.ErrorContains(t, err, "--csv")
	_, err = leOpcoes([]string{"--dsn", "x", "--csv", "r.csv", "sobra"})
	require.ErrorContains(t, err, "argumento inesperado")
	t.Setenv("DATABASE_URL", "")
	_, err = leOpcoes([]string{"--csv", "r.csv"})
	require.ErrorContains(t, err, "DATABASE_URL")
}
