package passivo

import (
	"context"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Avisos são as consultas prévias sobre o escopo inteiro que o relatório mostra
// no TOPO, antes das campanhas: o que o plano de uma célula não enxerga e que
// pede decisão ANTES do --aplicar.
type Avisos struct {
	fim2400 []fim2400
}

// fim2400 é uma campanha do escopo com regra ou ajuste, antes do corte, que
// termina em 24:00. A rota REST de regras aceita "24:00"; o settleCellDay lê
// time_end::text com time.Parse("15:04:05"), falha calado e fica com 00:00 — a
// faixa vira [início − 15 min, 00:15] (bug de fora do passivo). O plano pula as
// células dessas faixas (motivoFim2400); o aviso diz quantas são e onde, para
// consertar o fim (23:59) antes e cobri-las.
type fim2400 struct {
	campanha
	regras, ajustes int
}

// ConsultaAvisos roda as consultas prévias no escopo do pedido (as mesmas
// campanhas do Lanca: não canceladas, com regra ou ajuste antes do corte, ou só
// a do --campanha). Só lê.
func ConsultaAvisos(ctx context.Context, pool *pgxpool.Pool, op Opcoes) (Avisos, error) {
	camps, err := campanhasDoPassivo(ctx, pool, op.Corte, op.So)
	if err != nil {
		return Avisos{}, fmt.Errorf("campanhas: %w", err)
	}
	if len(camps) == 0 {
		return Avisos{}, nil
	}
	ids := make([]uuid.UUID, len(camps))
	porID := make(map[uuid.UUID]campanha, len(camps))
	for i, c := range camps {
		ids[i] = c.id
		porID[c.id] = c
	}
	rows, err := pool.Query(ctx, `
SELECT x.id,
       (SELECT count(*) FROM distribution_rules r
         WHERE r.campaign_id = x.id AND r.start_date < $2::date AND r.time_end = TIME '24:00')::int,
       (SELECT count(*) FROM distribution_overrides o
         WHERE o.campaign_id = x.id AND o.for_date < $2::date AND o.time_end = TIME '24:00')::int
FROM unnest($1::uuid[]) WITH ORDINALITY AS x(id, ordem)
ORDER BY x.ordem`, ids, op.Corte)
	if err != nil {
		return Avisos{}, fmt.Errorf("faixas que terminam em 24:00: %w", err)
	}
	defer rows.Close()
	var av Avisos
	for rows.Next() {
		var id uuid.UUID
		var f fim2400
		if err := rows.Scan(&id, &f.regras, &f.ajustes); err != nil {
			return Avisos{}, err
		}
		if f.regras+f.ajustes > 0 {
			f.campanha = porID[id]
			av.fim2400 = append(av.fim2400, f)
		}
	}
	return av, rows.Err()
}

// imprime escreve os avisos (nada, se não há nenhum).
func (av Avisos) imprime(w io.Writer) {
	if len(av.fim2400) == 0 {
		return
	}
	var regras, ajustes int
	for _, f := range av.fim2400 {
		regras += f.regras
		ajustes += f.ajustes
	}
	fmt.Fprintf(w, "\nAVISO: %d regra(s) e %d ajuste(s) terminam em 24:00 em %d campanha(s) do escopo (antes do corte).\n",
		regras, ajustes, len(av.fim2400))
	fmt.Fprintln(w, "  O categorizador lê 24:00 como 00:00: as células dessas faixas vão para as puladas (gravar nelas poria a")
	fmt.Fprintln(w, "  manual out_slot e rebaixaria as automáticas da célula). Para cobri-las: troque o fim para 23:59 na tela da")
	fmt.Fprintln(w, "  campanha, rode o ensaio de novo e fale com o Dereck.")
	for _, f := range av.fim2400 {
		fmt.Fprintf(w, "  · %s · %s · %s: %d regra(s), %d ajuste(s)\n", f.cliente, f.nome, f.id, f.regras, f.ajustes)
	}
}
