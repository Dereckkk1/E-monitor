package catalog

import (
	"sort"

	"github.com/google/uuid"
)

// Falhas por mês para o hub (spec do hub 2026-12-14-cs-falhas-emonitor-design).
//
// O CS do hub anota, em cada mês da pauta ("Ref. MM/AA"), as falhas de cada
// emissora e se a emissora já compensou. A regra de compensação do CS NÃO é a
// do `IsBonified` daqui (que soma a vigência inteira): bônus dado ANTES da
// falha não a compensa (D3), e só o mesmo tipo de material compensa (D4). A
// falha fica no mês em que aconteceu (D8). `out_date` (tocada fora do período
// da campanha) não é bônus e não compensa (D9). O `IsBonified` e as telas de
// falha daqui ficam como estão (D10).

// FailureCell é uma célula-dia da daily_play_summary (campanha × tipo ×
// emissora × dia), reduzida ao que a compensação usa. `OutSlot` é o `out_slot` CRU da
// daily_play_summary (veiculações fora da faixa); a função limita à parte do
// déficit da própria célula (LEAST(deficit, out_slot)), como o drill-in de falhas.
type FailureCell struct {
	StationID uuid.UUID
	TypeID    uuid.UUID
	Day       string // YYYY-MM-DD, no calendário de São Paulo
	Expected  int
	InSlot    int
	Deficit   int
	OutSlot   int
	Bonus     int
}

// MonthTypeFailures é o resultado por mês × emissora × tipo.
//
// Invariantes: FailuresAbsent + FailuresOffSlot == Failures e
// Compensated + Pending == Failures. Failures conta as falhas cujo DIA cai no
// mês; BonusGift conta os bônus cujo DIA cai no mês e que não pagaram falha.
type MonthTypeFailures struct {
	Month             string // YYYY-MM
	StationID         uuid.UUID
	TypeID            uuid.UUID
	Expected          int
	InSlot            int
	Failures          int
	FailuresAbsent    int
	FailuresOffSlot   int
	Compensated       int
	Pending           int
	LastCompensatedOn string // YYYY-MM-DD do último bônus que pagou falha deste mês; "" = nenhum
	FailureDays       []string
	BonusGift         int
}

type stationType struct{ station, typ uuid.UUID }

type monthStationType struct {
	month string
	stationType
}

type pendingFailure struct {
	day       string
	month     string
	remaining int
}

// CompensateByMonth percorre, por (emissora, tipo), os dias em ordem. Em cada
// dia: (1) o bônus do dia paga as falhas pendentes de dias ANTERIORES, da mais
// antiga para a mais nova; (2) o que sobra vira bonificação do mês do dia; (3)
// só então o déficit do dia entra na fila. Na mesma célula-dia não há bônus com
// déficit (bônus só existe depois da cota fechada), então a ordem (1)→(3) só
// decide o caso de borda de um override.
//
// Pré-condições: todas as células são de UMA campanha; Day é YYYY-MM-DD com
// zeros (calendário de São Paulo); (emissora, tipo, dia) não deve repetir (o
// chamador funde as células); se repetir, o bônus de um dia nunca paga falha do
// mesmo dia, e uma falha repetida aparece duas vezes em FailureDays.
//
// Linha sem falha e sem bonificação não sai. A saída é ordenada por mês,
// emissora e tipo (texto do uuid), e nunca é nil.
func CompensateByMonth(cells []FailureCell) []MonthTypeFailures {
	byPair := map[stationType][]FailureCell{}
	for _, c := range cells {
		k := stationType{c.StationID, c.TypeID}
		byPair[k] = append(byPair[k], c)
	}

	acc := map[monthStationType]*MonthTypeFailures{}
	get := func(month string, k stationType) *MonthTypeFailures {
		key := monthStationType{month, k}
		if m, ok := acc[key]; ok {
			return m
		}
		m := &MonthTypeFailures{Month: month, StationID: k.station, TypeID: k.typ, FailureDays: []string{}}
		acc[key] = m
		return m
	}

	for k, cs := range byPair {
		sort.SliceStable(cs, func(i, j int) bool { return cs[i].Day < cs[j].Day })
		var queue []pendingFailure
		for _, c := range cs {
			month := c.Day[:7]
			bonus := max(c.Bonus, 0)
			for bonus > 0 && len(queue) > 0 && queue[0].day < c.Day {
				head := &queue[0]
				take := min(bonus, head.remaining)
				head.remaining -= take
				bonus -= take
				paid := get(head.month, k)
				paid.Compensated += take
				if c.Day > paid.LastCompensatedOn {
					paid.LastCompensatedOn = c.Day
				}
				if head.remaining == 0 {
					queue = queue[1:]
				}
			}
			cur := get(month, k)
			cur.BonusGift += bonus
			cur.Expected += c.Expected
			cur.InSlot += c.InSlot
			if c.Deficit > 0 {
				off := min(max(c.OutSlot, 0), c.Deficit)
				cur.Failures += c.Deficit
				cur.FailuresOffSlot += off
				cur.FailuresAbsent += c.Deficit - off
				cur.FailureDays = append(cur.FailureDays, c.Day)
				queue = append(queue, pendingFailure{day: c.Day, month: month, remaining: c.Deficit})
			}
		}
	}

	out := make([]MonthTypeFailures, 0, len(acc))
	for _, m := range acc {
		if m.Failures == 0 && m.BonusGift == 0 {
			continue
		}
		m.Pending = m.Failures - m.Compensated
		out = append(out, *m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Month != out[j].Month {
			return out[i].Month < out[j].Month
		}
		if si, sj := out[i].StationID.String(), out[j].StationID.String(); si != sj {
			return si < sj
		}
		return out[i].TypeID.String() < out[j].TypeID.String()
	})
	return out
}
