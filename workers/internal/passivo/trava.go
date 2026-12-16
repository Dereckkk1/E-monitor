package passivo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// chaveTrava é o texto do advisory lock de SESSÃO que deixa uma execução só do
// passivo por vez, no banco inteiro. Lançar e desfazer disputam a MESMA chave.
// Duas execuções ao mesmo tempo (o processo órfão de um `exec -T` que caiu e a
// nova) leem o mesmo déficit e gravam o dobro: a manual a mais toma a vaga da
// automática in_slot e a rebaixa a bonus (medido na revisão: déficit 90 → 125
// manuais, 6 automáticas rebaixadas).
const chaveTrava = "passivo-plataforma-anterior"

// ErrOutraExecucao: a trava está com outra execução viva. Nada foi gravado.
var ErrOutraExecucao = errors.New("outra execução do passivo em andamento (a trava do banco está ocupada): " +
	"nada foi gravado nem apagado; confira o processo vivo antes de rodar de novo")

// trava pega uma conexão SÓ dela e, nela, pg_try_advisory_lock da chaveTrava —
// de sessão, segurada até solta() (que o chamador adia para o fim, com erro ou
// sem). Sem a trava, ErrOutraExecucao. A conexão sai do pool enquanto isso: o
// lock de sessão mora nela.
//
// solta() não usa o ctx do chamador: depois de um Ctrl-C ele já está cancelado
// e o unlock não sairia. Se o unlock falhar, a conexão é FECHADA em vez de
// devolvida ao pool — o lock de sessão morre com ela, nunca fica preso numa
// conexão reaproveitada.
func trava(ctx context.Context, pool *pgxpool.Pool) (solta func(), err error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("conexão da trava do passivo: %w", err)
	}
	var ok bool
	if err := conn.QueryRow(ctx,
		`SELECT pg_try_advisory_lock(hashtextextended($1::text, 0))`, chaveTrava).Scan(&ok); err != nil {
		conn.Release()
		return nil, fmt.Errorf("trava do passivo: %w", err)
	}
	if !ok {
		conn.Release()
		return nil, ErrOutraExecucao
	}
	return func() {
		bg, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var solto bool
		if err := conn.QueryRow(bg,
			`SELECT pg_advisory_unlock(hashtextextended($1::text, 0))`, chaveTrava).Scan(&solto); err != nil || !solto {
			conn.Conn().Close(bg)
		}
		conn.Release()
	}, nil
}
