package catalog

import (
	"testing"

	"github.com/google/uuid"
)

// Os testes PUROS da compensação (spec do hub 2026-12-14, D3/D4/D8/D9). Não
// usam banco: rodam sempre, sem TEST_DATABASE_URL.

var (
	cmpStA    = uuid.MustParse("00000000-0000-0000-0000-00000000000a")
	cmpStB    = uuid.MustParse("00000000-0000-0000-0000-00000000000b")
	cmpSpot   = uuid.MustParse("00000000-0000-0000-0000-0000000000f1")
	cmpAoVivo = uuid.MustParse("00000000-0000-0000-0000-0000000000f2")
)

func cmpCell(st, typ uuid.UUID, day string, expected, inSlot, deficit, outSlot, bonus int) FailureCell {
	return FailureCell{StationID: st, TypeID: typ, Day: day, Expected: expected, InSlot: inSlot,
		Deficit: deficit, OutSlot: outSlot, Bonus: bonus}
}

func cmpAchar(t *testing.T, rows []MonthTypeFailures, month string, st, typ uuid.UUID) MonthTypeFailures {
	t.Helper()
	for _, r := range rows {
		if r.Month == month && r.StationID == st && r.TypeID == typ {
			return r
		}
	}
	t.Fatalf("sem linha para %s/%s/%s em %+v", month, st, typ, rows)
	return MonthTypeFailures{}
}

// D3: "a emissora pode ter dado um milhão de bonificações antes do dia 10, se
// dia 10 faltou uma, eles ainda precisam compensar essa uma".
func TestCompensate_BonusAntesDaFalhaNaoPaga(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpSpot, "2026-12-05", 2, 2, 0, 0, 1000),
		cmpCell(cmpStA, cmpSpot, "2026-12-10", 2, 1, 1, 0, 0),
	})
	r := cmpAchar(t, rows, "2026-12", cmpStA, cmpSpot)
	if r.Failures != 1 || r.Compensated != 0 || r.Pending != 1 || r.BonusGift != 1000 {
		t.Fatalf("got failures=%d compensated=%d pending=%d gift=%d; want 1/0/1/1000",
			r.Failures, r.Compensated, r.Pending, r.BonusGift)
	}
	if r.LastCompensatedOn != "" {
		t.Fatalf("LastCompensatedOn = %q; want vazio", r.LastCompensatedOn)
	}
}

// D3: o bônus posterior paga a falha MAIS ANTIGA primeiro.
func TestCompensate_BonusPosteriorPagaAMaisAntiga(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpSpot, "2026-11-29", 2, 0, 2, 0, 0),
		cmpCell(cmpStA, cmpSpot, "2026-12-01", 2, 1, 1, 0, 0),
		cmpCell(cmpStA, cmpSpot, "2026-12-02", 2, 2, 0, 0, 2),
	})
	nov := cmpAchar(t, rows, "2026-11", cmpStA, cmpSpot)
	if nov.Failures != 2 || nov.Compensated != 2 || nov.Pending != 0 || nov.LastCompensatedOn != "2026-12-02" {
		t.Fatalf("nov: %+v", nov)
	}
	dez := cmpAchar(t, rows, "2026-12", cmpStA, cmpSpot)
	if dez.Failures != 1 || dez.Compensated != 0 || dez.Pending != 1 || dez.BonusGift != 0 {
		t.Fatalf("dez: %+v", dez)
	}
}

// D4: só o mesmo tipo de material compensa.
func TestCompensate_SoOMesmoTipo(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpAoVivo, "2026-12-10", 1, 0, 1, 0, 0),
		cmpCell(cmpStA, cmpSpot, "2026-12-12", 2, 2, 0, 0, 1),
	})
	av := cmpAchar(t, rows, "2026-12", cmpStA, cmpAoVivo)
	if av.Pending != 1 || av.Compensated != 0 {
		t.Fatalf("ao vivo: %+v", av)
	}
	sp := cmpAchar(t, rows, "2026-12", cmpStA, cmpSpot)
	if sp.BonusGift != 1 || sp.Failures != 0 || sp.FailureDays == nil || len(sp.FailureDays) != 0 {
		t.Fatalf("spot: %+v", sp)
	}
}

// A compensação também não atravessa emissoras.
func TestCompensate_SoAMesmaEmissora(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpSpot, "2026-12-10", 1, 0, 1, 0, 0),
		cmpCell(cmpStB, cmpSpot, "2026-12-12", 1, 1, 0, 0, 1),
	})
	if r := cmpAchar(t, rows, "2026-12", cmpStA, cmpSpot); r.Pending != 1 {
		t.Fatalf("cmpStA: %+v", r)
	}
	if r := cmpAchar(t, rows, "2026-12", cmpStB, cmpSpot); r.BonusGift != 1 {
		t.Fatalf("cmpStB: %+v", r)
	}
}

// D8: a falha fica no mês dela, com a parte "fora do horário" do seu dia.
func TestCompensate_FalhaFicaNoMesDela(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpSpot, "2026-11-30", 3, 0, 3, 1, 0),
		cmpCell(cmpStA, cmpSpot, "2026-12-02", 2, 2, 0, 0, 1),
	})
	if len(rows) != 1 {
		t.Fatalf("len(rows) = %d; want 1 (dezembro não tem falha nem sobra): %+v", len(rows), rows)
	}
	r := cmpAchar(t, rows, "2026-11", cmpStA, cmpSpot)
	if r.Failures != 3 || r.FailuresAbsent != 2 || r.FailuresOffSlot != 1 ||
		r.Compensated != 1 || r.Pending != 2 || r.LastCompensatedOn != "2026-12-02" {
		t.Fatalf("got %+v", r)
	}
	if len(r.FailureDays) != 1 || r.FailureDays[0] != "2026-11-30" {
		t.Fatalf("FailureDays = %v", r.FailureDays)
	}
}

// A sobra do bônus vira bonificação do mês DO BÔNUS.
func TestCompensate_SobraViraBonificacaoDoMesDoBonus(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpSpot, "2026-11-28", 1, 0, 1, 0, 0),
		cmpCell(cmpStA, cmpSpot, "2026-12-03", 1, 1, 0, 0, 3),
	})
	nov := cmpAchar(t, rows, "2026-11", cmpStA, cmpSpot)
	if nov.Compensated != 1 || nov.Pending != 0 || nov.BonusGift != 0 {
		t.Fatalf("nov: %+v", nov)
	}
	dez := cmpAchar(t, rows, "2026-12", cmpStA, cmpSpot)
	if dez.BonusGift != 2 || dez.Failures != 0 {
		t.Fatalf("dez: %+v", dez)
	}
}

// Programado e identificado somam todas as células do mês, com ou sem falha.
func TestCompensate_ProgramadoEIdentificadoDoMes(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpSpot, "2026-12-01", 2, 2, 0, 0, 0),
		cmpCell(cmpStA, cmpSpot, "2026-12-02", 2, 1, 1, 0, 0),
	})
	r := cmpAchar(t, rows, "2026-12", cmpStA, cmpSpot)
	if r.Expected != 4 || r.InSlot != 3 {
		t.Fatalf("expected=%d in_slot=%d; want 4/3", r.Expected, r.InSlot)
	}
}

// Fora de ordem na entrada: a função ordena pelo dia.
func TestCompensate_EntradaForaDeOrdem(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpSpot, "2026-12-12", 2, 2, 0, 0, 1),
		cmpCell(cmpStA, cmpSpot, "2026-12-10", 1, 0, 1, 0, 0),
	})
	r := cmpAchar(t, rows, "2026-12", cmpStA, cmpSpot)
	if r.Compensated != 1 || r.Pending != 0 || r.BonusGift != 0 {
		t.Fatalf("got %+v", r)
	}
}

func TestCompensate_Invariantes(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpSpot, "2026-10-30", 3, 1, 2, 1, 0),
		cmpCell(cmpStA, cmpSpot, "2026-10-31", 3, 0, 3, 0, 0),
		cmpCell(cmpStA, cmpSpot, "2026-11-02", 3, 3, 0, 0, 4),
		cmpCell(cmpStA, cmpSpot, "2026-11-03", 3, 2, 1, 1, 0),
		cmpCell(cmpStA, cmpAoVivo, "2026-11-04", 1, 0, 1, 0, 0),
		cmpCell(cmpStB, cmpSpot, "2026-11-05", 2, 2, 0, 0, 2),
	})
	for _, r := range rows {
		if r.FailuresAbsent+r.FailuresOffSlot != r.Failures {
			t.Errorf("%+v: absent+off != failures", r)
		}
		if r.Compensated+r.Pending != r.Failures {
			t.Errorf("%+v: compensated+pending != failures", r)
		}
		if r.Failures == 0 && r.BonusGift == 0 {
			t.Errorf("%+v: linha sem falha nem bonificação não deveria vir", r)
		}
	}
	// Linhas esperadas: out/A/spot, nov/A/spot, nov/A/ao vivo, nov/B/spot.
	if len(rows) != 4 {
		t.Fatalf("len(rows) = %d; want 4: %+v", len(rows), rows)
	}
	// Outubro: falhas 2+3 = 5; o bônus 4 de 02/11 paga as 4 mais antigas (as 2 de
	// 30/10 e 2 das 3 de 31/10), sobra 1 pendente.
	out := cmpAchar(t, rows, "2026-10", cmpStA, cmpSpot)
	if out.Failures != 5 || out.Compensated != 4 || out.Pending != 1 || out.LastCompensatedOn != "2026-11-02" {
		t.Fatalf("out: %+v", out)
	}
}

func TestCompensate_VazioDevolveFatiaVazia(t *testing.T) {
	rows := CompensateByMonth(nil)
	if rows == nil || len(rows) != 0 {
		t.Fatalf("got %#v; want fatia vazia não-nil", rows)
	}
}

// A ordem da saída é estável: mês, emissora, tipo (pelo texto do uuid).
func TestCompensate_OrdemEstavel(t *testing.T) {
	want := []string{"2026-11/a/f1", "2026-12/a/f1", "2026-12/a/f2", "2026-12/b/f1"}
	// A iteração de map é aleatória: repete para pegar uma ordem instável.
	for it := 0; it < 50; it++ {
		rows := CompensateByMonth([]FailureCell{
			cmpCell(cmpStB, cmpSpot, "2026-12-01", 1, 0, 1, 0, 0),
			cmpCell(cmpStA, cmpSpot, "2026-12-01", 1, 0, 1, 0, 0),
			cmpCell(cmpStA, cmpSpot, "2026-11-01", 1, 0, 1, 0, 0),
			cmpCell(cmpStA, cmpAoVivo, "2026-12-01", 1, 0, 1, 0, 0),
		})
		got := []string{}
		for _, r := range rows {
			got = append(got, r.Month+"/"+r.StationID.String()[35:]+"/"+r.TypeID.String()[34:])
		}
		if len(got) != len(want) {
			t.Fatalf("iteração %d: ordem = %v; want %v", it, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("iteração %d: ordem = %v; want %v", it, got, want)
			}
		}
	}
}

// Bônus negativo (override estranho) sem déficit não vira bonificação.
func TestCompensate_BonusNegativoNaoViraBonificacao(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpSpot, "2026-12-01", 0, 0, 0, 0, -3),
	})
	if len(rows) != 0 {
		t.Fatalf("rows = %+v; want vazio", rows)
	}
}

// Um bônus grande paga várias falhas, de meses diferentes, na ordem do dia.
func TestCompensate_UmBonusPagaVariasFalhas(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpSpot, "2026-11-29", 1, 0, 1, 0, 0),
		cmpCell(cmpStA, cmpSpot, "2026-11-30", 1, 0, 1, 0, 0),
		cmpCell(cmpStA, cmpSpot, "2026-12-01", 2, 0, 2, 0, 0),
		cmpCell(cmpStA, cmpSpot, "2026-12-03", 1, 1, 0, 0, 3),
	})
	nov := cmpAchar(t, rows, "2026-11", cmpStA, cmpSpot)
	if nov.Failures != 2 || nov.Compensated != 2 || nov.Pending != 0 || nov.LastCompensatedOn != "2026-12-03" {
		t.Fatalf("nov: %+v", nov)
	}
	dez := cmpAchar(t, rows, "2026-12", cmpStA, cmpSpot)
	if dez.Failures != 2 || dez.Compensated != 1 || dez.Pending != 1 || dez.BonusGift != 0 ||
		dez.LastCompensatedOn != "2026-12-03" {
		t.Fatalf("dez: %+v", dez)
	}
}

// D3: bônus do MESMO dia da falha não a compensa (só dia posterior).
func TestCompensate_MesmoDiaNaoPagaAPropriaFalha(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpSpot, "2026-12-10", 3, 2, 1, 0, 1),
	})
	r := cmpAchar(t, rows, "2026-12", cmpStA, cmpSpot)
	if r.Failures != 1 || r.Compensated != 0 || r.Pending != 1 || r.BonusGift != 1 || r.LastCompensatedOn != "" {
		t.Fatalf("got %+v", r)
	}
}

// Células repetidas do mesmo dia (o chamador não fundiu): o bônus de uma não
// paga a falha da outra.
func TestCompensate_MesmoDiaRepetidoNaoPaga(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpSpot, "2026-12-10", 1, 0, 1, 0, 0),
		cmpCell(cmpStA, cmpSpot, "2026-12-10", 1, 1, 0, 0, 1),
	})
	r := cmpAchar(t, rows, "2026-12", cmpStA, cmpSpot)
	if r.Compensated != 0 || r.Pending != 1 || r.BonusGift != 1 {
		t.Fatalf("got %+v", r)
	}
}

// O out_slot cru é limitado ao déficit da própria célula.
func TestCompensate_ForaDoHorarioLimitadoAoDeficit(t *testing.T) {
	rows := CompensateByMonth([]FailureCell{
		cmpCell(cmpStA, cmpSpot, "2026-12-10", 2, 0, 2, 5, 0),
	})
	r := cmpAchar(t, rows, "2026-12", cmpStA, cmpSpot)
	if r.FailuresOffSlot != 2 || r.FailuresAbsent != 0 {
		t.Fatalf("got %+v", r)
	}
}
