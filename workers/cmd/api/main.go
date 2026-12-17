package main

import (
	"context"
	"log"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"radiocheck/internal/acoes"
	"radiocheck/internal/api"
	"radiocheck/internal/api/handlers"
	"radiocheck/internal/assertiveness"
	"radiocheck/internal/audit"
	"radiocheck/internal/auth"
	"radiocheck/internal/calibration"
	"radiocheck/internal/campaignalerts"
	"radiocheck/internal/catalog"
	"radiocheck/internal/config"
	"radiocheck/internal/hub"
	"radiocheck/internal/hubnotify"
	"radiocheck/internal/db"
	"radiocheck/internal/events"
	"radiocheck/internal/evidence"
	"radiocheck/internal/fingerprintqueue"
	"radiocheck/internal/index"
	"radiocheck/internal/mailer"
	"radiocheck/internal/mcp"
	"radiocheck/internal/observability"
	"radiocheck/internal/postsale"
	"radiocheck/internal/projrecon"
	"radiocheck/internal/recording"
	"radiocheck/internal/reqmetrics"
	"radiocheck/internal/sharing"
	"radiocheck/internal/similarity"
	"radiocheck/internal/storage"
	"radiocheck/internal/supervisor"
	"radiocheck/internal/users"
	"radiocheck/internal/webhook"
	"radiocheck/internal/welcome"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	/* ⚠️ O ctx do processo MORRE no SIGTERM, e antes de 2026-09-21 ele não
	   morria: era `context.Background()` puro, e nenhum cancel saía dele. Todo
	   `case <-ctx.Done(): return` das goroutinas deste arquivo — reconcile do
	   índice, manutenção de partição, reemissão para o hub — era CÓDIGO MORTO:
	   elas seguiam rodando durante o `srv.Shutdown` e morriam de repente quando
	   `main` retornava, podendo pegar o `pool.Close()` no meio de uma consulta.

	   ⚠️ E por isso o `shutdownCtx` lá embaixo nasce de `context.Background()` e
	   NÃO deste ctx: derivado daqui ele já nasceria cancelado, e o
	   `srv.Shutdown` devolveria na hora em vez de drenar as requisições em voo
	   — trocaria uma parada abrupta por outra. */
	ctx, pararDeOuvirSinais := signal.NotifyContext(context.Background(),
		syscall.SIGINT, syscall.SIGTERM)
	defer pararDeOuvirSinais()

	// Logger.
	logger, err := zap.NewProduction()
	if err != nil {
		log.Fatalf("logger: %v", err)
	}
	defer logger.Sync()        //nolint:errcheck
	zap.ReplaceGlobals(logger) // zap.L() nos helpers de acoes/handler (acoes.RegistrarFalhaRecat)

	// OpenTelemetry tracing (§15.3). Init returns a no-op shutdown when no
	// OTLP endpoint is configured so dev / CI keep working without a
	// collector. The deferred shutdown flushes pending spans on SIGTERM.
	tracingShutdown, err := observability.Init(ctx, "radiocheck-api")
	if err != nil {
		logger.Warn("tracing init failed; continuing without traces", zap.Error(err))
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tracingShutdown(shutdownCtx); err != nil {
			logger.Warn("tracing shutdown failed", zap.Error(err))
		}
	}()

	pool, err := db.New(ctx, cfg.DatabaseURL, logger)
	if err != nil {
		log.Fatalf("db: %v", err)
	}
	defer pool.Close()

	// Bootstrap admin user (§16). Idempotent: when the email already
	// exists, this is a no-op; when env vars are unset, also no-op.
	// Documented in docs/auth-bootstrap.md.
	if err := auth.EnsureAdmin(ctx, pool, auth.BootstrapConfig{
		Email:    os.Getenv("RADIOCHECK_BOOTSTRAP_ADMIN_EMAIL"),
		Password: os.Getenv("RADIOCHECK_BOOTSTRAP_ADMIN_PASSWORD"),
		Role:     "admin",
	}, logger); err != nil {
		log.Fatalf("bootstrap admin: %v", err)
	}

	nc, err := events.Connect(cfg.NATSURL)
	if err != nil {
		log.Fatalf("nats: %v", err)
	}
	defer nc.Close()

	s3Client, err := storage.New(ctx, cfg.S3Endpoint, cfg.S3PublicEndpoint, cfg.S3Bucket,
		cfg.S3Region, cfg.S3AccessKey, cfg.S3SecretKey)
	if err != nil {
		log.Fatalf("s3: %v", err)
	}

	// Programar gravação. Sobe ANTES da carga do índice, que leva minutos: depois
	// de um reinício, cada minuto de boot seria um minuto de buraco na gravação.
	// Enabled true: sem credenciais SMTP, mailer.New já devolve noop.
	// Doc: docs/features/scheduled-recording.md
	recordings := recording.NewManager(
		recording.Config{
			Root:    filepath.Join(cfg.SegmentsPath, "_recordings"),
			BaseURL: cfg.NotificationsBaseURL,
		},
		recording.NewStore(pool),
		recording.FFmpeg{},
		s3Client,
		mailer.New(mailer.Config{
			Enabled: true,
			Host:    cfg.SMTPHost,
			Port:    cfg.SMTPPort,
			User:    cfg.SMTPUser,
			Pass:    cfg.SMTPPass,
			From:    cfg.MailFrom,
		}, logger),
		logger,
	)
	go recordings.Run(ctx)

	stations := catalog.NewStations(pool)
	clients := catalog.NewClients(pool)
	campaigns := catalog.NewCampaigns(pool)
	commercials := catalog.NewCommercials(pool)
	detections := catalog.NewDetections(pool)
	healthEvents := catalog.NewHealthEvents(pool)

	// New catalog repos (Tasks 4-9 / 13-18).
	matTypesRepo := catalog.NewMaterialTypes(pool)
	matsRepo := catalog.NewMaterials(pool)
	cmpMatsRepo := catalog.NewCampaignMaterials(pool)
	distRulesRepo := catalog.NewDistributionRules(pool)
	distOverRepo := catalog.NewDistributionOverrides(pool)
	pricingRepo := catalog.NewPricing(pool)
	dailySumRepo := catalog.NewDailySummary(pool)

	// Index store + loader.
	indexStore := index.New()
	loader := index.NewLoader(indexStore, pool, nc, logger)
	if err := loader.LoadAll(ctx); err != nil {
		logger.Warn("index loader: initial load failed", zap.Error(err))
	}
	indexSub, err := loader.Subscribe(ctx)
	if err != nil {
		log.Fatalf("index loader subscribe: %v", err)
	}
	// Periodic index reconcile (audit E4): rebuild the whole index from the DB
	// on a timer so a dropped index.reload (NATS core is fire-and-forget) or a
	// campaign_materials mutation that missed a publish self-heals within one
	// interval. Default 30m; override with INDEX_RECONCILE_INTERVAL (Go duration).
	indexReconcileInterval := 30 * time.Minute
	if v := os.Getenv("INDEX_RECONCILE_INTERVAL"); v != "" {
		if d, perr := time.ParseDuration(v); perr == nil && d > 0 {
			indexReconcileInterval = d
		} else {
			logger.Warn("invalid INDEX_RECONCILE_INTERVAL, using default 30m", zap.String("value", v))
		}
	}
	go loader.RunReconcileLoop(ctx, indexReconcileInterval)

	// Partition maintenance (audit E1): keep monthly partitions provisioned so
	// INSERTs into detections/detection_campaigns/stream_health_events never hit
	// "no partition of relation found". Migration 0048 extends the horizon on
	// deploy; this keeps a rolling 6-month buffer, at startup and once a day.
	// Warns (never fatal) if ensure_month_partitions is somehow absent.
	go func() {
		ensure := func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if _, err := pool.Exec(bgCtx, `SELECT ensure_month_partitions(6)`); err != nil {
				logger.Warn("partition maintenance: ensure_month_partitions failed", zap.Error(err))
			}
			var dropped int
			if err := pool.QueryRow(bgCtx, `SELECT drop_old_health_partitions(6)`).Scan(&dropped); err != nil {
				logger.Warn("partition maintenance: drop_old_health_partitions failed", zap.Error(err))
			} else if dropped > 0 {
				logger.Info("partition maintenance: dropped old stream_health partitions", zap.Int("count", dropped))
			}
		}
		ensure()
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				ensure()
			}
		}
	}()
	defer indexSub.Unsubscribe() //nolint:errcheck

	// Shared-hash detection (§18.2.2 follow-up). Subscribes to
	// fingerprint.shared-scan, runs MatchWindow against the catalog, flags
	// is_shared on overlapping ranges, then republishes index.reload so the
	// in-memory index picks up the new flags. See docs/shared-hash-detection.md.
	// Após cada shared-scan de material, popula/atualiza as regiões
	// discriminantes de gêmeos acústicos (spec 2026-07-01). Injetado como callback
	// pra evitar ciclo de import (catalog já importa sharing). Best-effort.
	twinDisc := catalog.NewTwinDiscriminative(pool)
	sharingSubscriber := sharing.NewSubscriber(pool, nc, logger, func(cbCtx context.Context, materialID uuid.UUID) {
		if err := twinDisc.PopulateForMaterial(cbCtx, materialID); err != nil {
			logger.Warn("twin-disc: PopulateForMaterial falhou (best-effort)",
				zap.String("material_id", materialID.String()), zap.Error(err))
		}
	})
	sharingSub, err := sharingSubscriber.Subscribe(ctx)
	if err != nil {
		log.Fatalf("sharing subscribe: %v", err)
	}
	defer sharingSub.Unsubscribe() //nolint:errcheck

	// Start similarity-check subscriber (per-client duplicate warning).
	simSubscriber := similarity.NewSubscriber(pool, nc, logger)
	simSub, err := simSubscriber.Subscribe(ctx)
	if err != nil {
		log.Fatalf("similarity subscribe: %v", err)
	}
	defer simSub.Unsubscribe() //nolint:errcheck

	// §9.9 Audit. Default ON; set AUDIT_ENABLED=false to bypass (kill switch
	// for emergencies — see plano §9.9). Nil auditor means evidence.Service
	// skips the audit step entirely.
	var auditor *audit.Auditor
	if os.Getenv("AUDIT_ENABLED") != "false" {
		auditor = audit.NewAuditor(pool, logger, 0, 0) // 0,0 → use §9.3 defaults
		logger.Info("audit enabled (§9.9 pre-persist evidence audit)")
	} else {
		logger.Warn("audit DISABLED via AUDIT_ENABLED=false — all detections will be persisted regardless of evidence quality")
	}

	// §18.2.2-v2 — coverage-based version disambiguation. Default OFF; set
	// DISAMBIG_BY_COVERAGE=true to enable. When off, evidence + supervisor
	// behave exactly as pre-v2 (suppress stays suppress, no reattribution).
	// Kill switch: flip the env var and restart — no code change needed.
	disambigByCoverage := os.Getenv("DISAMBIG_BY_COVERAGE") == "true"
	if disambigByCoverage {
		logger.Info("§18.2.2-v2 coverage-based disambiguation ENABLED (DISAMBIG_BY_COVERAGE=true)")
	}

	// Desambiguação de gêmeos acústicos de mesma duração pelo trecho discriminante
	// (spec 2026-07-01). Default OFF; set DISAMBIG_TWIN_DISCRIMINATIVE=true. Roda no
	// pass-path do evidence só quando o passo de cobertura não agiu. Calibrar
	// floor/margin em sombra antes de ligar em prod.
	disambigTwin := os.Getenv("DISAMBIG_TWIN_DISCRIMINATIVE") == "true"
	if disambigTwin {
		logger.Info("desambiguação de gêmeos por trecho discriminante ENABLED (DISAMBIG_TWIN_DISCRIMINATIVE=true)")
	}
	// Retração de gêmeo ambíguo (sinal fraco/confuso). Default OFF: preserva a
	// atribuição em vez de retrair (sem fila de revisão, retrair sub-contaria).
	// Ligar só depois do Plano 2 (fila de revisão). Ver docs/architecture/twin-disambiguation.md.
	twinRetractAmbiguous := os.Getenv("DISAMBIG_TWIN_RETRACT_AMBIGUOUS") == "true"
	if twinRetractAmbiguous {
		logger.Info("retração de gêmeo ambíguo ENABLED (DISAMBIG_TWIN_RETRACT_AMBIGUOUS=true)")
	}

	// F-119 multi-attribution — default OFF. Quando ON, uma tocada física conta
	// pra TODAS as campanhas que rodam o mesmo áudio na emissora (fan-out de
	// projeções em detection_campaigns). OFF = só a projeção canônica (1:1).
	multiAttribution := os.Getenv("MULTI_ATTRIBUTION") == "true"
	if multiAttribution {
		logger.Info("F-119 multi-attribution ENABLED (MULTI_ATTRIBUTION=true)")
	}

	// Dedup confidence-aware (audit A2) — default OFF. Quando ON, o dedup §18.2.2
	// escolhe o corte de MAIOR cobertura em vez do mais longo, impedindo que um
	// corte que só false-confirmou a região compartilhada suprima a veiculação
	// real (classe 90fm/CLIENTE FOXTROT). Ligar SÓ após calibrar a margem com os dados de
	// dedup_suppressions (a cobertura é wall-clock, audit B1).
	disambigConfidenceAware := os.Getenv("DISAMBIG_CONFIDENCE_AWARE") == "true"
	if disambigConfidenceAware {
		logger.Info("dedup confidence-aware ENABLED (DISAMBIG_CONFIDENCE_AWARE=true)")
	}
	detectionCampaigns := catalog.NewDetectionCampaigns(pool)

	// Evidence service.
	evidSvc := evidence.NewService(pool, s3Client, nc, detections, detectionCampaigns, auditor, disambigByCoverage, disambigTwin, twinRetractAmbiguous, multiAttribution, logger)
	evidSub, err := evidSvc.Subscribe(ctx)
	if err != nil {
		log.Fatalf("evidence subscribe: %v", err)
	}
	defer evidSub.Unsubscribe() //nolint:errcheck

	// Evidence tiering job (§11.4). Hot/cold/archive share the same MinIO
	// client, so the tier "move" is a no-op flag flip — evidence never leaves
	// the disk and grows unbounded until MinIO returns 507 (incidente
	// 2026-07-02). Until real R2 offload is wired, the job enforces a hard
	// LOCAL retention: RetentionMaxAge deletes evidence objects older than N
	// days and marks the row 'expired'. The schedule fires once a day at 03:00
	// BR. First rollout: set EVIDENCE_PRUNE_DRY_RUN=true to preview, confirm the
	// logged counts, then unset.
	tieringJob := evidence.NewTieringJob(pool, s3Client, s3Client, s3Client, logger)
	tieringJob.Detections = detections
	tieringJob.RetentionMaxAge = time.Duration(cfg.EvidenceRetentionDays) * 24 * time.Hour
	tieringJob.PruneDryRun = cfg.EvidencePruneDryRun
	go tieringJob.Schedule(ctx)

	// Supervisor.
	sup := supervisor.New(pool, indexStore, nc, evidSvc, campaigns, stations, commercials, matsRepo, healthEvents, disambigConfidenceAware, cfg.SegmentsPath, logger)

	// Material <10s (pulso/vinheta) tem 1-2 janelas de análise úteis só, e a
	// state machine confirma na SEGUNDA janela qualificada. Em stream
	// comprimido as janelas parciais desabam abaixo do gate, sobra uma, e a
	// veiculação some sem row nem log. Varredura de fase sobre as censuras
	// reais: exigindo duas janelas salva 12-37% dos alinhamentos; com esta
	// regra, 75-87%. O fator multiplica o min_hashes calibrado da emissora
	// (2.5 × 19 ≈ 48, contra ruído máximo medido de 12-13).
	// 0/ausente = desligado. docs/features/short-material-single-window.md
	if f, err := strconv.ParseFloat(os.Getenv("SHORT_SINGLE_WINDOW_FACTOR"), 64); err == nil && f > 0 {
		sup.SetShortSingleWindowFactor(f)
		logger.Info("confirmação em janela única para material <10s ENABLED",
			zap.Float64("factor", f))
	}

	// §18.2.2 — subscribe to detections.pending so the supervisor can apply
	// version disambiguation before re-emitting on detections.confirmed.
	//
	// SINGLE-INSTANCE: este subscriber não usa queue group. Rodar múltiplas
	// instâncias do binário levará a duplicação de eventos detections.confirmed
	// (cada réplica tem seu próprio dedup buffer in-memory).
	// Tracking: docs/follow-ups-fase2.md (F-70 leader election multi-réplica).
	pendingSub, err := sup.SubscribePendingDetections(ctx)
	if err != nil {
		log.Fatalf("supervisor pending subscribe: %v", err)
	}
	defer pendingSub.Unsubscribe() //nolint:errcheck

	// Re-launch workers for campaigns that were active before restart.
	if err := sup.RestoreActive(ctx); err != nil {
		logger.Warn("supervisor restore active failed", zap.Error(err))
	}

	// Lifecycle scheduler (§18.2.1): promote programada→ativa→concluida by date.
	sup.StartLifecycle(ctx)

	// Fleet reconciler: starts workers missing for stations of active campaigns
	// and keeps stations.monitoring_status in sync (incident 2026-10-02).
	sup.StartFleetReconciler(ctx)

	// Daily calibration job: promote stations out of calibration mode after 7 days (§9.4).
	// This handles the *initial* calibration window — stations entering the
	// system collect noise samples for 7 days, then get promoted with their
	// computed noise_p99.
	go func() {
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				jobCtx, jobCancel := context.WithTimeout(ctx, 5*time.Minute)
				if err := calibration.RunCalibrationJob(jobCtx, pool, logger); err != nil {
					logger.Error("calibration job failed", zap.Error(err))
				}
				jobCancel()
			}
		}
	}()

	// Periodic re-calibration scheduler (§9.4): every 24h, find stations
	// whose station_thresholds row hasn't been updated for ≥7d and reset
	// calibration_mode=true so a fresh sample buffer is collected. The
	// initial RunCalibrationJob above (also running daily) then promotes
	// them out again with the freshly computed noise_p99.
	//
	// Multi-replica safety: pg_try_advisory_lock guards each tick so only
	// one API instance drives the scan at a time.
	calibrationScheduler := calibration.NewScheduler(pool, logger)
	if v := os.Getenv("CALIBRATION_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			calibrationScheduler.Interval = d
		} else {
			logger.Warn("invalid CALIBRATION_INTERVAL, using default",
				zap.String("value", v))
		}
	}
	if v := os.Getenv("CALIBRATION_MIN_AGE"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			calibrationScheduler.MinAge = d
		} else {
			logger.Warn("invalid CALIBRATION_MIN_AGE, using default",
				zap.String("value", v))
		}
	}
	go func() {
		if err := calibrationScheduler.Run(ctx); err != nil {
			logger.Error("calibration scheduler exited with error", zap.Error(err))
		}
	}()

	// Reconciler do invariante de categoria por projeção (spec 2026-07-14).
	// PROJECTION_RECONCILE=off desliga; intervalo/janela via env.
	if os.Getenv("PROJECTION_RECONCILE") != "off" {
		projScheduler := projrecon.New(distRulesRepo, logger)
		if v := os.Getenv("PROJECTION_RECONCILE_INTERVAL"); v != "" {
			if d, err := time.ParseDuration(v); err == nil {
				projScheduler.Interval = d
			}
		}
		if v := os.Getenv("PROJECTION_RECONCILE_LOOKBACK"); v != "" {
			if d, err := time.ParseDuration(v); err == nil {
				projScheduler.Lookback = d
			}
		}
		go func() {
			if err := projScheduler.Run(ctx); err != nil {
				logger.Error("projection reconciler saiu com erro", zap.Error(err))
			}
		}()
	}

	// Webhook subsystem (§13.1.4):
	//   1. Deliverer: subscribes to detections.confirmed NATS events and
	//      enqueues outbox rows in webhook_deliveries.
	//   2. Worker: polls webhook_deliveries and POSTs them with HMAC-SHA256
	//      signatures, retrying with exponential backoff up to the DLQ.
	deliverer := webhook.New(pool, nc, logger, clients, commercials, stations)
	if err := deliverer.Start(ctx); err != nil {
		logger.Warn("webhook deliverer start failed", zap.Error(err))
	}
	webhookWorker := webhook.NewWorker(pool, logger)
	go func() {
		if err := webhookWorker.Run(ctx); err != nil {
			logger.Error("webhook worker exited with error", zap.Error(err))
		}
	}()

	// Users repo — shared across auth, me, and users handlers (Tasks 5–8).
	usersRepo := users.NewRepo(pool)

	// Convite de boas-vindas (docs/features/welcome-onboarding.md).
	//
	// Mailer PRÓPRIO, de propósito: boas-vindas é email transacional (dispara
	// na ação do admin), então não pode depender de NOTIFICATIONS_ENABLED — a
	// flag que liga o scheduler das 8h. Aqui o critério é só "tem credencial
	// SMTP?". Sem WELCOME_ENC_KEY a feature sobe desabilitada: a API funciona
	// normal e o checkbox de boas-vindas responde 'unavailable' em vez de
	// gravar senha em texto claro em algum fallback.
	welcomeMailEnabled := cfg.SMTPUser != "" && cfg.SMTPPass != ""
	welcomeCipher, err := welcome.NewCipher(cfg.WelcomeEncKey)
	if err != nil {
		logger.Warn("boas-vindas desabilitado: WELCOME_ENC_KEY ausente ou inválida",
			zap.Error(err))
		welcomeCipher = nil
	}
	welcomeSvc := welcome.New(welcome.Config{
		Repo:   welcome.NewRepo(pool),
		Cipher: welcomeCipher,
		Mailer: mailer.New(mailer.Config{
			Enabled: welcomeMailEnabled,
			Host:    cfg.SMTPHost,
			Port:    cfg.SMTPPort,
			User:    cfg.SMTPUser,
			Pass:    cfg.SMTPPass,
			From:    cfg.MailFrom,
		}, logger),
		MailEnabled: welcomeMailEnabled,
		BaseURL:     cfg.WelcomeFrontendURL,
		Log:         logger,
	})
	logger.Info("boas-vindas",
		zap.Bool("enabled", welcomeSvc.Enabled()),
		zap.Bool("smtp", welcomeMailEnabled),
		zap.String("base_url", cfg.WelcomeFrontendURL))

	// Pós-venda (docs/features/post-sale.md). Mailer PRÓPRIO: é transacional
	// (dispara na ação do admin), então não pode depender de
	// NOTIFICATIONS_ENABLED, que liga/desliga o job de alertas das 8h.
	postSaleMailEnabled := cfg.SMTPUser != "" && cfg.SMTPPass != ""
	postSaleSvc := postsale.New(postsale.Config{
		Repo:       postsale.NewRepo(pool),
		Insights:   catalog.NewInsights(pool),
		Detections: detections,
		Storage:    s3Client,
		Mailer: mailer.New(mailer.Config{
			Enabled: postSaleMailEnabled,
			Host:    cfg.SMTPHost,
			Port:    cfg.SMTPPort,
			User:    cfg.SMTPUser,
			Pass:    cfg.SMTPPass,
			From:    cfg.MailFrom,
		}, logger),
		MailEnabled: postSaleMailEnabled,
		// Base pública do frontend. NOTIFICATIONS_BASE_URL já é a base dos CTAs
		// dos emails de alerta — o link do pós-venda mora no mesmo domínio.
		BaseURL: cfg.NotificationsBaseURL,
		Footer: postsale.Footer{
			Email:     "spot@example.com",
			City:      "São Paulo, Brasil",
			Instagram: "https://www.instagram.com/emidiastec/",
			LinkedIn:  "https://www.linkedin.com/in/e-r%C3%A1dios/",
		},
		Log: logger,
	})

	// Espelho de pós-venda (spec do hub 2026-12-10 §4.1): o envio, a primeira
	// abertura e a revogação avisam o hub em segundo plano. A base do link da
	// ficha é a mesma do email. Hub não configurado = nada emite (e a base fica
	// mesmo assim, para o `GET /hub/pos-vendas`).
	var posVendaEmissor postsale.Emissor
	if hc := hub.NewComTimeout(cfg.HubURL, cfg.HubPlatformKey, 25*time.Second); hc.Configured() {
		posVendaEmissor = hc
	}
	postSaleSvc.Repo().SetHub(posVendaEmissor, cfg.NotificationsBaseURL)

	// Emails diários de alerta de campanha (docs/features/campaign-notification-emails.md).
	// Opt-in via NOTIFICATIONS_ENABLED; sem credenciais SMTP, mailer.New retorna noop.
	if cfg.NotificationsEnabled {
		mail := mailer.New(mailer.Config{
			Enabled: cfg.NotificationsEnabled,
			Host:    cfg.SMTPHost,
			Port:    cfg.SMTPPort,
			User:    cfg.SMTPUser,
			Pass:    cfg.SMTPPass,
			From:    cfg.MailFrom,
		}, logger)
		alertRepo := campaignalerts.New(pool)
		alertLogs := campaignalerts.NewLogStore(pool)
		alertSvc := campaignalerts.NewService(alertRepo, alertLogs, usersRepo, mail, cfg.NotificationsBaseURL, logger)
		alertSched := campaignalerts.NewScheduler(pool, alertSvc, cfg.NotificationsSendHour, logger)
		if v := os.Getenv("NOTIFICATIONS_INTERVAL"); v != "" {
			if d, err := time.ParseDuration(v); err == nil && d > 0 {
				alertSched.Interval = d
			}
		}
		go alertSched.Run(ctx)
		logger.Info("campaign notification emails enabled",
			zap.Int("send_hour", cfg.NotificationsSendHour),
			zap.String("base_url", cfg.NotificationsBaseURL))
	}

	assertivenessRepo := assertiveness.New(pool)
	// Assertividade da plataforma: job que recomputa assertiveness_daily.
	// Sempre ligado — é dado derivado e barato, e sem ele o card da Visão
	// Gerencial nasce vazio. Recomputa na subida e a cada 6h.
	assertivenessSched := assertiveness.NewScheduler(pool, assertivenessRepo, logger)
	go assertivenessSched.Run(ctx)

	// Reconciler da fila de fingerprint (incidente 2026-06-12): re-publica
	// fingerprint.generate para materiais presos em pending/generating/failed.
	// Sempre ligado — é rede de segurança, não feature.
	fpQueue := fingerprintqueue.New(pool, nc, logger)
	go fpQueue.Run(ctx)

	// Request metrics writer + IP block-list (painel /admin/monitoring).
	// Async batched writer evita pressionar latência do caminho hot.
	// Documentado em docs/features/admin-monitoring.md.
	metricsCfg := reqmetrics.Config{
		BufferSize: 4096,
		BatchSize:  200,
		FlushEvery: 2 * time.Second,
		Retention:  30 * 24 * time.Hour,
		PruneEvery: 6 * time.Hour,
		SlowMs:     2000,
	}
	metricsWriter := reqmetrics.NewWriter(pool, logger, metricsCfg)
	go metricsWriter.Run(ctx, metricsCfg)

	blockList := reqmetrics.NewBlockList(ctx, pool, logger)
	go blockList.Run(ctx)

	// Campaigns handler with supervisor wired in.
	campaignsHandler := &handlers.CampaignsHandler{
		Repo:       campaigns,
		Supervisor: sup,
		Hub:        hub.New(cfg.HubURL, cfg.HubPlatformKey),
		Ligacoes:   catalog.NewLigacoes(pool),
	}

	/* A rede de seguranca do §8 da spec do codigo da campanha (2026-09-18).
	   O `campanha.upsert` e dispara-e-esquece: sem esta varredura, um evento
	   perdido vira campanha que NUNCA chega ao hub, e nao ha nada em tela
	   nenhuma dizendo que falta alguma. Em regime ela devolve zero linhas.

	   ⚠️ So com o hub configurado: sem este portao, dev e teste ficariam
	   batendo numa URL vazia a cada 15 minutos. E o mesmo portao que o SSO e o
	   `acoes.Servico` (aviso da campanha) ja usam.

	   ⚠️ Goroutine dentro do `cmd/api`, e NAO um binario proprio em `cmd/*`:
	   a regra 6.7 do CLAUDE.md exige duas linhas no `workers.Dockerfile` para
	   CLI novo entrar na imagem, e um job que nao entra na imagem e um job que
	   nunca roda. Como goroutine, ele sobe com a API e morre com ela. */
	/* ⚠️ `NewComTimeout` e nao `New`: os 10s do New sao MENORES que os 15s que o
	   hub espera ao chamar de volta a porta de leitura daqui enquanto trata o
	   `campanha.upsert`. Com 10s, uma ida-e-volta legitima de 12s faz o hub
	   gravar a proposta e este lado ler timeout — a campanha nunca e marcada,
	   o job a reemite para sempre, e cada repeticao escreve mais uma linha no
	   AuditLog de la, que nao tem TTL. Quem espera aqui e um job, nao uma
	   pessoa: pode esperar mais que o outro lado. */
	if hubClient := hub.NewComTimeout(cfg.HubURL, cfg.HubPlatformKey, 25*time.Second); hubClient.Configured() {
		hubnotify.Iniciar(ctx, campaigns, hubnotify.EmissorHTTP{Hub: hubClient})
		logger.Info("hubnotify: reemissao de campanhas ligada",
			zap.Duration("intervalo", hubnotify.Intervalo), zap.Int("por_ciclo", hubnotify.PorCiclo))
	}

	if !hub.New(cfg.HubURL, cfg.HubPlatformKey).Configured() {
		logger.Warn("sugestões: HUB_URL/HUB_PLATFORM_KEY ausentes — /suggestions responde 503 até configurar")
	}

	mcpModulo := mcp.NovoModulo(mcp.DepsModulo{
		Pool:    pool,
		Segredo: []byte(os.Getenv("JWT_SECRET")),
		Origem:  cfg.MCPOrigemPublica,
		Portal:  cfg.NotificationsBaseURL,
		Versao:  "fatia-4",
		Log:     logger,
		Workers: sup,
		// As escritas do MCP chamam o que as telas chamam (plano Fatia 3):
		// mesmo supervisor, mesmo cliente do hub, mesma barreira da ligação.
		Supervisor: sup,
		Hub:        hub.New(cfg.HubURL, cfg.HubPlatformKey),
		Ligacoes:   catalog.NewLigacoes(pool),
		// criar_usuario emite o mesmo convite de boas-vindas da tela /admin/users.
		BoasVindas: acoes.BoasVindasDoServico(welcomeSvc),
		// testar_webhook enfileira na mesma outbox da rota webhook-test.
		Webhooks: deliverer.Outbox(),
		// reenviar_pos_venda usa o mesmo serviço (e o mesmo correio) das rotas de pós-venda.
		PosVenda: postSaleSvc,
	})
	// Varredor: expira pedidos vencidos, fecha aprovadas presas e poda confirmações.
	if mcpModulo != nil {
		go mcpModulo.IniciarVarredor(ctx)
	}

	// A tela /admin/users avisa o hub (usuario.upsert / usuario.desativar) pelo
	// mesmo cliente das outras portas — spec do hub 2026-12-10.
	usersHandler := handlers.NewUsersHandler(usersRepo, welcomeSvc)
	usersHandler.Hub = hub.New(cfg.HubURL, cfg.HubPlatformKey)

	deps := api.Deps{
		Stations:     &handlers.StationsHandler{Repo: stations, Workers: sup},

		StationBillingContacts: &handlers.StationBillingContactsHandler{Repo: catalog.NewBillingContacts(pool)},

		Clients:      &handlers.ClientsHandler{Repo: clients, Hub: hub.New(cfg.HubURL, cfg.HubPlatformKey)},
		Campaigns:    campaignsHandler,
		Commercials:  &handlers.CommercialsHandler{Repo: commercials, NATS: nc, MastersPath: cfg.MastersPath, Supervisor: sup, Log: logger},
		Detections:   &handlers.DetectionsHandler{Repo: detections, CampaignRepo: campaigns, Storage: s3Client, SummaryRepo: dailySumRepo},
		Health:       &handlers.HealthHandler{DB: pool, NATS: nc, Sup: sup},
		StreamHealth: &handlers.StreamHealthHandler{HealthEvents: healthEvents, Stations: stations, Sup: sup},
		Auth:         handlers.NewAuthHandler(pool, usersRepo),
		HubSSO:       handlers.NewHubSSOHandler(pool, usersRepo, hub.New(cfg.HubURL, cfg.HubPlatformKey)),
		// Mesma chave, sentido oposto (RFC-001 §9.2): no SSO o E-monitor
		// pergunta ao hub; aqui o hub avisa o E-monitor. Nenhuma variavel de
		// ambiente nova — e portanto nenhuma linha nova no bloco `environment:`
		// do compose para alguem esquecer, que foi o 503 do PR #8.
		HubSync:      handlers.NewHubSyncHandler(pool, hub.New(cfg.HubURL, cfg.HubPlatformKey)).ComPosVenda(postSaleSvc.Repo()),
		// A porta de LEITURA do hub (Central consolidada, spec 2026-09-02
		// §5.3): mesma chave e mesma origem das duas linhas acima — uma
		// configuracao so para os tres sentidos da ponte, e por isso tambem
		// sem variavel de ambiente nova.
		HubClient:    hub.New(cfg.HubURL, cfg.HubPlatformKey),
		HubClients:   catalog.NewHubClients(pool),
		// A conferencia do codigo da campanha para a TELA (spec do hub
		// 2026-09-18 §4.3) — o quarto sentido da ponte, e o unico em que o
		// pedido nasce no navegador. Mesma chave das linhas acima, e por isso
		// tambem sem variavel de ambiente nova.
		HubCodes:     &handlers.HubCodesHandler{Hub: hub.New(cfg.HubURL, cfg.HubPlatformKey), Ligacoes: catalog.NewLigacoes(pool), Campanhas: campaigns},
		// Fecha a janela de 8h em que um usuario desativado seguia usando o
		// sistema com o token que ja tinha — vale tanto para o `user.deactivate`
		// do hub quanto para o botao de bloqueio do /admin/monitoring, cujo
		// proprio comentario registrava a lacuna.
		Ativos:       auth.NovoVerificadorAtivo(pool, time.Minute),
		APIKey:       auth.NewAPIKeyMiddleware(pool),
		APIKeys:      handlers.NewAPIKeysHandler(pool),
		Admin:        &handlers.AdminHandler{Tiering: tieringJob, Threshold: sup, Calibration: calibrationScheduler, Log: logger},
		SystemHealth: &handlers.SystemHealthHandler{
			DB:            pool,
			NATS:          nc,
			Sup:           sup,
			RedisURL:      cfg.RedisURL,
			S3Endpoint:    cfg.S3Endpoint,
			ClapURL:       os.Getenv("CLAP_VERIFIER_URL"),
			PrometheusURL: os.Getenv("PROMETHEUS_URL"),
			GrafanaURL:    os.Getenv("GRAFANA_URL"),
			JaegerURL:     os.Getenv("JAEGER_URL"),
			Log:           logger,
		},
		AdminMonitoring: &handlers.AdminMonitoringHandler{
			DB:    pool,
			Block: blockList,
			Log:   logger,
		},
		StationFailures: &handlers.StationFailuresHandler{
			Repo: catalog.NewStationFailures(pool),
			Log:  logger,
		},
		CampaignFailures: &handlers.CampaignFailuresHandler{
			Repo: catalog.NewCampaignFailures(pool),
			Log:  logger,
		},
		FailuresDaily: &handlers.FailuresDailyHandler{
			Repo: catalog.NewFailuresDaily(pool),
			Log:  logger,
		},
		Notifications: &handlers.NotificationsHandler{
			Repo: catalog.NewNotifications(pool),
			Log:  logger,
		},
		DailyFailuresDigest: &handlers.DailyFailuresDigestHandler{
			Campaigns: catalog.NewCampaignFailures(pool),
			Seen:      catalog.NewNotifications(pool),
			Log:       logger,
		},
		Metrics:               metricsWriter,
		BlockList:             blockList,
		Webhooks:              handlers.NewWebhooksHandler(pool, clients, deliverer.Outbox()),
		MaterialTypes:         &handlers.MaterialTypesHandler{Repo: matTypesRepo},
		Materials:             &handlers.MaterialsHandler{Repo: matsRepo, MastersPath: cfg.MastersPath, NATS: nc, DistRules: distRulesRepo},
		CampaignMaterials:     &handlers.CampaignMaterialsHandler{Repo: cmpMatsRepo, CampaignRepo: campaigns, Supervisor: sup},
		DistributionRules:     &handlers.DistributionRulesHandler{Repo: distRulesRepo, CampaignRepo: campaigns},
		DistributionOverrides: &handlers.DistributionOverridesHandler{Repo: distOverRepo, Recat: distRulesRepo},
		Pricing:               &handlers.PricingHandler{Repo: pricingRepo, CampaignRepo: campaigns},
		Users:                 usersHandler,
		Welcome:               handlers.NewWelcomeHandler(welcomeSvc),
		PostSale:              handlers.NewPostSaleHandler(postSaleSvc, logger),
		PostSalePublic:        handlers.NewPostSalePublicHandler(postSaleSvc, logger),
		PostSaleHub:           handlers.NewPostSaleHubHandler(postSaleSvc, logger),
		HubFailures: &handlers.HubFailuresHandler{
			Repo:   catalog.NewCampaignFailures(pool),
			Portal: cfg.NotificationsBaseURL,
			Log:    logger,
		},
		HubBilling: &handlers.HubBillingHandler{
			Repo: catalog.NewBillingContext(pool),
			Log:  logger,
		},
		Me:                    handlers.NewMeHandler(usersRepo),
		Reports:               &handlers.ReportsHandler{Detections: detections, CampaignRepo: campaigns, Pool: pool},
		Insights:              handlers.NewInsightsHandler(catalog.NewInsights(pool)),
		LiveMap:               handlers.NewLiveMapHandler(catalog.NewLiveMap(pool)),
		ManagementOverview:    &handlers.ManagementOverviewHandler{Repo: catalog.NewManagementOverview(pool), Workers: sup},
		Assertiveness:         handlers.NewAssertivenessHandler(assertivenessRepo),
		Recordings:            &handlers.RecordingsHandler{Service: recordings, Log: logger},
		// A fila de sugestões mora no hub (spec do hub 2026-10-26). Sem
		// HUB_URL/HUB_PLATFORM_KEY o handler responde 503 em toda rota — de
		// propósito: voltar a gravar no Postgres em silêncio faria a fila ter
		// duas fontes de novo. `cfg.SuggestionsDevEmail` continua sendo lido
		// (o handler antigo, fora do router, e o front ainda o espelham).
		SuggestionsHub:  handlers.NewSuggestionsHubHandler(hub.New(cfg.HubURL, cfg.HubPlatformKey), usersRepo),
		ClientTargetPmm: &handlers.ClientTargetPmmHandler{Repo: catalog.NewClientStationPMM(pool)},
		// MCP do E-monitor (spec 2026-10-27). Segredo = o mesmo JWT_SECRET do
		// portal: salga os hashes das credenciais e assina o pedido OAuth.
		MCP: mcpModulo,
	}

	srv := &http.Server{
		Addr:    ":" + cfg.APIPort,
		Handler: api.NewRouter(deps),
		// ReadHeaderTimeout corta o cliente que abre conexão e não manda header
		// (Slowloris); IdleTimeout recicla keep-alive ocioso. Ambos são seguros
		// pros uploads/downloads grandes daqui — ReadHeaderTimeout não cobre o
		// body, só o header.
		//
		// Read/WriteTimeout ficam ZERADOS de propósito: são deadlines por-request
		// (medidos do início da requisição, body incluído) e matariam upload de
		// material (até 600MB no batch manual) e download de evidência, que são
		// legitimamente longos. O custo consciente: um cliente lento segurando
		// um CSV export ou um download de evidência prende a goroutine — o
		// middleware.Timeout(60s) do chi NÃO cobre isso (ele só cancela o
		// context; nossos handlers de CSV/evidência não fazem select em
		// ctx.Done()). Endpoints autenticados, superfície limitada; se virar
		// problema, a saída é deadline por-handler via http.ResponseController.
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		log.Printf("api listening on :%s", cfg.APIPort)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	// pprof endpoint on a separate internal listener. The handlers were
	// registered on http.DefaultServeMux by the `_ "net/http/pprof"` import;
	// we deliberately keep them off the public api.NewRouter mux so they're
	// never reachable through Cloudflare Tunnel. Access from the host with:
	//   docker compose exec api wget -qO - http://localhost:6060/debug/pprof/profile?seconds=30 > cpu.pprof
	//   go tool pprof cpu.pprof
	// Disable with PPROF_ENABLED=false. Bound to 127.0.0.1 so even within the
	// docker network it's only reachable from inside the api container.
	if os.Getenv("PPROF_ENABLED") != "false" {
		pprofSrv := &http.Server{
			Addr:    "127.0.0.1:6060",
			Handler: http.DefaultServeMux,
		}
		go func() {
			logger.Info("pprof listening on 127.0.0.1:6060 (container-internal)")
			if err := pprofSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				logger.Warn("pprof server exited", zap.Error(err))
			}
		}()
	}

	<-ctx.Done()
	log.Println("shutting down...")

	// Background, e não `ctx`: ver o comentário do `signal.NotifyContext` no
	// topo. Derivado do ctx, este deadline já nasceria vencido.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Os gravadores já receberam o cancelamento via ctx (recordings.Run). Esperar
	// por eles EM PARALELO ao Shutdown: em série, os prazos somariam. Os 8s ficam
	// acima dos 5s de WaitDelay do Capture (o SIGTERM do ffmpeg tem esse tempo para
	// gravar até ~16s de áudio em buffer) e abaixo do stop_grace_period do compose.
	recordersDone := make(chan struct{})
	go func() {
		defer close(recordersDone)
		recordings.WaitRecorders(8 * time.Second)
	}()
	srv.Shutdown(shutdownCtx) //nolint:errcheck
	<-recordersDone
}
