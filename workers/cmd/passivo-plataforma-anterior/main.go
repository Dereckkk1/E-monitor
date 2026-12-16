// passivo-plataforma-anterior lança como veiculado o déficit de antes do corte
// de 01/09/2026 (spec do hub 2026-12-15-cs-falhas-a-confirmar-design §4.2, E7):
// até ali a operação conferia a veiculação em outra plataforma, e o que o
// E-monitor não detectou naquele período não vai mais ser cobrado. Cada
// célula-dia com déficit de campanha NÃO cancelada recebe tantas veiculações
// manuais quanto o déficit, pelo mesmo caminho da manual da tela
// (catalog.CreateManual), sem áudio, com a nota fixa e manual_by = --ator.
//
// Ensaio por padrão. Uso (na VM, dentro do container da API, que já tem
// DATABASE_URL, e dentro de um tmux; runbook em
// docs/operations/passivo-plataforma-anterior.md):
//
//	passivo-plataforma-anterior                                       # ensaio: só o relatório
//	passivo-plataforma-anterior --campanha <uuid>                     # ensaio de uma campanha
//	passivo-plataforma-anterior --aplicar --ator <uuid-de-um-admin>   # grava
//	passivo-plataforma-anterior --desfazer [--ator <uuid>]            # conta as manuais do passivo
//	passivo-plataforma-anterior --desfazer --aplicar [--ator <uuid>]  # apaga e refecha as células
//
// Códigos de saída: 0 ok; 1 erro (inclusive outra execução viva, ou a célula
// presa que passou do limite) — NÃO rode de novo antes de entender; 2 flags; 3
// ANOMALIA — NÃO rode de novo, chame o Dereck (com anomalia o código é 3 mesmo
// que depois venha Ctrl-C ou erro); 130 interrompido (Ctrl-C, SIGTERM) — rodar
// de novo continua de onde parou, a não ser que a mensagem diga que a célula
// em curso ficou pela metade. O primeiro Ctrl-C termina a célula em curso (até
// passivo.LimiteDaCelula); o segundo mata o processo na hora.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"radiocheck/internal/passivo"
)

// Os códigos de saída (o runbook manda por eles).
const (
	saiOK           = 0
	saiErro         = 1   // erro, inclusive outra execução viva: NÃO rode de novo antes de entender
	saiUso          = 2   // flags
	saiAnomalia     = 3   // ANOMALIA (desta execução ou de uma anterior): NÃO rode de novo, chame o Dereck
	saiInterrompido = 130 // Ctrl-C / SIGTERM: o que foi gravado fica; rodar de novo continua de onde parou
)

// Os limites de espera do --aplicar, em toda conexão do pool (RuntimeParams).
// O ensaio fica sem eles: só lê (não segura nada que trave os outros) e o
// Ctrl-C o cancela normalmente — não vale arriscar cortar uma leitura longa.
//
//   - lock_timeout 30s: no --aplicar o comando só espera lock curto — o advisory
//     lock da célula-dia (a ingestão o segura por milissegundos) e as linhas e
//     tabelas do INSERT/UPDATE da manual. Esperar mais de 30 s é alguém
//     segurando o banco (migration, sessão psql esquecida, recat --apply): o
//     banco desiste sozinho (55P03) em vez de o processo morto ficar na fila
//     com a transação aberta. Abaixo do passivo.LimiteDaCelula (2 min), então
//     costuma ser este erro, o mais claro, que aparece.
//   - statement_timeout 5min: as consultas mais longas do --aplicar são as
//     leituras por campanha da daily_play_summary (as mesmas das telas de
//     falha, segundos); dentro da célula tudo é de milissegundos. 5 min só pega
//     o comando realmente preso, sem risco de cortar uma leitura legítima.
//
// var, e não const, só para o teste encurtar o lock_timeout.
var (
	limiteDeLock    = "30s"
	limiteDeComando = "5min"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	segundoSinalMata(ctx, stop)
	codigo := executa(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(codigo)
}

// segundoSinalMata: o primeiro Ctrl-C (ou SIGTERM) cancela o ctx e o comando
// termina a célula em curso (até o passivo.LimiteDaCelula). A partir dele os
// sinais voltam ao padrão do Go (stop): o SEGUNDO Ctrl-C mata o processo na
// hora, sem esperar a célula — que pode ficar pela metade (a próxima execução a
// pula como ANOMALIA e sai 3). Sem isto o NotifyContext seguia engolindo todo
// Ctrl-C até o fim, e com o banco travado nem o segundo saía.
func segundoSinalMata(ctx context.Context, stop func()) {
	go func() {
		<-ctx.Done()
		stop()
	}()
}

// abrePool abre o pool do comando. No ensaio (aplicar = false), TODA conexão
// nasce com default_transaction_read_only = on: um caminho de escrita esquecido
// no ensaio falha no banco (25006) em vez de gravar em produção. No --aplicar,
// com os limites de espera (limiteDeLock, limiteDeComando).
func abrePool(ctx context.Context, dsn string, aplicar bool) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	// O nome da conexão: o runbook acha uma execução viva pelo pg_stat_activity.
	cfg.ConnConfig.RuntimeParams["application_name"] = "passivo-plataforma-anterior"
	if aplicar {
		cfg.ConnConfig.RuntimeParams["lock_timeout"] = limiteDeLock
		cfg.ConnConfig.RuntimeParams["statement_timeout"] = limiteDeComando
	} else {
		cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

// executa roda o comando e devolve o código de saída. O relatório vai para out;
// os erros e o que fazer depois deles, para errOut.
func executa(ctx context.Context, args []string, out, errOut io.Writer) int {
	op, dsn, err := leOpcoes(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return saiOK
		}
		fmt.Fprintln(errOut, "passivo-plataforma-anterior:", err)
		return saiUso
	}
	pool, err := abrePool(ctx, dsn, op.Aplicar)
	if err != nil {
		fmt.Fprintf(errOut, "postgres: %v\n", err)
		return saiErro
	}
	defer pool.Close()

	// --campanha fora do escopo é erro, não um relatório vazio com código 0. No
	// --desfazer a cancelada vale (o que foi lançado sai mesmo assim).
	if op.So != nil {
		if err := passivo.ConfereCampanha(ctx, pool, *op.So, op.Desfazer); err != nil {
			fmt.Fprintln(errOut, err)
			return saiErro
		}
	}

	if op.Desfazer {
		res, err := passivo.Desfaz(ctx, pool, op, out)
		if errors.Is(err, passivo.ErrOutraExecucao) {
			return falhou(ctx, errOut, "desfazer", err)
		}
		passivo.ImprimeDesfazer(out, op, res)
		if err != nil {
			return falhou(ctx, errOut, "desfazer", err)
		}
		return saiOK
	}
	// O --ator é conferido sempre que vem, também no ensaio: o ensaio que o
	// Dereck lê tem de ser o mesmo pedido do --aplicar.
	if op.Ator != uuid.Nil {
		if err := passivo.ConfereAtor(ctx, pool, op.Ator); err != nil {
			fmt.Fprintln(errOut, err)
			return saiErro
		}
	}
	av, err := passivo.ConsultaAvisos(ctx, pool, op)
	if err != nil {
		return falhou(ctx, errOut, "consultas prévias", err)
	}
	res, err := passivo.Lanca(ctx, pool, op, out)
	if errors.Is(err, passivo.ErrOutraExecucao) {
		return falhou(ctx, errOut, "lançamento", err)
	}
	passivo.ImprimeLancamento(out, op, av, res)
	// A ANOMALIA vence: com anomalia, o código é 3 e a mensagem manda não rodar
	// de novo, mesmo que depois dela tenha vindo o Ctrl-C ou um erro (o falhou
	// diria "continua de onde parou" a um 130).
	if agora, antes, desatualizadas := passivo.Anomalias(res); agora+antes+desatualizadas > 0 {
		if err != nil {
			fmt.Fprintf(errOut, "o lançamento também parou: %v\n", err)
		}
		fmt.Fprintf(errOut, "ANOMALIA: %d nesta execução (manual que entrou fora de in_slot, ou célula que não fechou); "+
			"%d célula(s) puladas por ANOMALIA de execução anterior; %d célula(s) puladas por categoria gravada "+
			"desatualizada (o fechamento mudaria tocadas que não são do passivo; nada gravado nelas). NÃO rode de novo: "+
			"chame o Dereck (as manuais têm a nota; o --desfazer as alcança).\n",
			agora, antes, desatualizadas)
		return saiAnomalia
	}
	if err != nil {
		return falhou(ctx, errOut, "lançamento", err)
	}
	return saiOK
}

// falhou escreve o que fazer depois de uma parada e devolve o código. Só a
// interrupção (Ctrl-C, SIGTERM: o ctx do comando cancelado) é segura de repetir
// — cada manual é uma transação e o déficit é relido. Qualquer outro erro se
// repetiria no mesmo lugar ou esconde algo: não se roda de novo às cegas. A
// célula que ficou pela metade (passivo.ErrCelulaPelaMetade: o limite da célula
// estourou, ou o banco recusou uma manual dela) tira do 130 o "continua de onde
// parou": a próxima execução sai 3 por causa dela (o texto do erro já diz).
func falhou(ctx context.Context, errOut io.Writer, oque string, err error) int {
	pelaMetade := errors.Is(err, passivo.ErrCelulaPelaMetade)
	switch {
	case (errors.Is(err, context.Canceled) || ctx.Err() != nil) && pelaMetade:
		fmt.Fprintf(errOut, "%s interrompido (Ctrl-C ou SIGTERM), mas a célula em curso NÃO terminou: %v\n"+
			"O que já foi gravado fica (cada manual é uma transação). A célula em curso ficou pela metade: a próxima "+
			"execução a pula como ANOMALIA e sai 3. Chame o Dereck antes de rodar de novo.\n", oque, err)
		return saiInterrompido
	case errors.Is(err, context.Canceled) || ctx.Err() != nil:
		fmt.Fprintf(errOut, "%s interrompido (Ctrl-C ou SIGTERM): %v\n"+
			"O que já foi gravado fica (cada manual é uma transação). Rodar o mesmo comando de novo continua de onde "+
			"parou — depois de conferir que não há outro passivo vivo.\n", oque, err)
		return saiInterrompido
	case errors.Is(err, passivo.ErrOutraExecucao):
		fmt.Fprintf(errOut, "%s recusado: %v\n", oque, err)
		return saiErro
	default:
		fmt.Fprintf(errOut, "%s parou: %v\n"+
			"NÃO rode de novo antes de entender o erro: o relatório acima é parcial. Chame o Dereck.\n", oque, err)
		return saiErro
	}
}

// leOpcoes lê e valida as flags; devolve também o DSN.
func leOpcoes(args []string) (passivo.Opcoes, string, error) {
	fs := flag.NewFlagSet("passivo-plataforma-anterior", flag.ContinueOnError)
	dsn := fs.String("dsn", os.Getenv("DATABASE_URL"), "postgres (padrão: $DATABASE_URL, que o container da API já tem)")
	corte := fs.String("corte", passivo.CorteDaNota, "só células-dia ANTES deste dia (YYYY-MM-DD, São Paulo); no máximo 2026-09-01, o corte que a nota declara")
	aplicar := fs.Bool("aplicar", false, "grava; sem ela é ensaio e nada muda")
	desfazer := fs.Bool("desfazer", false, "as manuais do passivo: conta (ensaio) ou apaga (com --aplicar)")
	ator := fs.String("ator", "", "uuid do admin que autorizou (vai em manual_by); obrigatório para gravar manuais. No --desfazer, filtro: só as manuais deste ator")
	campanha := fs.String("campanha", "", "só esta campanha (uuid); vazio = todas as não canceladas")
	lote := fs.Int("lote", 200, "a cada N manuais gravadas ou apagadas: uma linha de progresso e a pausa (no lançamento, a pausa vem no fim da célula)")
	pausa := fs.Duration("pausa", 200*time.Millisecond, "pausa entre lotes: respiro para ler o progresso e interromper (quem protege o banco são as transações curtas, uma por vez)")
	if err := fs.Parse(args); err != nil {
		return passivo.Opcoes{}, "", err
	}
	if fs.NArg() > 0 {
		return passivo.Opcoes{}, "", fmt.Errorf("argumento inesperado %q (as opções começam com --)", fs.Arg(0))
	}
	if *dsn == "" {
		return passivo.Opcoes{}, "", errors.New("--dsn (ou DATABASE_URL) é obrigatório")
	}
	if _, err := time.Parse("2006-01-02", *corte); err != nil {
		return passivo.Opcoes{}, "", fmt.Errorf("--corte %q: use AAAA-MM-DD", *corte)
	}
	if *corte > passivo.CorteDaNota {
		return passivo.Opcoes{}, "", fmt.Errorf("--corte %s é depois de 01/09/2026: a nota das manuais diz \"corte de 01/09/2026\" (use %s ou antes)",
			*corte, passivo.CorteDaNota)
	}
	if *lote < 1 {
		return passivo.Opcoes{}, "", errors.New("--lote precisa ser ao menos 1")
	}
	if *pausa < 0 {
		return passivo.Opcoes{}, "", errors.New("--pausa não pode ser negativa")
	}
	op := passivo.Opcoes{Corte: *corte, Aplicar: *aplicar, Desfazer: *desfazer, Lote: *lote, Pausa: *pausa}
	if *campanha != "" {
		id, err := uuid.Parse(*campanha)
		if err != nil {
			return passivo.Opcoes{}, "", fmt.Errorf("--campanha %q não é um uuid", *campanha)
		}
		op.So = &id
	}
	if *ator != "" {
		id, err := uuid.Parse(*ator)
		if err != nil {
			return passivo.Opcoes{}, "", fmt.Errorf("--ator %q não é um uuid", *ator)
		}
		op.Ator = id
	}
	if op.Aplicar && !op.Desfazer && op.Ator == uuid.Nil {
		return passivo.Opcoes{}, "", errors.New("--aplicar exige --ator <uuid do admin que autorizou o lançamento>")
	}
	return op, *dsn, nil
}
