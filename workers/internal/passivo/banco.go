package passivo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// campanha é uma campanha que entra no passivo.
type campanha struct {
	id            uuid.UUID
	nome, cliente string
	status        string
	inicio, fim   string // YYYY-MM-DD
}

// chaveTE: tipo × emissora (a célula sem o dia).
type chaveTE struct{ tipo, emissora uuid.UUID }

// chaveTED: tipo × emissora × dia.
type chaveTED struct {
	chaveTE
	dia string
}

// campanhasDoPassivo: as campanhas NÃO canceladas (E7: o déficit da cancelada
// está congelado no cancelamento) com alguma regra ou ajuste antes do corte —
// só elas podem ter célula com déficit antes dele. so != nil restringe a uma (a
// cancelada continua de fora).
func campanhasDoPassivo(ctx context.Context, pool *pgxpool.Pool, corte string, so *uuid.UUID) ([]campanha, error) {
	rows, err := pool.Query(ctx, `
SELECT c.id, c.name, COALESCE(cl.name, ''), c.status,
       to_char(c.start_date, 'YYYY-MM-DD'), to_char(c.end_date, 'YYYY-MM-DD')
FROM campaigns c
LEFT JOIN clients cl ON cl.id = c.client_id
WHERE c.status <> 'cancelada'
  AND ($2::uuid IS NULL OR c.id = $2::uuid)
  AND (EXISTS (SELECT 1 FROM distribution_rules r
                WHERE r.campaign_id = c.id AND r.start_date < $1::date)
    OR EXISTS (SELECT 1 FROM distribution_overrides o
                WHERE o.campaign_id = c.id AND o.for_date < $1::date))
ORDER BY lower(COALESCE(cl.name, '')), lower(c.name), c.id`, corte, so)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []campanha
	for rows.Next() {
		var c campanha
		if err := rows.Scan(&c.id, &c.nome, &c.cliente, &c.status, &c.inicio, &c.fim); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// celulasComDeficit: as células-dia da campanha com déficit e dia antes do
// corte, da daily_play_summary — a mesma fonte das telas de falha e da porta do
// hub. foraDoHorario é o out_slot cru da célula.
func celulasComDeficit(ctx context.Context, pool *pgxpool.Pool, camp uuid.UUID, corte string) ([]celula, error) {
	rows, err := pool.Query(ctx, `
SELECT dps.type_id, dps.station_id, COALESCE(mt.name, ''), COALESCE(s.name, ''),
       to_char(dps.for_date, 'YYYY-MM-DD'), dps.deficit::int, dps.out_slot::int
FROM daily_play_summary dps
JOIN stations s ON s.id = dps.station_id
LEFT JOIN material_types mt ON mt.id = dps.type_id
WHERE dps.campaign_id = $1
  AND dps.for_date < $2::date
  AND dps.deficit > 0
ORDER BY dps.for_date, lower(s.name), dps.station_id, dps.type_id`, camp, corte)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []celula
	for rows.Next() {
		var c celula
		if err := rows.Scan(&c.tipo, &c.emissora, &c.nomeTipo, &c.nomeEmissora,
			&c.dia, &c.deficit, &c.foraDoHorario); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// regrasDaCampanha: as regras por tipo × emissora, na ordem de criação.
func regrasDaCampanha(ctx context.Context, pool *pgxpool.Pool, camp uuid.UUID) (map[chaveTE][]regra, error) {
	rows, err := pool.Query(ctx, `
SELECT r.type_id, r.station_ids,
       to_char(r.start_date, 'YYYY-MM-DD'), to_char(r.end_date, 'YYYY-MM-DD'),
       r.weekday_mask,
       EXTRACT(EPOCH FROM r.time_start)::int, EXTRACT(EPOCH FROM r.time_end)::int,
       r.material_ids
FROM distribution_rules r
WHERE r.campaign_id = $1
ORDER BY r.created_at, r.id`, camp)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[chaveTE][]regra{}
	for rows.Next() {
		var tipo uuid.UUID
		var emissoras []uuid.UUID
		var r regra
		if err := rows.Scan(&tipo, &emissoras, &r.inicio, &r.fim, &r.mascara,
			&r.faixa.ini, &r.faixa.fim, &r.materiais); err != nil {
			return nil, err
		}
		for _, e := range emissoras {
			k := chaveTE{tipo: tipo, emissora: e}
			out[k] = append(out[k], r)
		}
	}
	return out, rows.Err()
}

// ajustesDaCampanha: a faixa de cada override antes do corte.
func ajustesDaCampanha(ctx context.Context, pool *pgxpool.Pool, camp uuid.UUID, corte string) (map[chaveTED]faixa, error) {
	rows, err := pool.Query(ctx, `
SELECT o.type_id, o.station_id, to_char(o.for_date, 'YYYY-MM-DD'),
       EXTRACT(EPOCH FROM o.time_start)::int, EXTRACT(EPOCH FROM o.time_end)::int
FROM distribution_overrides o
WHERE o.campaign_id = $1 AND o.for_date < $2::date`, camp, corte)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[chaveTED]faixa{}
	for rows.Next() {
		var k chaveTED
		var f faixa
		if err := rows.Scan(&k.tipo, &k.emissora, &k.dia, &f.ini, &f.fim); err != nil {
			return nil, err
		}
		out[k] = f
	}
	return out, rows.Err()
}

// vinculadosDaCampanha: por tipo × emissora, os materiais da campanha
// vinculados àquela emissora (campaign_materials.target_stations), do mais
// antigo ao mais novo — o mesmo vínculo que o CreateManual confere.
func vinculadosDaCampanha(ctx context.Context, pool *pgxpool.Pool, camp uuid.UUID) (map[chaveTE][]uuid.UUID, error) {
	rows, err := pool.Query(ctx, `
SELECT m.type_id, s.station_id, m.id
FROM campaign_materials cm
JOIN materials m ON m.id = cm.material_id
CROSS JOIN LATERAL unnest(cm.target_stations) AS s(station_id)
WHERE cm.campaign_id = $1 AND m.type_id IS NOT NULL
ORDER BY m.created_at, m.id`, camp)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[chaveTE][]uuid.UUID{}
	for rows.Next() {
		var k chaveTE
		var m uuid.UUID
		if err := rows.Scan(&k.tipo, &k.emissora, &m); err != nil {
			return nil, err
		}
		out[k] = append(out[k], m)
	}
	return out, rows.Err()
}

// celulasJaLancadas: as células-dia da campanha (antes do corte) que já têm
// manual do passivo (a Nota), com o motivo de pulada de cada uma — alguma delas
// fora de in_slot na projeção desta campanha (motivoAnomaliaAnterior), ou todas
// in_slot (motivoNaoFechouAntes). O Lanca só consulta o mapa para as células
// que ainda têm déficit: manual do passivo + déficit é o rastro de uma ANOMALIA
// de execução anterior (a célula não fechou), e gravar de novo empilharia
// manuais além do déficit a cada execução. A célula que fechou não tem déficit
// e nem chega a ser planejada.
func celulasJaLancadas(ctx context.Context, pool *pgxpool.Pool, camp uuid.UUID, corte string) (map[chaveTED]string, error) {
	rows, err := pool.Query(ctx, `
SELECT m.type_id, d.station_id,
       to_char((d.detected_at AT TIME ZONE 'America/Sao_Paulo')::date, 'YYYY-MM-DD'),
       bool_or(dc.category <> 'in_slot')
FROM detections d
JOIN detection_campaigns dc
  ON dc.detection_id = d.id AND dc.detected_at = d.detected_at AND dc.campaign_id = d.campaign_id
JOIN materials m ON m.id = d.commercial_id
WHERE d.campaign_id = $1
  AND d.manual_at IS NOT NULL
  AND d.manual_note = $2
  AND d.detected_at < ($3::date + time '00:00') AT TIME ZONE 'America/Sao_Paulo'
  AND m.type_id IS NOT NULL
GROUP BY 1, 2, 3`, camp, Nota, corte)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[chaveTED]string{}
	for rows.Next() {
		var k chaveTED
		var foraDeInSlot bool
		if err := rows.Scan(&k.tipo, &k.emissora, &k.dia, &foraDeInSlot); err != nil {
			return nil, err
		}
		out[k] = motivoNaoFechouAntes
		if foraDeInSlot {
			out[k] = motivoAnomaliaAnterior
		}
	}
	return out, rows.Err()
}

// tocadasDaCelula: o detected_at de toda tocada já gravada na célula-dia, na
// projeção desta campanha (qualquer categoria e estado: o desvia só quer não
// cair no mesmo segundo de nenhuma).
func tocadasDaCelula(ctx context.Context, pool *pgxpool.Pool, camp uuid.UUID, c celula) ([]time.Time, error) {
	rows, err := pool.Query(ctx, `
SELECT dc.detected_at
FROM detection_campaigns dc
JOIN detections d ON d.id = dc.detection_id AND d.detected_at = dc.detected_at
JOIN materials m ON m.id = dc.commercial_id
WHERE dc.campaign_id = $1
  AND m.type_id = $2
  AND d.station_id = $3
  AND dc.detected_at >= ($4::date + time '00:00') AT TIME ZONE 'America/Sao_Paulo'
  AND dc.detected_at <  ($4::date + 1 + time '00:00') AT TIME ZONE 'America/Sao_Paulo'
  AND d.detected_at  >= ($4::date + time '00:00') AT TIME ZONE 'America/Sao_Paulo'
  AND d.detected_at  <  ($4::date + 1 + time '00:00') AT TIME ZONE 'America/Sao_Paulo'`,
		camp, c.tipo, c.emissora, c.dia)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var q time.Time
		if err := rows.Scan(&q); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// estadoDaCelula relê a célula-dia AGORA, logo antes de gravá-la: o déficit e o
// out_slot. O planejamento leu a campanha inteira no começo; até a vez desta
// célula, uma automática (ou uma manual da tela) pode ter entrado nela, e gravar
// o déficit velho rebaixaria uma in_slot a bonus. Relida de novo depois das
// manuais: déficit ≠ 0 ali é a célula que não fechou (ANOMALIA). Pela
// daily_play_summary_for de um dia e uma campanha (a função empurra o recorte
// para dentro; a view não).
func estadoDaCelula(ctx context.Context, pool *pgxpool.Pool, camp uuid.UUID, c celula) (deficit, foraDoHorario int, err error) {
	err = pool.QueryRow(ctx, `
SELECT COALESCE(SUM(deficit), 0)::int, COALESCE(SUM(out_slot), 0)::int
FROM daily_play_summary_for($1::date, $1::date, ARRAY[$2::uuid])
WHERE type_id = $3 AND station_id = $4`, c.dia, camp, c.tipo, c.emissora).Scan(&deficit, &foraDoHorario)
	return deficit, foraDoHorario, err
}

// deficitAntesDoCorte: o déficit que sobra na campanha antes do corte.
func deficitAntesDoCorte(ctx context.Context, pool *pgxpool.Pool, camp uuid.UUID, corte string) (int, error) {
	var n int
	err := pool.QueryRow(ctx, `
SELECT COALESCE(SUM(deficit), 0)::int FROM daily_play_summary
WHERE campaign_id = $1 AND for_date < $2::date`, camp, corte).Scan(&n)
	return n, err
}

// ConfereCampanha: a --campanha tem de existir e, no lançamento, não pode estar
// cancelada (E7: o déficit da cancelada está congelado no cancelamento). Sem
// isso o comando saía 0 com um relatório vazio, como se não houvesse passivo. No
// --desfazer (aceitaCancelada) a cancelada vale: o que foi lançado sai mesmo
// que a campanha tenha sido cancelada depois.
func ConfereCampanha(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, aceitaCancelada bool) error {
	var status string
	err := pool.QueryRow(ctx, `SELECT status FROM campaigns WHERE id = $1`, id).Scan(&status)
	switch {
	case errors.Is(err, pgx.ErrNoRows) && aceitaCancelada:
		return fmt.Errorf("--campanha %s: campanha não encontrada", id)
	case errors.Is(err, pgx.ErrNoRows) || (err == nil && status == "cancelada" && !aceitaCancelada):
		return fmt.Errorf("--campanha %s: campanha não encontrada ou cancelada: fora do escopo do passivo", id)
	case err != nil:
		return fmt.Errorf("conferir --campanha: %w", err)
	}
	return nil
}

// ConfereAtor: o --ator tem de ser um admin ativo — é quem fica em manual_by de
// cada manual do passivo (a FK aceitaria qualquer usuário; a regra é nossa).
func ConfereAtor(ctx context.Context, pool *pgxpool.Pool, ator uuid.UUID) error {
	var ok bool
	if err := pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM users
                WHERE id = $1 AND role = 'admin' AND is_active AND deleted_at IS NULL)`, ator).Scan(&ok); err != nil {
		return fmt.Errorf("conferir --ator: %w", err)
	}
	if !ok {
		return fmt.Errorf("--ator %s não é um admin ativo do E-monitor", ator)
	}
	return nil
}
