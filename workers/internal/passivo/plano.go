// Package passivo lança como veiculado o déficit de antes do corte da
// plataforma anterior (spec do hub 2026-12-15-cs-falhas-a-confirmar-design §4.2,
// E7): cada célula-dia com déficit recebe tantas veiculações manuais quanto o
// déficit, pelo mesmo caminho da manual da tela (catalog.CreateManual). O
// comando é cmd/passivo-plataforma-anterior; o runbook,
// docs/operations/passivo-plataforma-anterior.md.
package passivo

import (
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"

	"radiocheck/internal/calendar"
)

// Nota é a manual_note EXATA de toda manual do passivo. O --desfazer apaga por
// ela: mudar o texto deixa as linhas já gravadas fora do alcance do --desfazer.
const Nota = "Plataforma anterior: registrada como veiculada no corte de 01/09/2026."

// CorteDaNota é o corte que a Nota declara. O --corte pode recuar (recortar um
// pedaço do passivo), nunca passar dele: a manual de 01/09 em diante diria
// "corte de 01/09/2026" sem ser verdade.
const CorteDaNota = "2026-09-01"

// Os motivos de célula pulada. O relatório agrupa por eles.
const (
	motivoForaDoPeriodo = "dia fora do período da campanha (a manual entraria como out_date)"
	motivoSemVinculo    = "nenhum material do tipo vinculado à emissora na campanha"
	motivoSemMaterial   = "nenhum material vinculado vale para a regra do dia (carve-out)"
	motivoSemFaixa      = "sem regra nem ajuste no dia: não se inventa horário"

	// motivoAnomaliaAnterior: a célula já tem manual do passivo fora de in_slot
	// (a ANOMALIA de uma execução anterior). Gravar de novo só empilharia outra
	// manual fantasma: a célula fica como está até alguém olhar.
	motivoAnomaliaAnterior = "ANOMALIA em execução anterior: a célula já tem manual do passivo fora de in_slot (não grava mais nada nela; chame o Dereck)"

	// motivoNaoFechouAntes: a célula já tem manual do passivo (todas in_slot) e
	// ainda tem déficit — uma execução anterior gravou nela e ela não fechou, ou
	// fechou e mudou depois. Causas: a categoria gravada mudou no fechamento (o
	// fechamento da manual reclassifica a célula pela regra de agora e alguma
	// tocada sai de in_slot — regra editada durante a execução, ou desatualizada
	// sem a conferência de antes ver); execução que parou no meio da célula (o
	// limite da célula estourou, o segundo Ctrl-C, deploy, kill: o primeiro
	// Ctrl-C sozinho termina a célula); ou a célula mudou depois do lançamento
	// (cota aumentada, tocada ignorada ou retratada, recat aplicado). Gravar de
	// novo empilharia manuais além do déficit original: é caso de olhar.
	motivoNaoFechouAntes = "ANOMALIA em execução anterior: a célula já tem manual do passivo e ainda tem déficit " +
		"(não fechou — categoria mudou no fechamento, ou execução parada no meio da célula — " +
		"ou a célula mudou depois do lançamento: cota aumentada, tocada ignorada/retratada, recat aplicado); " +
		"não grava mais nada nela; chame o Dereck"

	// motivoCategoriaDesatualizada: a conferência só de leitura de antes de gravar
	// (catalog.StaleCellDayCategories: o categorizer.Settle em memória com as
	// regras de agora, contra as categorias gravadas) acusou alguma tocada da
	// célula cuja categoria gravada não é a das regras de agora, em qualquer
	// sentido. A manual refecharia a célula e reescreveria essas tocadas, que não
	// são do passivo: in_slot que cai fora da faixa deixa a célula com déficit;
	// out_slot que cai dentro rouba a vaga da manual e a automática real vira
	// bonus (com uma manual a mais). Nada é gravado nela; no ensaio aparece
	// igual, para o Dereck ver antes.
	motivoCategoriaDesatualizada = "ANOMALIA: categoria gravada desatualizada (o fechamento mudaria tocadas que não são do passivo); " +
		"o passivo não grava nesta célula; chame o Dereck"

	// motivoSemParticao: detections (e detection_campaigns, que a espelha) não
	// tem partição para o mês do dia; o INSERT estouraria 23514 e pararia o
	// --aplicar inteiro.
	motivoSemParticao = "sem partição de detections para o mês (o INSERT seria recusado)"

	// motivoSemEspaco: algum instante sairia da faixa, do dia (em São Paulo) ou
	// cairia no corte ou depois — só com faixa de menos segundos que o déficit + 1
	// (mais os segundos já ocupados na célula, que o desvia pula).
	motivoSemEspaco = "faixa sem espaço para N manuais (N = o déficit): o instante sairia da faixa, do dia em São Paulo ou do corte"

	// motivoFim2400: alguma faixa que o categorizador considera no dia termina em
	// 24:00. O settleCellDay a lê como 00:00 (bug de fora do passivo): a manual
	// entraria out_slot e refecharia a célula rebaixando automáticas in_slot.
	motivoFim2400 = "faixa do dia termina em 24:00: o categorizador lê 00:00 e a manual rebaixaria a célula (troque o fim para 23:59 na tela)"
)

// faixa é uma faixa horária em segundos desde a meia-noite (São Paulo).
type faixa struct{ ini, fim int }

// regra é o recorte de uma distribution_rule que o plano usa.
type regra struct {
	inicio, fim string // YYYY-MM-DD, inclusivos
	mascara     int16  // bit 0 = domingo … bit 6 = sábado (EXTRACT(DOW))
	faixa       faixa
	materiais   []uuid.UUID // vazio = vale para o tipo todo; preenchido = carve-out (0043)
}

// cobre: a regra vale no dia (vigência + dia da semana) — a mesma decisão de
// categorizer.RuleCoversDay e do `expected` da daily_play_summary.
func (r regra) cobre(dia string) bool {
	if dia < r.inicio || dia > r.fim {
		return false
	}
	return (1<<int(diaCivil(dia).Weekday()))&int(r.mascara) != 0
}

func (r regra) nomeia(m uuid.UUID) bool {
	for _, x := range r.materiais {
		if x == m {
			return true
		}
	}
	return false
}

// celula é uma célula-dia com déficit (campanha × tipo × emissora × dia).
type celula struct {
	tipo, emissora         uuid.UUID
	nomeTipo, nomeEmissora string
	dia                    string // YYYY-MM-DD (São Paulo)
	deficit                int
	foraDoHorario          int // out_slot da célula: vira bonus quando a cota fecha
}

// contexto é o que o plano de uma célula precisa saber da campanha.
type contexto struct {
	corte       string      // YYYY-MM-DD: todo instante tem de cair antes da meia-noite (SP) deste dia
	inicio, fim string      // período da campanha, YYYY-MM-DD
	regras      []regra     // TODAS as regras da célula (campanha × tipo × emissora), de qualquer dia
	ajuste      *faixa      // a faixa do override do dia; nil = sem override
	vinculados  []uuid.UUID // materiais do tipo vinculados à emissora na campanha, do mais antigo ao mais novo
	ocupados    []time.Time // as tocadas já gravadas na célula: nenhum instante cai no segundo de uma delas
}

// plano: as manuais de uma célula — o material e os instantes.
type plano struct {
	material  uuid.UUID
	instantes []time.Time
}

// planeja decide o material e os instantes de uma célula; devolve o motivo
// quando a célula é pulada.
//
// A faixa é a que o categorizador usa para decidir in_slot
// (categorizer.inAnyWindow): com override no dia, a faixa DELE é a única
// considerada — mesmo que alguma regra cubra o dia; sem override, a da regra
// do dia que começa mais cedo e aceita um material vinculado. O material
// respeita o carve-out (migration 0043): regra com material_ids só aceita
// esses; regra geral só aceita material que nenhuma regra da célula nomeia.
// Todas as manuais da célula vão numa faixa só: a cota é do dia, não da faixa.
func planeja(c celula, cx contexto) (plano, string) {
	if c.dia < cx.inicio || c.dia > cx.fim {
		return plano{}, motivoForaDoPeriodo
	}
	if len(cx.vinculados) == 0 {
		return plano{}, motivoSemVinculo
	}
	nomeados := map[uuid.UUID]bool{}
	for _, r := range cx.regras {
		for _, m := range r.materiais {
			nomeados[m] = true
		}
	}
	var doDia []regra
	for _, r := range cx.regras {
		if r.cobre(c.dia) {
			doDia = append(doDia, r)
		}
	}
	sort.SliceStable(doDia, func(i, j int) bool { return doDia[i].faixa.ini < doDia[j].faixa.ini })
	if terminaEm2400(cx.ajuste, doDia) {
		return plano{}, motivoFim2400
	}

	material, f, achou := uuid.Nil, faixa{}, false
	for _, r := range doDia {
		if m, ok := materialDaRegra(r, cx.vinculados, nomeados); ok {
			material, f, achou = m, r.faixa, true
			break
		}
	}
	if cx.ajuste != nil {
		f = *cx.ajuste
		if !achou {
			material, achou = materialLivre(c.dia, cx.regras, cx.vinculados)
		}
	} else if len(doDia) == 0 {
		return plano{}, motivoSemFaixa
	}
	if !achou {
		return plano{}, motivoSemMaterial
	}
	ins := desvia(instantes(c.dia, f, c.deficit), cx.ocupados)
	if !cabem(c.dia, f, cx.corte, ins) {
		return plano{}, motivoSemEspaco
	}
	return plano{material: material, instantes: ins}, ""
}

// cabem é a guarda dos instantes: todos no dia da célula em São Paulo, dentro da
// faixa e antes da meia-noite (SP) do corte. Com passo = (fim−ini) ÷ (n+1) isso
// sempre vale; só falha com faixa de menos segundos que n+1, quando o passo
// mínimo de 1 s empurra os últimos para fora (ou quando o desvio dos segundos
// ocupados passa do fim de uma faixa assim estreita) — e aí a manual cairia em
// outro dia (outra célula) ou fora da faixa.
func cabem(dia string, f faixa, corte string, ins []time.Time) bool {
	d, c := diaCivil(dia), diaCivil(corte)
	base := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, calendar.BR)
	limite := time.Date(c.Year(), c.Month(), c.Day(), 0, 0, 0, 0, calendar.BR)
	ini := base.Add(time.Duration(f.ini) * time.Second)
	fim := base.Add(time.Duration(f.fim) * time.Second)
	for _, q := range ins {
		if q.In(calendar.BR).Format("2006-01-02") != dia || q.Before(ini) || q.After(fim) || !q.Before(limite) {
			return false
		}
	}
	return true
}

// terminaEm2400: alguma faixa que o categorizador considera no dia termina em 24:00 —
// a do ajuste, se houver (ela é a única); senão a de qualquer regra que cobre o
// dia, mesmo que o passivo fosse usar outra: o settleCellDay refecha a célula
// inteira com todas elas, e lê 24:00 como 00:00 (time.Parse("15:04:05") falha
// calado). Uma manual ali entra out_slot e rebaixa a out_slot a automática que o
// recat SQL tinha posto in_slot; o --desfazer não desfaz isso.
func terminaEm2400(ajuste *faixa, doDia []regra) bool {
	const meiaNoite = 24 * 3600
	if ajuste != nil {
		return ajuste.fim >= meiaNoite
	}
	for _, r := range doDia {
		if r.faixa.fim >= meiaNoite {
			return true
		}
	}
	return false
}

// materialDaRegra: o primeiro vinculado que a regra aceita.
func materialDaRegra(r regra, vinculados []uuid.UUID, nomeados map[uuid.UUID]bool) (uuid.UUID, bool) {
	for _, m := range vinculados {
		if len(r.materiais) > 0 {
			if r.nomeia(m) {
				return m, true
			}
			continue
		}
		if !nomeados[m] {
			return m, true
		}
	}
	return uuid.Nil, false
}

// materialLivre: com override e sem regra do dia que aceite um vinculado,
// qualquer vinculado serve — menos o carve-out fora do período das regras que o
// nomeiam (categorizer.carvedOutsidePeriod: viraria out_date).
func materialLivre(dia string, regras []regra, vinculados []uuid.UUID) (uuid.UUID, bool) {
	for _, m := range vinculados {
		nomeado, noPeriodo := false, false
		for _, r := range regras {
			if !r.nomeia(m) {
				continue
			}
			nomeado = true
			if dia >= r.inicio && dia <= r.fim {
				noPeriodo = true
			}
		}
		if !nomeado || noPeriodo {
			return m, true
		}
	}
	return uuid.Nil, false
}

// instantes espalha n tocadas dentro da faixa do dia, em São Paulo:
// ini+passo, ini+2·passo, …, com passo = (fim−ini) ÷ (n+1) e no mínimo 1 s.
// Nunca encosta nas bordas; a tolerância de ±15 min do categorizador
// (SlotToleranceSeconds) fica de folga.
func instantes(dia string, f faixa, n int) []time.Time {
	if n <= 0 {
		return nil
	}
	d := diaCivil(dia)
	base := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, calendar.BR)
	passo := max((f.fim-f.ini)/(n+1), 1)
	out := make([]time.Time, n)
	for i := range out {
		out[i] = base.Add(time.Duration(f.ini+passo*(i+1)) * time.Second)
	}
	return out
}

// desvia empurra para o segundo livre seguinte o instante que cairia no mesmo
// segundo de uma tocada já gravada na célula (ocupados) ou de um instante
// anterior do próprio plano. Os instantes são determinísticos (ini + k·passo, em
// minutos redondos na faixa comum), e uma manual da tela costuma estar num
// minuto redondo: duas tocadas no mesmo instante empatam no fechamento — no
// settleCellDay a nova perde o desempate, no recat SQL desempata o id — e
// parecem uma duplicata na grade. Meio segundo conta como o segundo. A ordem se
// mantém; quem confere se o desvio ainda cabe na faixa é o cabem.
func desvia(ins []time.Time, ocupados []time.Time) []time.Time {
	if len(ocupados) == 0 {
		return ins
	}
	usados := make(map[int64]bool, len(ocupados)+len(ins))
	for _, q := range ocupados {
		usados[q.Unix()] = true
	}
	for i, q := range ins {
		for usados[q.Unix()] {
			q = q.Add(time.Second)
		}
		usados[q.Unix()] = true
		ins[i] = q
	}
	return ins
}

// diaCivil lê YYYY-MM-DD (vem do banco, já validado).
func diaCivil(dia string) time.Time {
	t, err := time.Parse("2006-01-02", dia)
	if err != nil {
		panic(fmt.Sprintf("passivo: dia inválido %q: %v", dia, err))
	}
	return t
}
