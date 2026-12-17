// importar-contatos-cobranca grava a carga inicial dos contatos de cobrança das
// emissoras (spec do hub 2026-12-16-cobranca-emissoras-design §5.5 e §7) a partir
// do CSV de revisão (revisao-contatos.csv) que saiu da planilha "CONTATOS EMISSORA".
//
// Ensaio por padrão. Só grava emissora SEM linha em station_billing_contacts:
// nunca sobrescreve contato editado na tela nem carga anterior. Todos os e-mails
// vão no Para (C4); linhas da mesma emissora se juntam (C3). Qualquer problema no
// CSV (uuid torto, emissora que não existe, e-mail ou telefone inválido) para
// TUDO antes de gravar; a gravação é uma transação só.
//
// Uso (na VM, dentro do container da API, que já tem DATABASE_URL; runbook em
// docs/operations/importar-contatos-cobranca.md):
//
//	importar-contatos-cobranca --csv /tmp/revisao-contatos.csv            # ensaio
//	importar-contatos-cobranca --csv /tmp/revisao-contatos.csv --aplicar  # grava
//
// Códigos de saída: 0 ok; 1 erro (banco, arquivo) — com --aplicar, a transação
// voltou e nada foi gravado (exceto "commit falhou": resultado incerto, ver o
// runbook); 2 flags; 3 CSV com problema — nada gravado: corrija
// o arquivo e rode de novo; 130 interrompido (Ctrl-C), nada gravado. A saída nunca
// traz e-mail nem telefone: só contagens, domínios e valores mascarados.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"radiocheck/internal/catalog"
)

const (
	saiOK   = 0
	saiErro = 1
	saiUso  = 2
	saiCSV  = 3

	saiInterrompido = 130 // Ctrl-C / SIGTERM: a transação voltou, nada foi gravado
)

type opcoes struct {
	DSN     string
	CSV     string
	Aplicar bool
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	codigo := executa(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(codigo)
}

func leOpcoes(args []string) (opcoes, error) {
	fs := flag.NewFlagSet("importar-contatos-cobranca", flag.ContinueOnError)
	dsn := fs.String("dsn", os.Getenv("DATABASE_URL"), "postgres (padrão: $DATABASE_URL, que o container da API já tem)")
	arq := fs.String("csv", "", "o CSV de revisão (obrigatório)")
	aplicar := fs.Bool("aplicar", false, "grava; sem ela é ensaio e nada muda")
	if err := fs.Parse(args); err != nil {
		return opcoes{}, err
	}
	if fs.NArg() > 0 {
		return opcoes{}, fmt.Errorf("argumento inesperado %q (as opções começam com --)", fs.Arg(0))
	}
	if *dsn == "" {
		return opcoes{}, errors.New("--dsn (ou DATABASE_URL) é obrigatório")
	}
	if *arq == "" {
		return opcoes{}, errors.New("--csv é obrigatório")
	}
	return opcoes{DSN: *dsn, CSV: *arq, Aplicar: *aplicar}, nil
}

// abrePool: no ensaio, toda conexão é read-only (um caminho de escrita esquecido
// falha no banco em vez de gravar em produção); no --aplicar, com limites de
// espera, como o passivo-plataforma-anterior.
func abrePool(ctx context.Context, dsn string, aplicar bool) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = "importar-contatos-cobranca"
	if aplicar {
		cfg.ConnConfig.RuntimeParams["lock_timeout"] = "30s"
		cfg.ConnConfig.RuntimeParams["statement_timeout"] = "5min"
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

func executa(ctx context.Context, args []string, out, errOut io.Writer) int {
	op, err := leOpcoes(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return saiOK
		}
		fmt.Fprintln(errOut, "importar-contatos-cobranca:", err)
		return saiUso
	}
	conteudo, err := os.ReadFile(op.CSV)
	if err != nil {
		fmt.Fprintf(errOut, "não consegui ler %s: %v\n", op.CSV, err)
		return saiErro
	}
	l, err := leCSV(conteudo)
	if err != nil {
		fmt.Fprintf(errOut, "CSV ilegível: %v\nNADA foi gravado.\n", err)
		return saiCSV
	}
	pool, err := abrePool(ctx, op.DSN, op.Aplicar)
	if err != nil {
		return falha(ctx, errOut, "postgres", err)
	}
	defer pool.Close()

	existem, err := idsEm(ctx, pool, `SELECT id FROM stations WHERE id = ANY($1)`, l.Ordem)
	if err != nil {
		return falha(ctx, errOut, "consulta das emissoras", err)
	}
	for _, id := range l.Ordem {
		if !existem[id] {
			l.Problemas = append(l.Problemas, problema{l.Linhas[id][0], "emissora " + id.String() + " não existe no catálogo"})
		}
	}
	for _, p := range l.Ignoradas {
		fmt.Fprintf(out, "linha %d pulada: %s\n", p.Linha, p.Motivo)
	}
	if len(l.Problemas) > 0 {
		sort.SliceStable(l.Problemas, func(i, j int) bool { return l.Problemas[i].Linha < l.Problemas[j].Linha })
		for _, p := range l.Problemas {
			fmt.Fprintf(errOut, "linha %d: %s\n", p.Linha, p.Motivo)
		}
		fmt.Fprintf(errOut, "%d problema(s) no CSV: NADA foi gravado. Corrija o arquivo e rode de novo.\n", len(l.Problemas))
		return saiCSV
	}
	jaTem, err := idsEm(ctx, pool, `SELECT station_id FROM station_billing_contacts WHERE station_id = ANY($1)`, l.Ordem)
	if err != nil {
		return falha(ctx, errOut, "consulta dos contatos", err)
	}
	ordem := ordemDeGravacao(l.Ordem)

	if !op.Aplicar {
		gravaria, pularia, semPara := 0, 0, 0
		for _, id := range ordem {
			c := l.PorEmissora[id]
			acao := "gravaria"
			if jaTem[id] {
				acao = "pula (já tem contato)"
				pularia++
			} else {
				gravaria++
			}
			fmt.Fprintf(out, "%s  linhas %v  %s  %s\n", id, l.Linhas[id], acao, resumoDoContato(c))
			if len(c.To) == 0 {
				semPara++
			}
		}
		fmt.Fprintf(out, "ENSAIO: gravaria %d; pularia %d (já têm contato); %d linha(s) ignorada(s); %d sem e-mail no Para (não recebem a cobrança). Nada foi gravado: para gravar, rode de novo com --aplicar.\n",
			gravaria, pularia, len(l.Ignoradas), semPara)
		return saiOK
	}

	gravadas, puladas, err := grava(ctx, pool, ordem, l.PorEmissora)
	if err != nil {
		var ec erroNoCommit
		if errors.As(err, &ec) {
			fmt.Fprintf(errOut, "o commit falhou (%s): o resultado é incerto. Confira com a consulta de \"Conferir depois\" do runbook; rodar de novo é seguro (nunca sobrescreve).\n", descreve(ec.err))
			if ctx.Err() != nil {
				return saiInterrompido
			}
			return saiErro
		}
		return falha(ctx, errOut, "gravação parou", err)
	}
	semPara := 0
	for _, id := range ordem {
		if len(l.PorEmissora[id].To) == 0 {
			semPara++
		}
	}
	fmt.Fprintf(out, "GRAVADO: %d emissora(s) com contato novo; %d pulada(s) porque já tinham contato (nunca sobrescreve); %d linha(s) ignorada(s); %d sem e-mail no Para (não recebem a cobrança).\n",
		gravadas, puladas, len(l.Ignoradas), semPara)
	return saiOK
}

// ordemDeGravacao: por emissora_id, sempre a mesma. Duas cargas ao mesmo tempo
// que tomam as linhas na mesma ordem esperam uma pela outra em vez de travar
// em deadlock (40P01).
func ordemDeGravacao(ids []uuid.UUID) []uuid.UUID {
	out := slices.Clone(ids)
	slices.SortFunc(out, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	return out
}

func idsEm(ctx context.Context, pool *pgxpool.Pool, sql string, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := pool.Query(ctx, sql, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// insereContato é o ponto de gravação de uma emissora; o teste o troca para
// registrar a ordem em que as emissoras entram.
var insereContato = catalog.InsertBillingContactsIfAbsent

// grava: uma transação só — ou entra tudo, ou nada. Na ordem dada.
func grava(ctx context.Context, pool *pgxpool.Pool, ordem []uuid.UUID, contatos map[uuid.UUID]catalog.BillingContacts) (int, int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	gravadas, puladas := 0, 0
	for _, id := range ordem {
		ok, err := insereContato(ctx, tx, id, contatos[id])
		if err != nil {
			return 0, 0, fmt.Errorf("emissora %s: %w", id, errors.New(descreve(err)))
		}
		if ok {
			gravadas++
		} else {
			puladas++
		}
	}
	if err := commita(ctx, tx); err != nil {
		return 0, 0, erroNoCommit{err}
	}
	return gravadas, puladas, nil
}

// commita é o ponto do commit; o teste o troca para simular a falha dele.
var commita = func(ctx context.Context, tx pgx.Tx) error { return tx.Commit(ctx) }

// erroNoCommit: o Commit falhou. Diferente de qualquer erro antes dele, aqui o
// banco pode ter gravado (a resposta se perdeu): o resultado é incerto.
type erroNoCommit struct{ err error }

func (e erroNoCommit) Error() string { return "commit: " + e.err.Error() }
func (e erroNoCommit) Unwrap() error { return e.err }

// descreve devolve o erro SEM valores de contato: um erro do Postgres sobre
// uma linha (check, unique) traz o conteúdo dela no Detail, e esta saída vai
// parar no chat. Só código e mensagem do banco.
func descreve(err error) string {
	var pg *pgconn.PgError
	switch {
	case errors.As(err, &pg):
		return fmt.Sprintf("postgres %s: %s", pg.Code, pg.Message)
	case errors.Is(err, catalog.ErrInvalidBillingContacts):
		return "contato inválido (valor omitido)"
	}
	return err.Error()
}

// falha: Ctrl-C/SIGTERM sai com 130 (a transação voltou); o resto é erro 1.
func falha(ctx context.Context, errOut io.Writer, etapa string, err error) int {
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		fmt.Fprintf(errOut, "interrompido (%s): nada foi gravado (a transação voltou). Rode de novo quando quiser.\n", etapa)
		return saiInterrompido
	}
	fmt.Fprintf(errOut, "%s: %s\nSe era o --aplicar, a transação voltou: NADA foi gravado.\n", etapa, descreve(err))
	return saiErro
}

// resumoDoContato: contagens e domínios, nunca o endereço nem o telefone. A
// saída do ensaio é colada no chat.
func resumoDoContato(c catalog.BillingContacts) string {
	dominios := map[string]int{}
	for _, e := range c.To {
		if _, d, ok := strings.Cut(e, "@"); ok {
			dominios["@"+d]++
		}
	}
	nomes := make([]string, 0, len(dominios))
	for d := range dominios {
		nomes = append(nomes, d)
	}
	sort.Slice(nomes, func(i, j int) bool {
		if dominios[nomes[i]] != dominios[nomes[j]] {
			return dominios[nomes[i]] > dominios[nomes[j]]
		}
		return nomes[i] < nomes[j]
	})
	partes := make([]string, 0, len(nomes))
	for _, d := range nomes {
		if dominios[d] > 1 {
			partes = append(partes, fmt.Sprintf("%s ×%d", d, dominios[d]))
		} else {
			partes = append(partes, d)
		}
	}
	para := fmt.Sprintf("para: %d e-mail(s)", len(c.To))
	if len(partes) > 0 {
		para += " (" + strings.Join(partes, ", ") + ")"
	}
	s := fmt.Sprintf("%s · telefones: %d", para, len(c.Phones))
	if len(c.To) == 0 {
		s += " · SEM PARA: não recebe a cobrança"
	}
	return s
}
