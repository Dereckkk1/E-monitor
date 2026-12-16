package passivo

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// seguraTrava pega a trava do passivo numa conexão à parte, como faria outra
// execução viva (o processo órfão de um `exec -T`, por exemplo). Devolve a
// função que a solta; o Cleanup solta também (o pool.Close do teste espera
// todas as conexões voltarem).
func seguraTrava(t *testing.T, w *mundo) func() {
	t.Helper()
	conn, err := w.pool.Acquire(w.ctx)
	require.NoError(t, err)
	var ok bool
	if err := conn.QueryRow(w.ctx,
		`SELECT pg_try_advisory_lock(hashtextextended($1::text, 0))`, chaveTrava).Scan(&ok); err != nil || !ok {
		conn.Release()
		require.NoError(t, err)
		require.True(t, ok, "a trava devia estar livre")
	}
	var uma sync.Once
	solta := func() {
		uma.Do(func() {
			conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtextextended($1::text, 0))`, chaveTrava)
			conn.Release()
		})
	}
	t.Cleanup(solta)
	return solta
}

// contaManuais conta sem require: roda dentro do require.Eventually, que chama a
// condição em outra goroutine.
func (w *mundo) contaManuais() int {
	var n int
	if err := w.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM detections WHERE campaign_id = $1 AND manual_note = $2`, w.camp, Nota).Scan(&n); err != nil {
		return -1
	}
	return n
}

// Com outra execução viva, o --aplicar (lançar ou desfazer) recusa antes de
// gravar; o ensaio não pega a trava e roda; solta a trava, o --aplicar grava e,
// no fim, devolve a trava.
func TestTrava_OutraExecucaoVivaRecusaOAplicar(t *testing.T) {
	w := montaMundo(t)
	aplicar := Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 200}
	solta := seguraTrava(t, w)

	_, err := Lanca(w.ctx, w.pool, aplicar, io.Discard)
	require.ErrorIs(t, err, ErrOutraExecucao)
	require.ErrorContains(t, err, "outra execução do passivo em andamento")
	require.Zero(t, w.manuaisDoPassivo(t), "recusou antes de gravar")

	_, err = Desfaz(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", Desfazer: true, Aplicar: true, So: &w.camp, Lote: 200}, io.Discard)
	require.ErrorIs(t, err, ErrOutraExecucao)

	ensaio, err := Lanca(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", So: &w.camp, Lote: 200}, io.Discard)
	require.NoError(t, err, "o ensaio não grava e não pega a trava")
	require.Equal(t, 5, ensaio[0].aCriar)

	solta()
	res, err := Lanca(w.ctx, w.pool, aplicar, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 5, res[0].criadas)
	seguraTrava(t, w)() // o Lanca devolveu a trava no fim
}

// Duas execuções ao mesmo tempo: a segunda recusa sem gravar nada enquanto a
// primeira está viva (parada na pausa entre lotes); o Ctrl-C da primeira solta a
// trava, e a seguinte termina o que faltava sem passar do déficit.
func TestTrava_DuasExecucoesAoMesmoTempo(t *testing.T) {
	w := montaMundo(t)
	ctxA, cancelA := context.WithCancel(w.ctx)
	defer cancelA()
	fim := make(chan error, 1)
	go func() {
		_, err := Lanca(ctxA, w.pool, Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp,
			Lote: 1, Pausa: time.Hour}, io.Discard)
		fim <- err
	}()
	require.Eventually(t, func() bool { return w.contaManuais() == 1 }, 10*time.Second, 20*time.Millisecond,
		"a primeira grava uma manual e para na pausa")

	aplicar := Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 200}
	_, err := Lanca(w.ctx, w.pool, aplicar, io.Discard)
	require.ErrorIs(t, err, ErrOutraExecucao)
	_, err = Desfaz(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", Desfazer: true, Aplicar: true, So: &w.camp, Lote: 200}, io.Discard)
	require.ErrorIs(t, err, ErrOutraExecucao)
	require.Equal(t, 1, w.manuaisDoPassivo(t), "a segunda não gravou nem apagou nada")

	cancelA()
	select {
	case err := <-fim:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(10 * time.Second):
		t.Fatal("a primeira não parou com o Ctrl-C")
	}

	res, err := Lanca(w.ctx, w.pool, aplicar, io.Discard)
	require.NoError(t, err, "o Ctrl-C soltou a trava")
	require.Equal(t, 4, res[0].criadas, "só o que faltava")
	require.Equal(t, 5, w.manuaisDoPassivo(t))
	require.Zero(t, w.deficit(t, w.stA, "2026-08-30"))
	require.Zero(t, w.deficit(t, w.stA, "2026-08-31"))
	require.Zero(t, w.deficit(t, w.stB, "2026-08-20"))
}
