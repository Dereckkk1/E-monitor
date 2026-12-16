package passivo

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/calendar"
)

// Testes PUROS do plano (sem banco): rodam sempre.

var (
	matA = uuid.MustParse("00000000-0000-0000-0000-0000000000a1")
	matB = uuid.MustParse("00000000-0000-0000-0000-0000000000b2")
)

func h(hh, mm int) int { return hh*3600 + mm*60 }

func todoDia(ini, fim string, f faixa, materiais ...uuid.UUID) regra {
	return regra{inicio: ini, fim: fim, mascara: 127, faixa: f, materiais: materiais}
}

func sp(dia string, hh, mm int) time.Time {
	d := diaCivil(dia)
	return time.Date(d.Year(), d.Month(), d.Day(), hh, mm, 0, 0, calendar.BR)
}

func mesmosInstantes(t *testing.T, got, want []time.Time) {
	t.Helper()
	require.Len(t, got, len(want))
	for i := range want {
		require.True(t, got[i].Equal(want[i]), "instante %d = %s; want %s", i, got[i], want[i])
	}
}

func TestInstantes_EspalhaDentroDaFaixa(t *testing.T) {
	got := instantes("2026-08-10", faixa{h(8, 0), h(12, 0)}, 3)
	mesmosInstantes(t, got, []time.Time{sp("2026-08-10", 9, 0), sp("2026-08-10", 10, 0), sp("2026-08-10", 11, 0)})
}

func TestInstantes_FaixaCurtaPassoDeUmSegundo(t *testing.T) {
	got := instantes("2026-08-10", faixa{h(8, 0), h(8, 0) + 2}, 3)
	base := sp("2026-08-10", 8, 0)
	mesmosInstantes(t, got, []time.Time{base.Add(time.Second), base.Add(2 * time.Second), base.Add(3 * time.Second)})
}

func TestInstantes_ZeroNaoGeraNada(t *testing.T) {
	require.Nil(t, instantes("2026-08-10", faixa{h(8, 0), h(12, 0)}, 0))
}

// Instante que cairia no mesmo segundo de uma tocada já gravada na célula (uma
// manual da tela às 09:00:00, p.ex.) vai para o segundo livre seguinte, sem
// esbarrar nos outros instantes do plano; meio segundo conta como o segundo. Se
// o desvio passar do fim da faixa, a guarda pula a célula.
func TestPlaneja_DesviaDoSegundoOcupado(t *testing.T) {
	faixaDoDia := faixa{h(8, 0), h(12, 0)}
	cx := contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-08-31",
		regras:     []regra{todoDia("2026-08-01", "2026-08-31", faixaDoDia)},
		vinculados: []uuid.UUID{matA},
		ocupados: []time.Time{sp("2026-08-10", 9, 0), sp("2026-08-10", 9, 0).Add(time.Second),
			sp("2026-08-10", 11, 0).Add(500 * time.Millisecond)}}
	p, motivo := planeja(celula{dia: "2026-08-10", deficit: 3}, cx)
	require.Empty(t, motivo)
	mesmosInstantes(t, p.instantes, []time.Time{
		sp("2026-08-10", 9, 0).Add(2 * time.Second), sp("2026-08-10", 10, 0), sp("2026-08-10", 11, 0).Add(time.Second)})

	// Faixa de 3 s, um instante (08:00:01) e os dois segundos seguintes ocupados:
	// o desvio sairia da faixa.
	base := sp("2026-08-10", 8, 0)
	cx.regras = []regra{todoDia("2026-08-01", "2026-08-31", faixa{h(8, 0), h(8, 0) + 2})}
	cx.ocupados = []time.Time{base.Add(time.Second), base.Add(2 * time.Second)}
	p, motivo = planeja(celula{dia: "2026-08-10", deficit: 1}, cx)
	require.Equal(t, motivoSemEspaco, motivo)
	require.Empty(t, p.instantes)
}

func TestRegra_CobreVigenciaEDiaDaSemana(t *testing.T) {
	soSegunda := regra{inicio: "2026-08-01", fim: "2026-08-31", mascara: 1 << 1, faixa: faixa{h(8, 0), h(12, 0)}}
	require.True(t, soSegunda.cobre("2026-08-10"), "10/08/2026 é segunda")
	require.False(t, soSegunda.cobre("2026-08-11"), "terça")
	require.False(t, soSegunda.cobre("2026-09-07"), "segunda, mas fora da vigência")
}

// Sem ajuste: a faixa da regra do dia; (12−8)h ÷ 3 = 1h20.
func TestPlaneja_RegraDoDia(t *testing.T) {
	cx := contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-08-31",
		regras:     []regra{todoDia("2026-08-01", "2026-08-31", faixa{h(8, 0), h(12, 0)})},
		vinculados: []uuid.UUID{matA}}
	p, motivo := planeja(celula{dia: "2026-08-10", deficit: 2}, cx)
	require.Empty(t, motivo)
	require.Equal(t, matA, p.material)
	mesmosInstantes(t, p.instantes, []time.Time{sp("2026-08-10", 9, 20), sp("2026-08-10", 10, 40)})
}

// Com ajuste no dia, a faixa DELE é a única que o categorizador considera,
// mesmo com regra cobrindo o dia (categorizer.inAnyWindow).
func TestPlaneja_ComAjusteAFaixaEDoAjuste(t *testing.T) {
	cx := contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-08-31",
		regras:     []regra{todoDia("2026-08-01", "2026-08-31", faixa{h(8, 0), h(12, 0)})},
		ajuste:     &faixa{h(14, 0), h(16, 0)},
		vinculados: []uuid.UUID{matA}}
	p, motivo := planeja(celula{dia: "2026-08-10", deficit: 1}, cx)
	require.Empty(t, motivo)
	require.Equal(t, matA, p.material)
	mesmosInstantes(t, p.instantes, []time.Time{sp("2026-08-10", 15, 0)})
}

// Célula que só existe pelo ajuste (nenhuma regra no dia): a faixa do ajuste e
// qualquer vinculado que não seja carve-out fora do período.
func TestPlaneja_SoAjusteSemRegraNoDia(t *testing.T) {
	cx := contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-08-31",
		regras:     []regra{todoDia("2026-08-01", "2026-08-05", faixa{h(8, 0), h(12, 0)})},
		ajuste:     &faixa{h(14, 0), h(16, 0)},
		vinculados: []uuid.UUID{matA}}
	p, motivo := planeja(celula{dia: "2026-08-20", deficit: 1}, cx)
	require.Empty(t, motivo)
	require.Equal(t, matA, p.material)
	mesmosInstantes(t, p.instantes, []time.Time{sp("2026-08-20", 15, 0)})
}

// Carve-out (migration 0043): a regra geral não aceita o material nomeado por
// outra regra; a específica só aceita os dela, na faixa dela.
func TestPlaneja_CarveOut(t *testing.T) {
	geral := todoDia("2026-08-01", "2026-08-31", faixa{h(8, 0), h(12, 0)})
	soB := todoDia("2026-08-01", "2026-08-31", faixa{h(14, 0), h(16, 0)}, matB)
	cel := celula{dia: "2026-08-10", deficit: 1}

	p, motivo := planeja(cel, contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-08-31",
		regras: []regra{soB, geral}, vinculados: []uuid.UUID{matB, matA}})
	require.Empty(t, motivo)
	require.Equal(t, matA, p.material, "a geral começa mais cedo e aceita matA (matB é nomeado)")
	mesmosInstantes(t, p.instantes, []time.Time{sp("2026-08-10", 10, 0)})

	p, motivo = planeja(cel, contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-08-31",
		regras: []regra{soB, geral}, vinculados: []uuid.UUID{matB}})
	require.Empty(t, motivo)
	require.Equal(t, matB, p.material, "só matB vinculado: a regra dele, na faixa dela")
	mesmosInstantes(t, p.instantes, []time.Time{sp("2026-08-10", 15, 0)})
}

func TestPlaneja_Pula(t *testing.T) {
	agosto := todoDia("2026-08-01", "2026-08-31", faixa{h(8, 0), h(12, 0)})
	casos := []struct {
		nome   string
		dia    string
		cx     contexto
		motivo string
	}{
		{"dia antes da campanha", "2026-07-31",
			contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-08-31", regras: []regra{agosto}, vinculados: []uuid.UUID{matA}},
			motivoForaDoPeriodo},
		{"dia depois da campanha", "2026-09-01",
			contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-08-31", regras: []regra{agosto}, vinculados: []uuid.UUID{matA}},
			motivoForaDoPeriodo},
		{"sem material vinculado", "2026-08-10",
			contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-08-31", regras: []regra{agosto}},
			motivoSemVinculo},
		{"a regra do dia só aceita outro material", "2026-08-10",
			contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-08-31",
				regras:     []regra{todoDia("2026-08-01", "2026-08-31", faixa{h(8, 0), h(12, 0)}, matB)},
				vinculados: []uuid.UUID{matA}},
			motivoSemMaterial},
		{"sem regra nem ajuste no dia", "2026-08-10",
			contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-08-31",
				regras:     []regra{todoDia("2026-08-01", "2026-08-05", faixa{h(8, 0), h(12, 0)})},
				vinculados: []uuid.UUID{matA}},
			motivoSemFaixa},
		{"ajuste, mas o vinculado é carve-out fora do período dele", "2026-08-20",
			contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-08-31",
				regras:     []regra{todoDia("2026-08-01", "2026-08-05", faixa{h(8, 0), h(12, 0)}, matA)},
				ajuste:     &faixa{h(14, 0), h(16, 0)},
				vinculados: []uuid.UUID{matA}},
			motivoSemMaterial},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			p, motivo := planeja(celula{dia: c.dia, deficit: 1}, c.cx)
			require.Equal(t, c.motivo, motivo)
			require.Empty(t, p.instantes)
		})
	}
}

// Faixa tardia em 31/08 (22:00–23:59, 5 manuais): todas no próprio 31/08 em São
// Paulo, dentro da faixa e antes do corte.
func TestPlaneja_FaixaTardiaFicaNoDia(t *testing.T) {
	cx := contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-09-30",
		regras:     []regra{todoDia("2026-08-31", "2026-09-01", faixa{h(22, 0), h(23, 59)})},
		vinculados: []uuid.UUID{matA}}
	p, motivo := planeja(celula{dia: "2026-08-31", deficit: 5}, cx)
	require.Empty(t, motivo)
	require.Len(t, p.instantes, 5)
	for _, q := range p.instantes {
		l := q.In(calendar.BR)
		require.Equal(t, "2026-08-31", l.Format("2006-01-02"))
		require.False(t, l.Before(sp("2026-08-31", 22, 0)))
		require.False(t, l.After(sp("2026-08-31", 23, 59)))
	}
}

// A guarda dos instantes: se algum sairia do dia em São Paulo, da faixa ou
// passaria do corte, a célula vai para as puladas — nunca se grava manual fora.
func TestPlaneja_FaixaSemEspacoVaiParaAsPuladas(t *testing.T) {
	casos := []struct {
		nome    string
		dia     string
		corte   string
		f       faixa
		deficit int
	}{
		{"atravessaria a meia-noite", "2026-08-31", "2026-09-01", faixa{h(23, 59) + 58, h(23, 59) + 59}, 3},
		{"passaria do fim da faixa", "2026-08-10", "2026-09-01", faixa{h(8, 0), h(8, 0) + 2}, 3},
		{"não cai antes do corte", "2026-08-31", "2026-08-31", faixa{h(8, 0), h(12, 0)}, 1},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			cx := contexto{corte: c.corte, inicio: "2026-08-01", fim: "2026-09-30",
				regras: []regra{todoDia("2026-08-01", "2026-09-30", c.f)}, vinculados: []uuid.UUID{matA}}
			p, motivo := planeja(celula{dia: c.dia, deficit: c.deficit}, cx)
			require.Equal(t, motivoSemEspaco, motivo)
			require.Empty(t, p.instantes)
		})
	}
}

// Faixa que termina em 24:00: o settleCellDay lê time_end::text com
// time.Parse("15:04:05"), falha calado e fica com 00:00 — a faixa vira "até
// 00:15". Uma manual gravada ali refecha a célula-dia inteira com essa faixa
// quebrada: entra out_slot E rebaixa a out_slot a automática que o recat SQL
// tinha posto in_slot (medido; o --desfazer não desfaz isso). Vale qualquer
// faixa que o categorizador considera no dia: a do ajuste, se houver; senão a
// de toda regra que cobre o dia — mesmo que o passivo fosse usar outra.
func TestPlaneja_FaixaQueTerminaEm2400(t *testing.T) {
	manha := todoDia("2026-08-01", "2026-08-31", faixa{h(8, 0), h(12, 0)})
	noite := todoDia("2026-08-01", "2026-08-31", faixa{h(22, 0), h(24, 0)})
	soDomingo := regra{inicio: "2026-08-01", fim: "2026-08-31", mascara: 1, faixa: faixa{h(22, 0), h(24, 0)}}
	cel := celula{dia: "2026-08-10", deficit: 1} // segunda-feira
	casos := []struct {
		nome   string
		regras []regra
		ajuste *faixa
		motivo string
	}{
		{"a regra do dia termina em 24:00", []regra{noite}, nil, motivoFim2400},
		{"outra regra do dia termina em 24:00 (o passivo usaria a da manhã)", []regra{manha, noite}, nil, motivoFim2400},
		{"o ajuste do dia termina em 24:00", []regra{manha}, &faixa{h(20, 0), h(24, 0)}, motivoFim2400},
		{"com ajuste, a regra de 24:00 não conta", []regra{noite}, &faixa{h(14, 0), h(16, 0)}, ""},
		{"regra de 24:00 que não cobre o dia não conta", []regra{manha, soDomingo}, nil, ""},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			p, motivo := planeja(cel, contexto{corte: "2026-09-01", inicio: "2026-08-01", fim: "2026-08-31",
				regras: c.regras, ajuste: c.ajuste, vinculados: []uuid.UUID{matA}})
			require.Equal(t, c.motivo, motivo)
			if c.motivo != "" {
				require.Empty(t, p.instantes)
			} else {
				require.Len(t, p.instantes, 1)
			}
		})
	}
}
