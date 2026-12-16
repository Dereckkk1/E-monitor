// Package assertiveness mede a assertividade da plataforma: de tudo que
// veiculou, quanto o matcher pegou sozinho vs quanto um operador teve que
// digitar na mão depois.
//
// LIMITE DA MÉTRICA, e é importante: ela só enxerga o miss que alguém
// REPORTOU. Se a emissora não mandou comprovante e ninguém digitou, o miss
// fica invisível e o número sai otimista. Isto é "assertividade contra o que
// foi reclamado" — que é o que o cliente sente —, não recall absoluto. Por
// isso a UI nunca deve mostrar o percentual sozinho: sem o volume de manuais
// ao lado, um time que parou de digitar é indistinguível de um matcher
// perfeito.
//
// A definição canônica dos baldes vive em scripts/sql/assertividade.sql, que é
// a ferramenta de verificação ad-hoc. Este arquivo é a fonte que alimenta a
// tabela; quando alguém desconfiar do card, roda o script e compara.
package assertiveness

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"radiocheck/internal/calendar"
)

const (
	// Folga aplicada nas duas pontas da janela de down: tolera o intervalo
	// entre o stream cair de fato e o worker registrar o evento.
	graceSeconds = 120
	// Janela (minutos, para cada lado) que casa uma manual com uma detecção
	// automática do MESMO material na MESMA emissora. Casou = redigitação.
	// Aumentar demais passa a casar tocadas legítimas distintas do mesmo spot.
	dupMinutes = 5
)

// PlatformCutoff é o corte da plataforma anterior (spec do hub
// 2026-12-15-cs-falhas-a-confirmar-design §4.3): até 01/09/2026 a operação
// conferia a veiculação em outra plataforma, e o déficit daquele período foi
// lançado à mão de uma vez (cmd/passivo-plataforma-anterior). Manual com
// detected_at antes disto é desculpada (before_cutoff), antes de todos os
// outros baldes. Espelhado em scripts/sql/assertividade.sql (\set cutoff).
var PlatformCutoff = time.Date(2026, time.September, 1, 0, 0, 0, 0, calendar.BR)

type Repo struct {
	pool *pgxpool.Pool
	// cutoff é o PlatformCutoff. Só os testes o trocam (semCorte): o cenário
	// dos outros baldes é de julho/2026, antes do corte.
	cutoff time.Time
}

func New(pool *pgxpool.Pool) *Repo { return &Repo{pool: pool, cutoff: PlatformCutoff} }

// Recompute apaga e regrava as linhas de [from, to] (inclusive, dias locais
// America/Sao_Paulo). É idempotente de propósito: manual de uma tocada do dia 3
// costuma ser digitada dia 20, então o job recomputa uma janela larga a cada
// execução em vez de gravar só o dia anterior — senão o número congela errado.
func (r *Repo) Recompute(ctx context.Context, from, to time.Time) (int64, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx,
		`DELETE FROM assertiveness_daily WHERE for_date >= $1::date AND for_date <= $2::date`,
		from, to); err != nil {
		return 0, fmt.Errorf("delete window: %w", err)
	}

	tag, err := tx.Exec(ctx, insertSQL, from, to, graceSeconds, dupMinutes, r.cutoff)
	if err != nil {
		return 0, fmt.Errorf("insert window: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// insertSQL espelha scripts/sql/assertividade.sql. A precedência dos baldes
// importa, e cada um só é testado se nenhum anterior pegou a manual:
//
//  0. before_cutoff   — detected_at antes do PlatformCutoff ($5): plataforma
//     anterior. Primeiro de todos: nenhuma regra abaixo diz algo sobre o
//     período em que a conferência era em outra plataforma
//  1. duplicate       — já detectada sozinha em ±5 min; operador redigitou
//  2. no_fingerprint  — o material não estava no índice na hora da tocada
//  3. stream_down     — a tocada cai numa janela de down da emissora
//  4. unmonitored     — nenhum sinal da emissora no dia (ambíguo)
//  5. live_read       — material do tipo "Ao vivo": a locução muda a cada leitura
//  6. not_linked      — emissora fora da campanha ou do vínculo do material:
//     o worker só carrega o que está vinculado, então nem procurava
//  7. other_material  — outro material do mesmo cliente detectado (aprovado) na
//     emissora em ±5 min: no ar tocou outro spot, e a manual contaria a mesma
//     tocada duas vezes
//  8. station_silent  — a emissora deu sinal, mas não teve NENHUMA detecção
//     automática aprovada no dia: o stream estava com outro conteúdo ou parado
//     (ambíguo: um worker cego o dia inteiro também cai aqui)
//  9. never_matched   — o material nunca foi detectado nessa emissora no mês:
//     a emissora toca uma versão diferente do master (ambíguo pelo mesmo motivo)
//  10. miss           — o resto: o detector devia ter pegado
//
// 6 a 9 nasceram da revisão das 417 falhas de nov/2026, uma por uma
// (docs/features/assertiveness-metric.md). 6 lê o vínculo no estado ATUAL — o
// banco não guarda a história da lista de emissoras do material.
//
// A unidade é a linha de detection_campaigns (projeção canônica), não
// detections.campaign_id: é o que a grade, o /insights e os relatórios leem,
// então os números batem com as telas.
const insertSQL = `
WITH bounds AS (
    SELECT ($1::date + time '00:00')       AT TIME ZONE 'America/Sao_Paulo' AS ts_from,
           (($2::date + 1) + time '00:00') AT TIME ZONE 'America/Sao_Paulo' AS ts_to,
           -- meses civis inteiros que cobrem a janela: never_matched olha o mês
           -- da tocada inteiro, mesmo quando a janela começa no meio dele
           (date_trunc('month', $1::date)::date + time '00:00')
               AT TIME ZONE 'America/Sao_Paulo' AS ts_mfrom,
           ((date_trunc('month', $2::date) + INTERVAL '1 month')::date + time '00:00')
               AT TIME ZONE 'America/Sao_Paulo' AS ts_mto
),
down AS (
    -- Fim da janela, nesta ordem: duration_seconds quando existe; senão o
    -- próximo evento 'up' da emissora; senão agora. E nunca depois de agora.
    --
    -- O fallback em NOW() sozinho é armadilha: um down que ficou ABERTO (sem
    -- duration e sem 'up' subsequente) teria janela crescendo pra sempre e
    -- passaria a "perdoar" todos os meses seguintes. O erro cai justamente no
    -- lado perigoso — infla a assertividade. Medido: num restore de prod isso
    -- dobrava o balde stream_down de julho (36 -> 77).
    SELECT h.station_id,
           tstzrange(
             h.event_at - ($3 * INTERVAL '1 second'),
             LEAST(
               COALESCE(
                 h.event_at + (h.duration_seconds * INTERVAL '1 second'),
                 (SELECT MIN(u.event_at) FROM stream_health_events u
                   WHERE u.station_id = h.station_id
                     AND u.event_type = 'up'
                     AND u.event_at > h.event_at),
                 NOW()),
               NOW()
             ) + ($3 * INTERVAL '1 second'),
             '[]') AS win
    FROM stream_health_events h, bounds b
    WHERE h.event_type = 'down'
      -- alarga a leitura pra pegar down que começou antes da janela e atravessou
      AND h.event_at >= b.ts_from - INTERVAL '2 days'
      AND h.event_at <  b.ts_to
),
sig AS (
    -- "essa emissora deu algum sinal de vida neste dia?"
    SELECT station_id, day FROM (
        SELECT d.station_id, (d.detected_at AT TIME ZONE 'America/Sao_Paulo')::date AS day
        FROM detections d, bounds b
        WHERE d.detected_at >= b.ts_from AND d.detected_at < b.ts_to
          AND d.manual_at IS NULL
        UNION
        SELECT h.station_id, (h.event_at AT TIME ZONE 'America/Sao_Paulo')::date
        FROM stream_health_events h, bounds b
        WHERE h.event_at >= b.ts_from AND h.event_at < b.ts_to
    ) x GROUP BY 1, 2
),
auto_ok AS (
    -- automáticas APROVADAS dos meses inteiros da janela, na mesma unidade do
    -- card (detection_campaigns). Base de station_silent e never_matched.
    SELECT DISTINCT d.station_id, dc.commercial_id,
           (d.detected_at AT TIME ZONE 'America/Sao_Paulo')::date AS day
    FROM detection_campaigns dc
    JOIN detections d ON d.id = dc.detection_id AND d.detected_at = dc.detected_at
    CROSS JOIN bounds b
    WHERE dc.detected_at >= b.ts_mfrom AND dc.detected_at < b.ts_mto
      AND d.detected_at  >= b.ts_mfrom AND d.detected_at  < b.ts_mto
      AND d.manual_at IS NULL
      AND d.retracted_at IS NULL AND d.ignored_at IS NULL
      AND d.evidence_status <> 'audit_rejected' AND d.evidence_status <> 'ambiguous'
),
auto_day AS (
    SELECT DISTINCT station_id, day FROM auto_ok
),
auto_month AS (
    SELECT DISTINCT station_id, commercial_id, date_trunc('month', day)::date AS month FROM auto_ok
),
classified AS (
    SELECT (d.detected_at AT TIME ZONE 'America/Sao_Paulo')::date AS for_date,
           dc.campaign_id,
           d.station_id,
           dc.commercial_id,
           (d.manual_at IS NULL) AS is_auto,
           CASE
             WHEN d.manual_at IS NULL THEN NULL
             WHEN d.detected_at < $5::timestamptz THEN 'before_cutoff'
             WHEN EXISTS (
                    SELECT 1 FROM detections a
                     WHERE a.station_id    = d.station_id
                       AND a.commercial_id = dc.commercial_id
                       AND a.manual_at IS NULL
                       AND a.retracted_at IS NULL AND a.ignored_at IS NULL
                       AND a.evidence_status <> 'audit_rejected'
                       AND a.evidence_status <> 'ambiguous'
                       AND a.detected_at BETWEEN d.detected_at - ($4 * INTERVAL '1 minute')
                                             AND d.detected_at + ($4 * INTERVAL '1 minute')
                  ) THEN 'duplicate'
             WHEN COALESCE(m.fingerprint_generated_at, cm.fingerprint_generated_at) IS NULL
               OR COALESCE(m.fingerprint_generated_at, cm.fingerprint_generated_at) > d.detected_at
                  THEN 'no_fingerprint'
             WHEN EXISTS (SELECT 1 FROM down w
                           WHERE w.station_id = d.station_id AND w.win @> d.detected_at)
                  THEN 'stream_down'
             WHEN NOT EXISTS (SELECT 1 FROM sig s
                               WHERE s.station_id = d.station_id
                                 AND s.day = (d.detected_at AT TIME ZONE 'America/Sao_Paulo')::date)
                  THEN 'unmonitored'
             WHEN lower(btrim(mt.name)) = 'ao vivo'
                  THEN 'live_read'
             WHEN NOT (d.station_id = ANY(c.target_stations))
               OR (m.id IS NOT NULL AND NOT EXISTS (
                    SELECT 1 FROM campaign_materials lk
                     WHERE lk.campaign_id = dc.campaign_id
                       AND lk.material_id = dc.commercial_id
                       AND d.station_id = ANY(lk.target_stations)))
                  THEN 'not_linked'
             WHEN EXISTS (
                    SELECT 1 FROM detections a
                      LEFT JOIN materials   m2  ON m2.id  = a.commercial_id
                      LEFT JOIN commercials c2  ON c2.id  = a.commercial_id
                      LEFT JOIN campaigns   cc2 ON cc2.id = c2.campaign_id
                     WHERE a.station_id     = d.station_id
                       AND a.commercial_id <> dc.commercial_id
                       AND a.manual_at IS NULL
                       AND a.retracted_at IS NULL AND a.ignored_at IS NULL
                       AND a.evidence_status <> 'audit_rejected'
                       AND a.evidence_status <> 'ambiguous'
                       AND a.detected_at BETWEEN d.detected_at - ($4 * INTERVAL '1 minute')
                                             AND d.detected_at + ($4 * INTERVAL '1 minute')
                       AND COALESCE(m2.client_id, cc2.client_id) = c.client_id
                  ) THEN 'other_material'
             WHEN ad.station_id IS NULL
                  THEN 'station_silent'
             WHEN am.station_id IS NULL
                  THEN 'never_matched'
             ELSE 'miss'
           END AS bucket
    FROM detection_campaigns dc
    JOIN detections d ON d.id = dc.detection_id AND d.detected_at = dc.detected_at
    CROSS JOIN bounds b
    JOIN campaigns c ON c.id = dc.campaign_id
    LEFT JOIN materials      m  ON m.id  = dc.commercial_id
    LEFT JOIN commercials    cm ON cm.id = dc.commercial_id
    LEFT JOIN material_types mt ON mt.id = m.type_id
    -- JOIN e não NOT EXISTS: CTE não tem índice, e um EXISTS correlacionado
    -- varreria auto_day/auto_month inteiros para cada manual. Os dois são
    -- DISTINCT nessas chaves, então o JOIN não duplica linha.
    LEFT JOIN auto_day   ad ON ad.station_id = d.station_id
                           AND ad.day = (d.detected_at AT TIME ZONE 'America/Sao_Paulo')::date
    LEFT JOIN auto_month am ON am.station_id    = d.station_id
                           AND am.commercial_id = dc.commercial_id
                           AND am.month = date_trunc('month', (d.detected_at AT TIME ZONE 'America/Sao_Paulo')::date)::date
    WHERE dc.detected_at >= b.ts_from AND dc.detected_at < b.ts_to
      AND d.detected_at  >= b.ts_from AND d.detected_at  < b.ts_to
      -- filtro canônico de veiculação aprovada (catalog.ApprovedDetectionsFilter)
      AND d.retracted_at IS NULL AND d.ignored_at IS NULL
      AND d.evidence_status <> 'audit_rejected' AND d.evidence_status <> 'ambiguous'
)
INSERT INTO assertiveness_daily (
    for_date, campaign_id, station_id, commercial_id,
    auto, miss, x_duplicate, x_no_fingerprint, x_stream_down, x_unmonitored,
    x_live_read, x_not_linked, x_other_material, x_station_silent, x_never_matched,
    x_before_cutoff)
SELECT for_date, campaign_id, station_id, commercial_id,
       COUNT(*) FILTER (WHERE is_auto)::int,
       COUNT(*) FILTER (WHERE bucket = 'miss')::int,
       COUNT(*) FILTER (WHERE bucket = 'duplicate')::int,
       COUNT(*) FILTER (WHERE bucket = 'no_fingerprint')::int,
       COUNT(*) FILTER (WHERE bucket = 'stream_down')::int,
       COUNT(*) FILTER (WHERE bucket = 'unmonitored')::int,
       COUNT(*) FILTER (WHERE bucket = 'live_read')::int,
       COUNT(*) FILTER (WHERE bucket = 'not_linked')::int,
       COUNT(*) FILTER (WHERE bucket = 'other_material')::int,
       COUNT(*) FILTER (WHERE bucket = 'station_silent')::int,
       COUNT(*) FILTER (WHERE bucket = 'never_matched')::int,
       COUNT(*) FILTER (WHERE bucket = 'before_cutoff')::int
FROM classified
GROUP BY 1, 2, 3, 4`
