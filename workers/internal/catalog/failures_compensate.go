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
//
// Desde a spec do hub 2026-12-15-cs-falhas-a-confirmar-design (§3, §4.1) a
// conta do CS mora no HUB, que cruza as falhas com a confirmação da CS. Daqui
// sai, além dos campos de sempre (o hub antigo segue lendo até o deploy do
// novo), cada DIA da linha com falha ou bônus: FailureDay.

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

// FailureDay é um dia de uma emissora × tipo com falha ou bônus — o insumo da
// conta do hub (spec do hub 2026-12-15 §4.1). Failures é o déficit da
// célula-dia; FailuresOffSlot, a parte dele que tocou fora da faixa
// (min(max(out_slot,0), déficit), a mesma quebra da linha); Bonus, a categoria
// bonus do dia, nunca negativa, tenha ela pago falha ou não. out_date não entra (D9).
type FailureDay struct {
	Day             string `json:"day"`
	Failures        int    `json:"failures"`
	FailuresOffSlot int    `json:"failures_off_slot"`
	Bonus           int    `json:"bonus"`
}

// MonthTypeFailures é o resultado por mês × emissora × tipo.
//
// Invariantes: FailuresAbsent + FailuresOffSlot == Failures e
// Compensated + Pending == Failures. Failures conta as falhas cujo DIA cai no
// mês; BonusGift conta os bônus cujo DIA cai no mês e que não pagaram falha.
// Days soma Failures e FailuresOffSlot.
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
	// Days: os dias DESTE mês com falha ou bônus, em ordem crescente; nunca nil.
	Days []FailureDay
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
// decide o caso de borda de um override. Todo dia com falha ou bônus vira um
// FailureDay do mês dele, com o bônus INTEIRO do dia.
//
// Pré-condições: todas as células são de UMA campanha; Day é YYYY-MM-DD com
// zeros (calendário de São Paulo); (emissora, tipo, dia) não deve repetir (o
// chamador funde as células). Se repetir, nada é fundido aqui: cada repetição é
// um dia à parte, na ordem de entrada (a ordenação por dia é estável) — vira a
// SUA entrada em Days (o mesmo Day aparece de novo, cada entrada com o déficit,
// o fora do horário e o bônus dela; nada é somado), a falha dela entra de novo
// em FailureDays, e o bônus de uma repetição nunca paga a falha da outra (só
// paga dia estritamente anterior).
//
// A linha sai quando o mês tem falha ou QUALQUER bônus (Days não vazio) —
// inclusive o mês cujo bônus pagou tudo, com Failures e BonusGift zerados: o
// hub refaz a conta e precisa dele (spec do hub 2026-12-15 §4.1). A saída é
// ordenada por mês, emissora e tipo (texto do uuid), e nunca é nil.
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
		m := &MonthTypeFailures{Month: month, StationID: k.station, TypeID: k.typ,
			FailureDays: []string{}, Days: []FailureDay{}}
		acc[key] = m
		return m
	}

	for k, cs := range byPair {
		sort.SliceStable(cs, func(i, j int) bool { return cs[i].Day < cs[j].Day })
		var queue []pendingFailure
		for _, c := range cs {
			month := c.Day[:7]
			dayBonus := max(c.Bonus, 0)
			bonus := dayBonus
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
			day := FailureDay{Day: c.Day, Bonus: dayBonus}
			if c.Deficit > 0 {
				off := min(max(c.OutSlot, 0), c.Deficit)
				cur.Failures += c.Deficit
				cur.FailuresOffSlot += off
				cur.FailuresAbsent += c.Deficit - off
				cur.FailureDays = append(cur.FailureDays, c.Day)
				queue = append(queue, pendingFailure{day: c.Day, month: month, remaining: c.Deficit})
				day.Failures, day.FailuresOffSlot = c.Deficit, off
			}
			if day.Failures > 0 || day.Bonus > 0 {
				cur.Days = append(cur.Days, day)
			}
		}
	}

	out := make([]MonthTypeFailures, 0, len(acc))
	for _, m := range acc {
		// A linha existe quando o mês tem falha ou QUALQUER bônus (spec do hub
		// 2026-12-15 §4.1). Antes ela só saía com falha ou sobra de bônus, e o
		// mês cujo bônus pagou tudo sumia — o hub precisa dele para a conta.
		if len(m.Days) == 0 {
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
