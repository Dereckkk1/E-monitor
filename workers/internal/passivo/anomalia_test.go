package passivo

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/calendar"
	"radiocheck/internal/catalog"
)

// regraDeAAte2400 troca a faixa da regra de A para 22:00–24:00. A rota REST de
// regras aceita "24:00"; o settleCellDay lê time_end::text com
// time.Parse("15:04:05"), falha calado e fica com 00:00 (bug de fora do passivo).
func (w *mundo) regraDeAAte2400(t *testing.T) {
	t.Helper()
	tag, err := w.pool.Exec(w.ctx, `
		UPDATE distribution_rules SET time_start = '22:00', time_end = '24:00:00'
		WHERE campaign_id = $1 AND $2 = ANY(station_ids)`, w.camp, w.stA)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
}

// Célula cuja faixa do dia termina em 24:00 vai para as puladas, no ensaio e no
// --aplicar: gravar nela poria a manual out_slot e rebaixaria a célula.
func TestLanca_FaixaAte2400VaiParaAsPuladas(t *testing.T) {
	w := montaMundo(t)
	w.regraDeAAte2400(t)

	res, err := Lanca(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", So: &w.camp, Lote: 200}, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 1, res[0].aCriar, "só B em 20/08")
	var dias []string
	for _, p := range res[0].puladas {
		if p.motivo == motivoFim2400 {
			dias = append(dias, p.dia)
		}
	}
	require.Equal(t, []string{"2026-08-30", "2026-08-31"}, dias)

	res, err = Lanca(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 200}, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 1, res[0].criadas)
	require.Empty(t, res[0].anomalias)
	require.Equal(t, 1, w.manuaisDoPassivo(t))
	require.Equal(t, "out_slot", w.categoria(t, w.foraDaFaixa), "a célula de A não foi tocada")
}

// Depois de uma ANOMALIA, rodar de novo não grava mais nada na célula: ela vai
// para as puladas. E o "fora do horário que vira bônus" do --aplicar só conta a
// célula que fechou sem anomalia (no ensaio segue sendo a previsão).
//
// O gatilho da anomalia: a regra de A muda para 13:00–14:00 (sem recat) DEPOIS
// do planejamento, enquanto o comando grava B — como uma edição de regra na tela
// no meio da execução. As manuais de A saem às 09:20, na faixa velha, e entram
// out_slot.
func TestLanca_AnomaliaNaoSeRepeteNaReexecucao(t *testing.T) {
	w := montaMundo(t)
	ensaio := Opcoes{Corte: "2026-09-01", So: &w.camp, Lote: 200}

	res, err := Lanca(w.ctx, w.pool, ensaio, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 1, res[0].viramBonus, "no ensaio é previsão: a de fora da faixa de A em 30/08")

	g := &gatilho{f: func() {
		_, err := w.pool.Exec(w.ctx, `UPDATE distribution_rules SET time_start = '13:00', time_end = '14:00'
			WHERE campaign_id = $1 AND $2 = ANY(station_ids)`, w.camp, w.stA)
		require.NoError(t, err)
	}}
	aplicar := Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 1}
	res, err = Lanca(w.ctx, w.pool, aplicar, g)
	require.NoError(t, err)
	require.True(t, g.feito)
	require.Len(t, res[0].anomalias, 2, "A 30/08 e A 31/08: a primeira manual de cada uma entra out_slot")
	require.Equal(t, 3, res[0].criadas, "B 1 + uma em cada célula de A (a célula para na anomalia)")
	require.Zero(t, res[0].viramBonus, "A 30/08 não fechou: a de fora da faixa não virou bônus")
	require.Equal(t, "out_slot", w.categoria(t, w.foraDaFaixa))
	require.Equal(t, 3, w.manuaisDoPassivo(t))
	agora, antes, desatualizadas := Anomalias(res)
	require.Equal(t, 2, agora)
	require.Zero(t, antes)
	require.Zero(t, desatualizadas)

	// Reexecução: o ensaio já mostra as duas células puladas pela anomalia (com a
	// faixa nova o plano caberia — e é por isso que ela fica para alguém olhar)…
	res, err = Lanca(w.ctx, w.pool, ensaio, io.Discard)
	require.NoError(t, err)
	require.Zero(t, res[0].aCriar)
	var porAnomalia []string
	for _, p := range res[0].puladas {
		if p.motivo == motivoAnomaliaAnterior {
			require.Equal(t, w.stA, p.emissora)
			porAnomalia = append(porAnomalia, p.dia)
		}
	}
	require.Equal(t, []string{"2026-08-30", "2026-08-31"}, porAnomalia)
	agora, antes, desatualizadas = Anomalias(res)
	require.Zero(t, agora)
	require.Equal(t, 2, antes)
	require.Zero(t, desatualizadas)
	var buf bytes.Buffer
	ImprimeLancamento(&buf, ensaio, Avisos{}, res)
	require.Contains(t, buf.String(), "ANOMALIA em execução anterior")

	// …e o --aplicar não grava nada nelas.
	aplicar.Lote = 200
	res, err = Lanca(w.ctx, w.pool, aplicar, io.Discard)
	require.NoError(t, err)
	require.Zero(t, res[0].criadas)
	require.Empty(t, res[0].anomalias)
	require.Equal(t, 3, w.manuaisDoPassivo(t), "nenhuma manual a mais")
}

// automaticaDesatualizada grava em A, 31/08, às 14:00, uma automática in_slot
// com a categoria VELHA: ela entra com a regra de A em 13:00–15:00, e a regra
// volta a 08:00–12:00 sem recat — como uma edição de regra cujo recat
// best-effort falhou. Pela regra de agora ela é out_slot; a view (que lê a
// categoria gravada) mostra déficit 1 em vez de 2.
func (w *mundo) automaticaDesatualizada(t *testing.T) *catalog.Detection {
	t.Helper()
	tag, err := w.pool.Exec(w.ctx, `UPDATE distribution_rules SET time_start = '13:00', time_end = '15:00'
		WHERE campaign_id = $1 AND $2 = ANY(station_ids)`, w.camp, w.stA)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
	d, err := catalog.NewDetections(w.pool).Create(w.ctx, catalog.CreateDetectionInput{
		StationID: w.stA, CommercialID: w.mat, CampaignID: w.camp,
		DetectedAt:       time.Date(2026, 8, 31, 14, 0, 0, 0, calendar.BR),
		MatchEndOffsetMs: 30000, Confidence: 0.95, HashCount: 100, TemporalCoverage: 0.85,
	})
	require.NoError(t, err)
	require.Equal(t, "in_slot", d.Category)
	_, err = w.pool.Exec(w.ctx, `UPDATE distribution_rules SET time_start = '08:00', time_end = '12:00'
		WHERE campaign_id = $1 AND $2 = ANY(station_ids)`, w.camp, w.stA)
	require.NoError(t, err)
	require.Equal(t, 1, w.deficit(t, w.stA, "2026-08-31"), "a view lê a categoria gravada")
	return d
}

// manuaisNaCelula conta as manuais do passivo de uma emissora num dia (SP).
func (w *mundo) manuaisNaCelula(t *testing.T, st uuid.UUID, dia string) int {
	t.Helper()
	var n int
	require.NoError(t, w.pool.QueryRow(w.ctx, `
		SELECT count(*) FROM detections
		WHERE campaign_id = $1 AND station_id = $2 AND manual_note = $3
		  AND (detected_at AT TIME ZONE 'America/Sao_Paulo')::date = $4::date`, w.camp, st, Nota, dia).Scan(&n))
	return n
}

// automaticaDesatualizadaInversa grava em A, 31/08, às 11:30, uma automática
// out_slot com a categoria VELHA (o sentido inverso da automaticaDesatualizada):
// ela entra com a regra de A em 13:00–15:00 e a regra volta a 08:00–12:00 sem
// recat. Pelas regras de agora ela é in_slot; a view mostra déficit 2 em vez de
// 1 — o passivo gravaria uma manual a mais e o fechamento rebaixaria a
// automática real a bonus (reproduzido pela revisão num clone, saída 0).
func (w *mundo) automaticaDesatualizadaInversa(t *testing.T) *catalog.Detection {
	t.Helper()
	tag, err := w.pool.Exec(w.ctx, `UPDATE distribution_rules SET time_start = '13:00', time_end = '15:00'
		WHERE campaign_id = $1 AND $2 = ANY(station_ids)`, w.camp, w.stA)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
	d, err := catalog.NewDetections(w.pool).Create(w.ctx, catalog.CreateDetectionInput{
		StationID: w.stA, CommercialID: w.mat, CampaignID: w.camp,
		DetectedAt:       time.Date(2026, 8, 31, 11, 30, 0, 0, calendar.BR),
		MatchEndOffsetMs: 30000, Confidence: 0.95, HashCount: 100, TemporalCoverage: 0.85,
	})
	require.NoError(t, err)
	require.Equal(t, "out_slot", d.Category)
	_, err = w.pool.Exec(w.ctx, `UPDATE distribution_rules SET time_start = '08:00', time_end = '12:00'
		WHERE campaign_id = $1 AND $2 = ANY(station_ids)`, w.camp, w.stA)
	require.NoError(t, err)
	require.Equal(t, 2, w.deficit(t, w.stA, "2026-08-31"), "a view lê a categoria gravada")
	return d
}

// puladasPorMotivo: os dias das células puladas pelo motivo, da emissora.
func puladasPorMotivo(r Resultado, st uuid.UUID, motivo string) []string {
	var dias []string
	for _, p := range r.puladas {
		if p.motivo == motivo && p.emissora == st {
			dias = append(dias, p.dia)
		}
	}
	return dias
}

// Categoria gravada desatualizada, nos DOIS sentidos: a conferência só de
// leitura de antes de gravar (o categorizer.Settle em memória, com as regras de
// agora, contra as categorias gravadas) acusa a célula, que vai para as puladas
// como ANOMALIA — no ensaio (o Dereck vê antes) e no --aplicar, sem nenhuma
// manual gravada nela e sem mexer na automática. Antes do conserto:
//   - sentido 1 (in_slot gravada que hoje é out_slot): gravava 1 manual, o
//     fechamento rebaixava a automática a out_slot e a célula não fechava;
//   - sentido 2 (out_slot gravada que hoje é in_slot): gravava 2 manuais, o
//     fechamento rebaixava a automática real a bonus e saía 0, calado.
func TestLanca_CategoriaDesatualizadaPuladaAntesDeGravar(t *testing.T) {
	for _, caso := range []struct {
		nome           string
		monta          func(w *mundo, t *testing.T) *catalog.Detection
		gravada, agora string // a categoria gravada da automática e a que as regras de agora dão
		deficit        int    // o déficit de A 31/08 que a view mostra
	}{
		{"in_slot gravada, out_slot pelas regras de agora", (*mundo).automaticaDesatualizada, "in_slot", "out_slot", 1},
		{"out_slot gravada, in_slot pelas regras de agora (o inverso)", (*mundo).automaticaDesatualizadaInversa, "out_slot", "in_slot", 2},
	} {
		t.Run(caso.nome, func(t *testing.T) {
			w := montaMundo(t)
			auto := caso.monta(w, t)
			quando := auto.DetectedAt.In(calendar.BR).Format("15:04:05")

			ensaio := Opcoes{Corte: "2026-09-01", So: &w.camp, Lote: 200}
			res, err := Lanca(w.ctx, w.pool, ensaio, io.Discard)
			require.NoError(t, err)
			require.Equal(t, 3, res[0].aCriar, "B 1 + A 30/08 2; A 31/08 fica de fora")
			require.Equal(t, []string{"2026-08-31"}, puladasPorMotivo(res[0], w.stA, motivoCategoriaDesatualizada))
			agora, antes, desatualizadas := Anomalias(res)
			require.Equal(t, [3]int{0, 0, 1}, [3]int{agora, antes, desatualizadas})
			var buf bytes.Buffer
			ImprimeLancamento(&buf, ensaio, Avisos{}, res)
			require.Contains(t, buf.String(), "categoria gravada desatualizada (o fechamento mudaria tocadas que não são do passivo)")
			require.Contains(t, buf.String(), quando+" gravada "+caso.gravada+", pelas regras de agora "+caso.agora)
			t.Logf("ensaio:\n%s", buf.String())

			aplicar := Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 200}
			for i := range 2 { // e a reexecução: a mesma coisa, nada a mais
				res, err = Lanca(w.ctx, w.pool, aplicar, io.Discard)
				require.NoError(t, err)
				require.Equal(t, 3-3*i, res[0].criadas, "execução %d", i+1)
				require.Empty(t, res[0].anomalias, "nada foi gravado na célula: não há o que reler")
				require.Equal(t, []string{"2026-08-31"}, puladasPorMotivo(res[0], w.stA, motivoCategoriaDesatualizada))
				agora, antes, desatualizadas = Anomalias(res)
				require.Equal(t, [3]int{0, 0, 1}, [3]int{agora, antes, desatualizadas})
				require.Zero(t, w.manuaisNaCelula(t, w.stA, "2026-08-31"), "nenhuma manual na célula")
				require.Equal(t, caso.gravada, w.categoria(t, auto), "a automática não foi tocada")
				require.Equal(t, caso.deficit, w.deficit(t, w.stA, "2026-08-31"))
			}
			require.Equal(t, 3, w.manuaisDoPassivo(t))
			require.Zero(t, w.deficit(t, w.stA, "2026-08-30"), "as células coerentes fecharam")
			require.Zero(t, w.deficit(t, w.stB, "2026-08-20"))
		})
	}
}

// naLinha é um io.Writer de progresso que roda f na n-ésima linha: com Lote 1,
// logo depois da n-ésima manual gravada.
type naLinha struct {
	n int
	f func()
}

func (g *naLinha) Write(p []byte) (int, error) {
	if g.n--; g.n == 0 {
		g.f()
	}
	return len(p), nil
}

// A segunda rede: a releitura DEPOIS de gravar. A conferência de antes passa (a
// célula está coerente), mas a regra de A muda para 10:00–11:00 (sem recat)
// entre a primeira e a segunda manual de A 31/08 — uma edição na tela no meio
// da célula. A segunda manual (10:40) entra in_slot e o fechamento dela rebaixa
// a primeira (09:20, agora fora da faixa) a out_slot: toda manual "entrou
// in_slot", e só relendo a célula se vê que ela não fechou. É ANOMALIA, e a
// reexecução não grava outra manual nela.
func TestLanca_CelulaQueNaoFechaEAnomaliaENaoRegrava(t *testing.T) {
	w := montaMundo(t)
	// Linhas de progresso (Lote 1): B 20/08 (1), A 30/08 (2, 3), A 31/08 (4, 5).
	g := &naLinha{n: 4, f: func() {
		_, err := w.pool.Exec(w.ctx, `UPDATE distribution_rules SET time_start = '10:00', time_end = '11:00'
			WHERE campaign_id = $1 AND $2 = ANY(station_ids)`, w.camp, w.stA)
		require.NoError(t, err)
	}}
	aplicar := Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 1}

	res, err := Lanca(w.ctx, w.pool, aplicar, g)
	require.NoError(t, err)
	require.Equal(t, 5, res[0].criadas)
	require.Empty(t, puladasPorMotivo(res[0], w.stA, motivoCategoriaDesatualizada), "a conferência de antes não viu nada")
	require.Len(t, res[0].anomalias, 1)
	require.Contains(t, res[0].anomalias[0], "2026-08-31")
	require.Contains(t, res[0].anomalias[0], "a célula não fechou (déficit 1 depois das manuais)")
	require.Equal(t, 1, res[0].viramBonus, "só A 30/08 fechou")
	require.Equal(t, 1, w.deficit(t, w.stA, "2026-08-31"), "a célula não fechou")
	require.Equal(t, 2, w.manuaisNaCelula(t, w.stA, "2026-08-31"))
	agora, antes, desatualizadas := Anomalias(res)
	require.Equal(t, [3]int{1, 0, 0}, [3]int{agora, antes, desatualizadas})

	aplicar.Lote = 200
	res, err = Lanca(w.ctx, w.pool, aplicar, io.Discard)
	require.NoError(t, err)
	require.Zero(t, res[0].criadas)
	require.Empty(t, res[0].anomalias)
	require.Equal(t, []string{"2026-08-31"}, puladasPorMotivo(res[0], w.stA, motivoAnomaliaAnterior),
		"a manual das 09:20 ficou out_slot: a célula tem manual do passivo fora de in_slot")
	agora, antes, desatualizadas = Anomalias(res)
	require.Equal(t, [3]int{0, 1, 0}, [3]int{agora, antes, desatualizadas})
	require.Equal(t, 2, w.manuaisNaCelula(t, w.stA, "2026-08-31"), "nenhuma manual a mais na célula")
}
