package categorizer

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func dataMCD(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }

func TestMaterialCountsOnDay(t *testing.T) {
	cmp := Campaign{StartDate: dataMCD("2026-12-01"), EndDate: dataMCD("2026-12-31")}
	verao, natal := uuid.New(), uuid.New()
	geral := Rule{StartDate: dataMCD("2026-12-01"), EndDate: dataMCD("2026-12-31"), WeekdayMask: 0b1111111}
	soDomingo := Rule{StartDate: dataMCD("2026-12-01"), EndDate: dataMCD("2026-12-31"), WeekdayMask: 0b0000001}
	carveNatal := Rule{StartDate: dataMCD("2026-12-20"), EndDate: dataMCD("2026-12-25"), WeekdayMask: 0b1111111, MaterialIDs: []uuid.UUID{natal}}
	ajuste := &Override{PlaysExpected: 2}
	// C4: Natal só aos domingos (20–25/12); Réveillon todo dia no mesmo período.
	natalDomingo := Rule{StartDate: dataMCD("2026-12-20"), EndDate: dataMCD("2026-12-25"), WeekdayMask: 0b0000001, MaterialIDs: []uuid.UUID{natal}}
	reveillon := Rule{StartDate: dataMCD("2026-12-20"), EndDate: dataMCD("2026-12-25"), WeekdayMask: 0b1111111, MaterialIDs: []uuid.UUID{uuid.New()}}

	casos := []struct {
		nome  string
		dia   string
		mat   uuid.UUID
		rules []Rule
		ov    *Override
		want  bool
	}{
		{"regra geral cobre o dia", "2026-12-14", verao, []Rule{geral}, nil, true},
		{"primeiro dia da campanha (meia-noite UTC)", "2026-12-01", verao, []Rule{geral}, nil, true},
		{"último dia da campanha (meia-noite UTC)", "2026-12-31", verao, []Rule{geral}, nil, true},
		{"antes da campanha", "2026-11-30", verao, []Rule{geral}, nil, false},
		{"depois da campanha", "2027-01-01", verao, []Rule{geral}, nil, false},
		{"dia da semana fora da máscara (14/12 é segunda)", "2026-12-14", verao, []Rule{soDomingo}, nil, false},
		{"sem regra nem ajuste no dia", "2026-12-14", verao, nil, nil, false},
		{"carve-out fora do período dele é out_date", "2026-12-15", natal, []Rule{geral, carveNatal}, nil, false},
		{"carve-out dentro do período dele", "2026-12-21", natal, []Rule{geral, carveNatal}, nil, true},
		{"material comum não usa a regra do carve-out", "2026-12-21", verao, []Rule{carveNatal}, nil, false},
		{"material comum segue na regra geral com carve-out de outro", "2026-12-21", verao, []Rule{geral, carveNatal}, nil, true},
		{"carve-out não usa a regra de outro material (21/12 é segunda)", "2026-12-21", natal, []Rule{natalDomingo, reveillon}, nil, false},
		{"ajuste do dia vale sem regra", "2026-12-14", verao, nil, ajuste, true},
		{"ajuste não salva o carve-out fora do período", "2026-12-15", natal, []Rule{carveNatal}, ajuste, false},
		{"ajuste fora da campanha não conta", "2027-01-02", verao, nil, ajuste, false},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			if got := MaterialCountsOnDay(dataMCD(c.dia), cmp, c.mat, c.rules, c.ov); got != c.want {
				t.Fatalf("MaterialCountsOnDay(%s) = %v; want %v", c.dia, got, c.want)
			}
		})
	}
}

// O dia chega como meia-noite de São Paulo (o billing-context faz assim) ou
// como DATE em UTC: os dois dão a mesma resposta.
func TestMaterialCountsOnDay_DiaEmSaoPaulo(t *testing.T) {
	cmp := Campaign{StartDate: dataMCD("2026-12-01"), EndDate: dataMCD("2026-12-31")}
	geral := Rule{StartDate: dataMCD("2026-12-14"), EndDate: dataMCD("2026-12-14"), WeekdayMask: 0b1111111}
	sp, _ := time.LoadLocation("America/Sao_Paulo")
	d := time.Date(2026, 12, 14, 0, 0, 0, 0, sp)
	if !MaterialCountsOnDay(d, cmp, uuid.New(), []Rule{geral}, nil) {
		t.Fatal("meia-noite de SP do dia 14 tem de casar a regra do dia 14")
	}
}
