package passivo

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// Banco travado na célula em curso (a revisão reproduziu: com o Ctrl-C já dado,
// o Lanca ficou preso 8 s, até o lock ser solto — a célula rodava sem
// cancelamento e sem limite). Outra conexão pega LOCK TABLE detections IN SHARE
// MODE logo depois da primeira manual de A 30/08: a segunda manual da célula
// espera o lock. Com o limite da célula (curto aqui, 2 min no comando), o Lanca
// sai com erro claro em vez de ficar preso — com ou sem Ctrl-C —, o erro diz
// que a célula ficou pela metade, e a reexecução pula a célula como ANOMALIA.
func TestLanca_CelulaPresaNoBancoSaiPeloLimite(t *testing.T) {
	for _, caso := range []struct {
		nome  string
		ctrlC bool
	}{{"sem Ctrl-C", false}, {"com o Ctrl-C já dado", true}} {
		t.Run(caso.nome, func(t *testing.T) {
			w := montaMundo(t)
			outra, err := pgx.Connect(w.ctx, os.Getenv("TEST_DATABASE_URL"))
			require.NoError(t, err)
			t.Cleanup(func() { outra.Close(context.Background()) })
			ctx, cancela := context.WithCancel(w.ctx)
			defer cancela()

			var trava pgx.Tx
			travou := make(chan struct{})
			// Linhas de progresso (Lote 1): B 20/08 (1), A 30/08 (2, 3).
			g := &naLinha{n: 2, f: func() {
				var err error
				trava, err = outra.Begin(w.ctx)
				if err == nil {
					_, err = trava.Exec(w.ctx, `LOCK TABLE detections IN SHARE MODE`)
				}
				if err != nil {
					panic(err)
				}
				close(travou)
				if caso.ctrlC {
					cancela()
				}
			}}
			const limite = time.Second
			op := Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 1, limiteCelula: limite}

			fim := make(chan error, 1)
			inicio := time.Now()
			go func() {
				_, err := Lanca(ctx, w.pool, op, g)
				fim <- err
			}()
			select {
			case err = <-fim:
			case <-time.After(15 * time.Second):
				<-travou
				require.NoError(t, trava.Rollback(w.ctx))
				<-fim
				t.Fatal("o Lanca ficou preso com o banco travado (só saiu depois de soltar o lock)")
			}
			require.NoError(t, trava.Rollback(w.ctx))
			t.Logf("saiu em %s: %v", time.Since(inicio).Round(10*time.Millisecond), err)

			require.Error(t, err)
			require.ErrorIs(t, err, context.DeadlineExceeded, "o limite da célula, não o Ctrl-C")
			require.ErrorIs(t, err, ErrCelulaPelaMetade)
			require.ErrorContains(t, err, "2026-08-30")
			require.ErrorContains(t, err, "1 de 2 manuais da célula gravadas")
			require.ErrorContains(t, err, "passou do limite de 1s")
			require.Equal(t, caso.ctrlC, errors.Is(ctx.Err(), context.Canceled))
			require.Equal(t, 2, w.manuaisDoPassivo(t), "B 20/08 e a primeira de A 30/08; a presa não entrou")

			// Reexecução, com o banco solto: a célula pela metade fica para alguém
			// olhar; o resto continua.
			res, err := Lanca(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 200}, io.Discard)
			require.NoError(t, err)
			require.Equal(t, 2, res[0].criadas, "só A 31/08")
			require.Equal(t, []string{"2026-08-30"}, puladasPorMotivo(res[0], w.stA, motivoNaoFechouAntes))
			agora, antes, desatualizadas := Anomalias(res)
			require.Equal(t, [3]int{0, 1, 0}, [3]int{agora, antes, desatualizadas})
			require.Equal(t, 1, w.manuaisNaCelula(t, w.stA, "2026-08-30"), "nenhuma manual a mais na célula pela metade")
		})
	}
}
