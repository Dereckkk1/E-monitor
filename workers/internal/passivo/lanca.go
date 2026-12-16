package passivo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"radiocheck/internal/calendar"
	"radiocheck/internal/catalog"
	"radiocheck/internal/categorizer"
)

// Opcoes é o pedido, já validado pelo comando (cmd/passivo-plataforma-anterior).
type Opcoes struct {
	Corte    string     // YYYY-MM-DD: só células-dia ANTES deste dia
	Aplicar  bool       // false = ensaio: nada grava
	Desfazer bool       // o comando escolhe entre Lanca e Desfaz por ele
	Ator     uuid.UUID  // manual_by das manuais (obrigatório para Lanca gravar)
	So       *uuid.UUID // nil = todas as campanhas não canceladas
	Lote     int        // a cada Lote gravações/apagamentos: progresso + Pausa
	Pausa    time.Duration

	limiteCelula time.Duration // 0 = LimiteDaCelula; os testes encurtam
}

// LimiteDaCelula: quanto uma célula do --aplicar (as manuais dela, uma
// transação cada, e a releitura do fim) pode levar. Ela roda sem o cancelamento
// do Ctrl-C para não ficar pela metade; sem limite, um banco travado a prendia
// para sempre, com o Ctrl-C já dado (a revisão reproduziu). Uma célula são no
// máximo N manuais (a cota do dia) de milissegundos cada: 2 min é folga de
// sobra, e fica acima do lock_timeout do --aplicar (30 s, no comando), que
// costuma desistir antes com o erro do banco.
const LimiteDaCelula = 2 * time.Minute

// ErrCelulaPelaMetade: o --aplicar parou DENTRO de uma célula, com parte das
// manuais dela já gravadas (o limite da célula estourou, ou o banco recusou uma
// delas). A célula fica com manual do passivo e déficit: a próxima execução a
// pula como ANOMALIA (motivoNaoFechouAntes) e sai 3. Nunca se grava de novo
// nela; é caso de olhar.
var ErrCelulaPelaMetade = errors.New("a célula em curso ficou pela metade: a próxima execução a pula como ANOMALIA e sai 3 — chame o Dereck")

// pulada: célula que o plano não cobre, com o motivo (o relatório agrupa por
// ele) e, quando há, o detalhe desta célula.
type pulada struct {
	celula
	motivo  string
	detalhe string
}

// Resultado é o relatório de uma campanha no lançamento.
type Resultado struct {
	campanha
	celulas    int      // células-dia com déficit antes do corte
	aCriar     int      // manuais planejadas
	criadas    int      // manuais gravadas (só com Aplicar)
	mudaram    int      // só com Aplicar: células cujo déficit relido antes de gravar não era o do planejamento
	viramBonus int      // tocadas fora da faixa que viram bonus: no ensaio, a previsão; no --aplicar, só das células que fecharam sem anomalia
	puladas    []pulada // inclusive as da conferência de antes de gravar (motivoCategoriaDesatualizada)
	anomalias  []string // manual gravada que não entrou como in_slot (a célula parou ali), ou célula que não fechou
	sobra      int      // só com Aplicar: o déficit antes do corte que sobrou na campanha
}

// Lanca roda o ensaio (op.Aplicar = false) ou grava as manuais, campanha por
// campanha. Reentrante: lê o déficit de AGORA, então rodar de novo só preenche o
// que sobrou. Cada manual é uma transação (catalog.CreateManual): parar no meio
// (erro, Ctrl-C) deixa o banco consistente, e o relatório parcial volta junto
// do erro. progresso recebe uma linha a cada op.Lote manuais gravadas; a pausa
// vem no fim da célula em que a linha saiu.
//
// O Ctrl-C (ctx cancelado) não para uma célula no meio: as manuais dela e a
// releitura de que ela fechou rodam sem o cancelamento, e o Lanca para antes da
// célula seguinte (ou na pausa). Mas com limite (LimiteDaCelula): com o banco
// travado na célula em curso, o limite estoura e o Lanca volta com o erro —
// ErrCelulaPelaMetade quando parte das manuais dela já entrou (com o Ctrl-C já
// dado, o comando sai 130; sem, 1). O segundo Ctrl-C (o comando devolve os
// sinais ao padrão no primeiro) mata o processo na hora. Célula com manual do
// passivo e déficit vai para as puladas como ANOMALIA na reexecução (sai 3);
// depois de um 130 limpo, rodar de novo continua de onde parou. Uma célula são
// no máximo N manuais (a cota do dia).
//
// Antes de gravar cada célula (e no ensaio), a conferência só de leitura da
// categoria (categoriaDesatualizada): se o fechamento da manual mudaria a
// categoria de alguma tocada já gravada — em qualquer sentido —, a célula vai
// para as puladas como ANOMALIA e nada é gravado nela. Toda célula gravada é
// relida no fim (a segunda rede: o que mudou entre a conferência e a gravação):
// se o déficit não zerou, é ANOMALIA, como a manual que não entra in_slot.
//
// Com op.Aplicar, a primeira coisa é a trava do passivo (trava.go): com outra
// execução viva, ErrOutraExecucao e nada é gravado.
func Lanca(ctx context.Context, pool *pgxpool.Pool, op Opcoes, progresso io.Writer) ([]Resultado, error) {
	if op.Aplicar {
		solta, err := trava(ctx, pool)
		if err != nil {
			return nil, err
		}
		defer solta()
	}
	dets := catalog.NewDetections(pool)
	lote := max(op.Lote, 1)
	limite := op.limiteCelula
	if limite <= 0 {
		limite = LimiteDaCelula
	}
	camps, err := campanhasDoPassivo(ctx, pool, op.Corte, op.So)
	if err != nil {
		return nil, fmt.Errorf("campanhas: %w", err)
	}
	var out []Resultado
	gravadas := 0
	// particao: o mês (YYYY-MM) tem partição de detections? Uma consulta ao
	// catálogo por mês, na execução inteira.
	particoes := map[string]bool{}
	particao := func(dia string) (bool, error) {
		mes := dia[:7]
		if tem, ok := particoes[mes]; ok {
			return tem, nil
		}
		d := diaCivil(dia)
		tem, err := dets.HasPartitionFor(ctx, time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, calendar.BR))
		if err != nil {
			return false, err
		}
		particoes[mes] = tem
		return tem, nil
	}
	for _, c := range camps {
		cels, err := celulasComDeficit(ctx, pool, c.id, op.Corte)
		if err != nil {
			return out, fmt.Errorf("células de %q: %w", c.nome, err)
		}
		if len(cels) == 0 {
			continue
		}
		regras, err := regrasDaCampanha(ctx, pool, c.id)
		if err != nil {
			return out, fmt.Errorf("regras de %q: %w", c.nome, err)
		}
		ajustes, err := ajustesDaCampanha(ctx, pool, c.id, op.Corte)
		if err != nil {
			return out, fmt.Errorf("ajustes de %q: %w", c.nome, err)
		}
		vinc, err := vinculadosDaCampanha(ctx, pool, c.id)
		if err != nil {
			return out, fmt.Errorf("vínculos de %q: %w", c.nome, err)
		}
		jaLancadas, err := celulasJaLancadas(ctx, pool, c.id, op.Corte)
		if err != nil {
			return out, fmt.Errorf("células já lançadas de %q: %w", c.nome, err)
		}

		res := Resultado{campanha: c, celulas: len(cels)}
		for _, cel := range cels {
			if err := ctx.Err(); err != nil {
				return append(out, res), err
			}
			k := chaveTE{tipo: cel.tipo, emissora: cel.emissora}
			// Manual do passivo numa célula que ainda tem déficit: uma execução
			// anterior gravou nela e ela não fechou. Nunca se grava de novo.
			if motivo, ok := jaLancadas[chaveTED{chaveTE: k, dia: cel.dia}]; ok {
				res.puladas = append(res.puladas, pulada{celula: cel, motivo: motivo})
				continue
			}
			tem, err := particao(cel.dia)
			if err != nil {
				return append(out, res), fmt.Errorf("partição de %s: %w", cel.dia[:7], err)
			}
			if !tem {
				res.puladas = append(res.puladas, pulada{celula: cel, motivo: motivoSemParticao})
				continue
			}
			cx := contexto{corte: op.Corte, inicio: c.inicio, fim: c.fim, regras: regras[k], vinculados: vinc[k]}
			if f, ok := ajustes[chaveTED{chaveTE: k, dia: cel.dia}]; ok {
				cx.ajuste = &f
			}
			if cx.ocupados, err = tocadasDaCelula(ctx, pool, c.id, cel); err != nil {
				return append(out, res), fmt.Errorf("tocadas de %q · %s · %s · %s: %w",
					c.nome, cel.nomeEmissora, cel.nomeTipo, cel.dia, err)
			}
			p, motivo := planeja(cel, cx)
			if motivo != "" {
				res.puladas = append(res.puladas, pulada{celula: cel, motivo: motivo})
				continue
			}
			if op.Aplicar {
				// O déficit lido no começo da campanha pode ter caído: relê a
				// célula e grava só o que sobra nela AGORA.
				agora, fora, err := estadoDaCelula(ctx, pool, c.id, cel)
				if err != nil {
					return append(out, res), fmt.Errorf("reler %q · %s · %s · %s: %w",
						c.nome, cel.nomeEmissora, cel.nomeTipo, cel.dia, err)
				}
				cel.foraDoHorario = fora
				if agora != cel.deficit {
					res.mudaram++
					cel.deficit = agora
					if agora == 0 {
						continue
					}
					// Quem mudou a célula pode ter entrado num segundo que o plano usaria.
					if cx.ocupados, err = tocadasDaCelula(ctx, pool, c.id, cel); err != nil {
						return append(out, res), fmt.Errorf("tocadas de %q · %s · %s · %s: %w",
							c.nome, cel.nomeEmissora, cel.nomeTipo, cel.dia, err)
					}
					if p, motivo = planeja(cel, cx); motivo != "" {
						res.puladas = append(res.puladas, pulada{celula: cel, motivo: motivo})
						continue
					}
				}
			}
			// A conferência de antes de gravar (só lê; no ensaio também): o
			// fechamento da manual não pode mudar a categoria de nenhuma tocada
			// que já está na célula.
			detalhe, err := categoriaDesatualizada(ctx, dets, c.id, cel)
			if err != nil {
				return append(out, res), fmt.Errorf("conferir a categoria de %q · %s · %s · %s: %w",
					c.nome, cel.nomeEmissora, cel.nomeTipo, cel.dia, err)
			}
			if detalhe != "" {
				res.puladas = append(res.puladas, pulada{celula: cel, motivo: motivoCategoriaDesatualizada, detalhe: detalhe})
				continue
			}
			res.aCriar += len(p.instantes)
			if !op.Aplicar {
				res.viramBonus += cel.foraDoHorario
				continue
			}

			// Daqui ao fim da célula, sem o cancelamento do Ctrl-C (ver o godoc),
			// mas com limite: o Ctrl-C é visto antes da célula seguinte ou na
			// pausa; o banco travado na célula estoura o limite.
			celCtx, fimDaCelula := context.WithTimeout(context.WithoutCancel(ctx), limite)
			naCelula := 0
			falhou := func(oque string, err error) error {
				return erroNaCelula(c, cel, oque, naCelula, len(p.instantes), celCtx, limite, err)
			}
			anomalia, pausar := "", false
			for _, quando := range p.instantes {
				det, err := dets.CreateManual(celCtx, catalog.CreateManualInput{
					StationID: cel.emissora, CommercialID: p.material, CampaignID: c.id,
					DetectedAt: quando, ManualBy: op.Ator, ManualNote: Nota,
				})
				if err != nil {
					fimDaCelula()
					return append(out, res), falhou("gravar", err)
				}
				naCelula++
				res.criadas++
				gravadas++
				if gravadas%lote == 0 {
					fmt.Fprintf(progresso, "  … %d manuais gravadas\n", gravadas)
					pausar = true
				}
				if det.Category != categorizer.CatInSlot {
					anomalia = fmt.Sprintf("%s · %s · %s: a manual das %s entrou como %s; a célula parou aqui",
						cel.nomeEmissora, cel.nomeTipo, cel.dia,
						quando.In(calendar.BR).Format("15:04:05"), det.Category)
					break
				}
			}
			if anomalia == "" {
				// A segunda rede. Toda manual entrou in_slot, mas o fechamento de
				// cada uma reclassifica a célula INTEIRA pelas regras de agora:
				// se elas mudaram depois da conferência (regra ou ajuste editado
				// no meio da célula), uma tocada in_slot — automática ou a manual
				// anterior — cai para out_slot e a cota não fecha. Só relendo
				// se sabe.
				sobrou, _, err := estadoDaCelula(celCtx, pool, c.id, cel)
				if err != nil {
					fimDaCelula()
					return append(out, res), falhou("reler depois de gravar", err)
				}
				if sobrou != 0 {
					anomalia = fmt.Sprintf("%s · %s · %s: a célula não fechou (déficit %d depois das manuais): "+
						"alguma tocada mudou de categoria no fechamento (regra ou ajuste mudou durante a gravação "+
						"da célula, ou categoria desatualizada que a conferência de antes não viu)",
						cel.nomeEmissora, cel.nomeTipo, cel.dia, sobrou)
				}
			}
			fimDaCelula()
			if anomalia != "" {
				res.anomalias = append(res.anomalias, anomalia)
			} else {
				// A célula fechou sem anomalia: a cota completou e a de fora da
				// faixa virou bonus. Conta antes da pausa (um Ctrl-C nela não
				// apaga o que já aconteceu).
				res.viramBonus += cel.foraDoHorario
			}
			if pausar {
				if err := espera(ctx, op.Pausa); err != nil {
					return append(out, res), err
				}
			}
		}
		if op.Aplicar {
			sobra, err := deficitAntesDoCorte(ctx, pool, c.id, op.Corte)
			if err != nil {
				return append(out, res), fmt.Errorf("déficit que sobrou em %q: %w", c.nome, err)
			}
			res.sobra = sobra
		}
		out = append(out, res)
	}
	return out, nil
}

// maxDetalhe: quantas tocadas a linha de detalhe da célula desatualizada lista.
const maxDetalhe = 5

// categoriaDesatualizada é a conferência de antes de gravar: SÓ LÊ
// (catalog.StaleCellDayCategories roda o categorizer.Settle em memória sobre a
// mesma entrada do fechamento — regras, override e tocadas gravadas da célula —
// e compara com as categorias gravadas). Devolve "" com a célula coerente, ou o
// detalhe das tocadas cuja categoria o fechamento mudaria, em qualquer sentido:
//   - in_slot gravada que as regras de agora põem fora da faixa: a manual entra
//     in_slot, o fechamento rebaixa a automática a out_slot e a célula não fecha;
//   - out_slot gravada que as regras de agora põem dentro: a view mostra déficit
//     a mais, o passivo grava manual a mais e o fechamento rebaixa a automática
//     real a bonus — sem nenhuma releitura acusar (o déficit fecha).
//
// A releitura depois de gravar continua como segunda rede (só pega o primeiro
// sentido, e só o que mudar entre esta conferência e a gravação). O dry-run do
// backfill-recategorize (passo 3 do runbook) é a visão geral prévia, do banco
// inteiro; esta conferência é a que decide, célula por célula.
func categoriaDesatualizada(ctx context.Context, dets *catalog.Detections, camp uuid.UUID, c celula) (string, error) {
	d := diaCivil(c.dia)
	stale, err := dets.StaleCellDayCategories(ctx, camp, c.tipo, c.emissora,
		time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, calendar.BR))
	if err != nil || len(stale) == 0 {
		return "", err
	}
	partes := make([]string, 0, min(len(stale), maxDetalhe)+1)
	for i, s := range stale {
		if i == maxDetalhe {
			partes = append(partes, fmt.Sprintf("e mais %d", len(stale)-maxDetalhe))
			break
		}
		quando := s.DetectedAt.In(calendar.BR).Format("15:04:05")
		if s.Projection != s.Settled {
			partes = append(partes, fmt.Sprintf("%s gravada %s, pelas regras de agora %s", quando, s.Projection, s.Settled))
		} else {
			partes = append(partes, fmt.Sprintf("%s gravada %s na tocada-base, pelas regras de agora %s", quando, s.Base, s.Settled))
		}
	}
	return "tocadas: " + strings.Join(partes, "; "), nil
}

// erroNaCelula monta o erro de uma parada DENTRO da célula (gravando ou
// relendo depois de gravar): a célula, quantas manuais dela já entraram e, se
// foi o limite da célula que estourou, o limite. Com parte das manuais gravadas
// (0 < feitas < total), embrulha ErrCelulaPelaMetade: o comando avisa que a
// próxima execução sai 3.
func erroNaCelula(c campanha, cel celula, oque string, feitas, total int,
	celCtx context.Context, limite time.Duration, err error) error {

	if errors.Is(err, context.DeadlineExceeded) && errors.Is(celCtx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("a célula passou do limite de %s sem terminar (banco travado? confira pg_locks): %w", limite, err)
	}
	onde := fmt.Sprintf("%s %q · %s · %s · %s (%d de %d manuais da célula gravadas)",
		oque, c.nome, cel.nomeEmissora, cel.nomeTipo, cel.dia, feitas, total)
	if feitas > 0 && feitas < total {
		return fmt.Errorf("%s: %w: %w", onde, ErrCelulaPelaMetade, err)
	}
	return fmt.Errorf("%s: %w", onde, err)
}

// espera pausa entre lotes sem ignorar o Ctrl-C.
func espera(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ImprimeLancamento escreve o relatório para o Dereck ler: no topo, os avisos
// das consultas prévias (ConsultaAvisos); por campanha, as células, as manuais
// (a criar e criadas), as puladas com o motivo e as anomalias; no fim, os
// totais e as puladas por motivo.
func ImprimeLancamento(w io.Writer, op Opcoes, av Avisos, res []Resultado) {
	modo := "ENSAIO (nada foi gravado)"
	if op.Aplicar {
		modo = "APLICADO"
	}
	fmt.Fprintf(w, "\n=== passivo-plataforma-anterior · %s · corte %s ===\n", modo, op.Corte)
	fmt.Fprintf(w, "nota das manuais: %q\n", Nota)
	av.imprime(w)
	var cel, criar, criadas, pul, bonus, sobra, anom int
	porMotivo := map[string]int{}
	for _, r := range res {
		fmt.Fprintf(w, "\n%s · %s (%s) · %s\n", r.cliente, r.nome, r.status, r.id)
		fmt.Fprintf(w, "  células com déficit: %d · manuais a criar: %d · puladas: %d · fora do horário que vira bônus: %d\n",
			r.celulas, r.aCriar, len(r.puladas), r.viramBonus)
		if op.Aplicar {
			fmt.Fprintf(w, "  manuais criadas: %d · déficit antes do corte que sobrou: %d\n", r.criadas, r.sobra)
			if r.mudaram > 0 {
				fmt.Fprintf(w, "  células com o déficit mudado entre o planejamento e a gravação: %d (gravado o déficit de agora)\n", r.mudaram)
			}
		}
		for _, p := range r.puladas {
			fmt.Fprintf(w, "  pulada: %s · %s · %s · déficit %d · %s\n",
				p.nomeEmissora, p.nomeTipo, p.dia, p.deficit, p.motivo)
			if p.detalhe != "" {
				fmt.Fprintf(w, "    %s\n", p.detalhe)
			}
			porMotivo[p.motivo]++
		}
		for _, a := range r.anomalias {
			fmt.Fprintf(w, "  ANOMALIA: %s\n", a)
		}
		cel += r.celulas
		criar += r.aCriar
		criadas += r.criadas
		pul += len(r.puladas)
		bonus += r.viramBonus
		sobra += r.sobra
		anom += len(r.anomalias)
	}
	fmt.Fprintf(w, "\nTOTAL: %d campanha(s) · %d célula(s) com déficit · %d manual(is) a criar · %d pulada(s) · %d tocada(s) fora do horário viram bônus\n",
		len(res), cel, criar, pul, bonus)
	motivos := make([]string, 0, len(porMotivo))
	for m := range porMotivo {
		motivos = append(motivos, m)
	}
	sort.Strings(motivos)
	for _, m := range motivos {
		fmt.Fprintf(w, "  puladas por motivo · %s: %d\n", m, porMotivo[m])
	}
	if op.Aplicar {
		fmt.Fprintf(w, "APLICADO: %d manual(is) criada(s) · %d anomalia(s) · déficit antes do corte que sobrou: %d\n",
			criadas, anom, sobra)
		return
	}
	fmt.Fprintln(w, "ENSAIO: nada foi gravado. Para gravar: --aplicar --ator <uuid de um admin>.")
}

// Anomalias conta, no resultado de um Lanca, as anomalias desta execução
// (manual que entrou fora de in_slot, célula que não fechou), as células
// puladas por ANOMALIA de execução anterior (manual do passivo fora de in_slot,
// ou manual do passivo com déficit) e as puladas pela conferência de antes de
// gravar (categoria gravada desatualizada — no ensaio também). Qualquer uma: o
// comando sai com o código de anomalia e manda não rodar de novo.
func Anomalias(res []Resultado) (agora, antes, desatualizadas int) {
	for _, r := range res {
		agora += len(r.anomalias)
		for _, p := range r.puladas {
			switch p.motivo {
			case motivoAnomaliaAnterior, motivoNaoFechouAntes:
				antes++
			case motivoCategoriaDesatualizada:
				desatualizadas++
			}
		}
	}
	return agora, antes, desatualizadas
}
