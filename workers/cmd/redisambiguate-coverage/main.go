// redisambiguate-coverage refaz a arbitragem por cobertura (§18.2.2-v2) sobre
// detecções JÁ gravadas: pra cada tocada aprovada, automática e com clipe salvo,
// baixa o clipe do S3, re-audita contra o corte atribuído e contra os irmãos
// ELEGÍVEIS (vinculados àquela emissora numa campanha viva na data) e aplica a
// mesma decisão do pass-path vivo — mesmos guards: co-fire, projeção
// sincronizada, célula-dia refechada.
//
// Pra que serve: reparar o histórico depois de um defeito na arbitragem. Nasceu
// do incidente 2026-12-03: um 15s aposentado travava a arbitragem e tocadas de
// 15s ficaram gravadas como 30s, ou em dobro.
// docs/incidents/incident-2026-12-03-retired-twin-blocks-coverage-disambiguation.md
//
// SEGURANÇA (muda atribuição histórica real, e portanto cota, déficit e cobrança):
//   - dry-run é o DEFAULT. Só escreve com --apply.
//   - exige escopo (--campaign/--material/--station/--since/--until), a menos que
//     --all (e --all sem escopo exige --yes).
//   - reusa o caminho do app — NUNCA um UPDATE cru.
//   - veiculação lançada à mão nunca entra.
//
// Rode primeiro o dry-run no escopo suspeito, confira o resumo e as linhas, e SÓ
// ENTÃO --apply. O dry-run e o --apply usam a MESMA função de decisão.
//
//	redisambiguate-coverage --campaign <uuid> --since 2026-12-01            # dry-run
//	redisambiguate-coverage --campaign <uuid> --since 2026-12-01 --apply    # aplica
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"sort"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"radiocheck/internal/audit"
	"radiocheck/internal/catalog"
	"radiocheck/internal/config"
	"radiocheck/internal/evidence"
	"radiocheck/internal/storage"
)

// options é o que a linha de comando pediu, já validado.
type options struct {
	filter  catalog.ReauditFilter
	apply   bool
	verbose bool
}

// lister e arbiter são o que o laço precisa do catálogo e do serviço de
// evidência. Interfaces só pra o laço (saída, contagem, código de saída) ser
// testável sem banco nem S3 — em produção são *catalog.Detections e *evidence.Service.
type lister interface {
	ListApprovedWithEvidence(ctx context.Context, f catalog.ReauditFilter) ([]catalog.ReauditDetection, error)
}

type arbiter interface {
	LoadEvidencePCM(ctx context.Context, key string) ([]float32, error)
	PreviewCoverageDecision(ctx context.Context, detectionID uuid.UUID, detectedAt time.Time,
		stationID, attributedID uuid.UUID, pcm []float32) (evidence.CoveragePreview, error)
	RedisambiguateByCoverage(ctx context.Context, detectionID uuid.UUID, detectedAt time.Time,
		stationID, attributedID uuid.UUID, pcm []float32) (evidence.CoveragePreview, bool, error)
}

// parseFlags lê e valida a linha de comando. Recusa rodar sem escopo.
func parseFlags(args []string, errOut io.Writer) (options, error) {
	fs := flag.NewFlagSet("redisambiguate-coverage", flag.ContinueOnError)
	fs.SetOutput(errOut)
	campaign := fs.String("campaign", "", "escopo: campaign_id")
	material := fs.String("material", "", "escopo: material_id atribuído hoje")
	station := fs.String("station", "", "escopo: station_id")
	since := fs.String("since", "", "escopo: detected_at >= (RFC3339 ou YYYY-MM-DD, UTC)")
	until := fs.String("until", "", "escopo: detected_at <= (RFC3339 ou YYYY-MM-DD, UTC)")
	limit := fs.Int("limit", 0, "máximo de detecções (0 = sem limite)")
	apply := fs.Bool("apply", false, "APLICA as mudanças (default: dry-run, só mostra)")
	all := fs.Bool("all", false, "permite rodar SEM escopo (perigoso)")
	yes := fs.Bool("yes", false, "confirma --all sem escopo")
	verbose := fs.Bool("verbose", false, "mostra também as linhas 'keep'")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}

	scoped := false
	parseUUID := func(s, name string) (*uuid.UUID, error) {
		if s == "" {
			return nil, nil
		}
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("--%s inválido: %w", name, err)
		}
		scoped = true
		return &id, nil
	}
	parseTime := func(s, name string) (*time.Time, error) {
		if s == "" {
			return nil, nil
		}
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t, err = time.Parse("2006-01-02", s)
		}
		if err != nil {
			return nil, fmt.Errorf("--%s inválido (use RFC3339 ou YYYY-MM-DD): %w", name, err)
		}
		scoped = true
		return &t, nil
	}

	o := options{apply: *apply, verbose: *verbose}
	o.filter.Limit = *limit
	var err error
	if o.filter.CampaignID, err = parseUUID(*campaign, "campaign"); err != nil {
		return options{}, err
	}
	if o.filter.MaterialID, err = parseUUID(*material, "material"); err != nil {
		return options{}, err
	}
	if o.filter.StationID, err = parseUUID(*station, "station"); err != nil {
		return options{}, err
	}
	if o.filter.Since, err = parseTime(*since, "since"); err != nil {
		return options{}, err
	}
	if o.filter.Until, err = parseTime(*until, "until"); err != nil {
		return options{}, err
	}
	if !scoped && !*all {
		return options{}, errors.New("recusando rodar sem escopo — passe --campaign/--material/--station/--since/--until, ou --all (perigoso)")
	}
	if *all && !scoped && !*yes {
		return options{}, errors.New("--all sem escopo processa TODAS as detecções aprovadas com clipe — confirme com --yes")
	}
	return o, nil
}

// process roda o laço e devolve o código de saída: 0 = ok; 1 = não conseguiu
// listar, foi interrompido, ou alguma decisão de mudança não foi escrita.
// As linhas de decisão e o resumo vão pra out (é o relatório); o que foi pulado
// vai pra errOut.
func process(ctx context.Context, o options, l lister, a arbiter, out, errOut io.Writer) int {
	dets, err := l.ListApprovedWithEvidence(ctx, o.filter)
	if err != nil {
		fmt.Fprintf(errOut, "list: %v\n", err)
		return 1
	}

	mode := "DRY-RUN"
	if o.apply {
		mode = "APPLY"
	}
	fmt.Fprintf(out, "redisambiguate-coverage [%s]: %d detecções aprovadas com clipe no escopo\n\n", mode, len(dets))

	counts := map[string]int{}
	interrupted := false
	for i, d := range dets {
		if ctx.Err() != nil {
			fmt.Fprintf(errOut, "interrompido em %d/%d: %v\n", i, len(dets), ctx.Err())
			interrupted = true
			break
		}
		pcm, err := a.LoadEvidencePCM(ctx, d.EvidenceKey)
		if err != nil {
			fmt.Fprintf(errOut, "[%d/%d] SKIP %s: clipe não carregou: %v\n", i+1, len(dets), d.ID, err)
			counts["skip_clip"]++
			continue
		}

		var p evidence.CoveragePreview
		changed := false
		if o.apply {
			p, changed, err = a.RedisambiguateByCoverage(ctx, d.ID, d.DetectedAt, d.StationID, d.CommercialID, pcm)
		} else {
			p, err = a.PreviewCoverageDecision(ctx, d.ID, d.DetectedAt, d.StationID, d.CommercialID, pcm)
		}
		if err != nil {
			fmt.Fprintf(errOut, "[%d/%d] SKIP %s: %v\n", i+1, len(dets), d.ID, err)
			counts["skip_audit"]++
			continue
		}

		key := p.Action
		if o.apply && p.Action != evidence.CoverageKeep && p.Action != evidence.CoverageUnresolvable && !changed {
			key = "apply_failed" // decidiu mudar mas a escrita não aconteceu
		}
		counts[key]++
		if p.Action == evidence.CoverageKeep && !o.verbose {
			continue
		}
		fmt.Fprintln(out, line(i+1, len(dets), d, p, key))
	}

	fmt.Fprintf(out, "\nresumo [%s]:\n", mode)
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(out, "  %-18s %d\n", k, counts[k])
	}
	if !o.apply {
		fmt.Fprintln(out, "\n(dry-run — nada foi escrito. Rode com --apply pra aplicar.)")
	}
	if interrupted || counts["apply_failed"] > 0 {
		return 1
	}
	return 0
}

// line formata uma decisão. sid = short_id do material; cov = cobertura do clipe
// contra o master (0..1).
func line(i, n int, d catalog.ReauditDetection, p evidence.CoveragePreview, key string) string {
	s := fmt.Sprintf("[%d/%d] %-17s det=%s %s station=%s sid=%d cov=%.2f",
		i, n, key, d.ID, d.DetectedAt.UTC().Format(time.RFC3339), d.StationID, d.ShortID, p.SelfCoverage)
	if p.Action != evidence.CoverageKeep {
		s += fmt.Sprintf("  ->  sid=%d cov=%.2f", p.WinnerShortID, p.WinnerCoverage)
	}
	return s
}

func main() {
	o, err := parseFlags(os.Args[1:], os.Stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		log.Fatal(err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	// Só erros no stderr: as linhas de decisão do stdout são o relatório.
	logger, _ := zap.NewProduction(zap.IncreaseLevel(zap.ErrorLevel))
	defer logger.Sync() //nolint:errcheck

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("pool: %v", err)
	}
	defer pool.Close()

	s3, err := storage.New(ctx, cfg.S3Endpoint, cfg.S3PublicEndpoint, cfg.S3Bucket,
		cfg.S3Region, cfg.S3AccessKey, cfg.S3SecretKey)
	if err != nil {
		log.Fatalf("s3: %v", err)
	}

	detections := catalog.NewDetections(pool)
	// nc=nil: o CLI não publica eventos e a arbitragem não usa s.nc. As flags do
	// Service são irrelevantes — chamamos Preview/Redisambiguate direto.
	svc := evidence.NewService(pool, s3, nil, detections, catalog.NewDetectionCampaigns(pool),
		audit.NewAuditor(pool, logger, 0, 0), true, false, false, false, logger)

	code := process(ctx, o, detections, svc, os.Stdout, os.Stderr)
	pool.Close()
	os.Exit(code)
}
