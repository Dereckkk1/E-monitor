package api

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/trace"
	"radiocheck/internal/api/handlers"
	"radiocheck/internal/auth"
	"radiocheck/internal/mcp"
	"radiocheck/internal/reqmetrics"
)

// Deps groups all handlers and middleware required by the API router.
//
// External (`/v1`) routes are protected by API key (§13.1).
// Internal (`/v1/internal`) routes require a JWT. Role requirements vary:
//   - viewer: read-only endpoints (campaigns, detections, materials list)
//   - operator: writes and admin reads
//   - admin: mutations, lifecycle ops, user management
//
// /health and /auth/login remain public (no JWT required).
//
// StreamHealth (master) and APIKeys/Auth (fase2) coexist in this router.
type Deps struct {
	Stations              *handlers.StationsHandler
	Clients               *handlers.ClientsHandler
	Campaigns             *handlers.CampaignsHandler
	Commercials           *handlers.CommercialsHandler
	Detections            *handlers.DetectionsHandler
	Health                *handlers.HealthHandler
	StreamHealth          *handlers.StreamHealthHandler
	Auth                  *handlers.AuthHandler
	APIKey                *auth.APIKeyMiddleware
	APIKeys               *handlers.APIKeysHandler
	Admin                 *handlers.AdminHandler
	SystemHealth          *handlers.SystemHealthHandler
	AdminMonitoring       *handlers.AdminMonitoringHandler
	StationFailures       *handlers.StationFailuresHandler
	CampaignFailures      *handlers.CampaignFailuresHandler
	FailuresDaily         *handlers.FailuresDailyHandler
	Webhooks              *handlers.WebhooksHandler
	MaterialTypes         *handlers.MaterialTypesHandler
	Materials             *handlers.MaterialsHandler
	CampaignMaterials     *handlers.CampaignMaterialsHandler
	DistributionRules     *handlers.DistributionRulesHandler
	DistributionOverrides *handlers.DistributionOverridesHandler
	Pricing               *handlers.PricingHandler
	Users                 *handlers.UsersHandler
	Welcome               *handlers.WelcomeHandler
	PostSale              *handlers.PostSaleHandler
	PostSalePublic        *handlers.PostSalePublicHandler
	// PostSaleHub: a porta do pós-venda unificado do hub (spec do hub
	// 2026-11-23 §5). nil = as três rotas /hub/post-sale/* não existem.
	PostSaleHub           *handlers.PostSaleHubHandler
	// HubFailures: as falhas por mês × emissora × tipo, com a compensação
	// cronológica, para a pauta do CS do hub (spec do hub 2026-12-14). nil =
	// a rota /hub/campaigns/{campaignID}/failures-by-month não existe.
	HubFailures           *handlers.HubFailuresHandler

	// StationBillingContacts: os contatos de cobrança da emissora (Para, Cc,
	// telefones) do bloco da /stations/:id/edit (Sugestão #43, spec do hub
	// 2026-12-16-cobranca-emissoras-design §5.2). nil = as rotas não existem.
	StationBillingContacts *handlers.StationBillingContactsHandler

	// HubBilling: o contexto da cobrança semanal às emissoras (spec do hub
	// 2026-12-16-cobranca-emissoras-design §5.3): contato, spots e faixas dos
	// dias cobrados. nil = a rota /hub/campaigns/{campaignID}/billing-context
	// não existe.
	HubBilling *handlers.HubBillingHandler

	Me                    *handlers.MeHandler
	Reports               *handlers.ReportsHandler
	Notifications         *handlers.NotificationsHandler
	DailyFailuresDigest   *handlers.DailyFailuresDigestHandler
	Insights              *handlers.InsightsHandler
	LiveMap               *handlers.LiveMapHandler
	ManagementOverview    *handlers.ManagementOverviewHandler
	Assertiveness         *handlers.AssertivenessHandler
	Recordings            *handlers.RecordingsHandler
	Suggestions           *handlers.SuggestionsHandler
	// SuggestionsHub: a fila de sugestões mora no hub desde 2026-10-26 (spec do
	// hub 2026-10-26). É quem o router usa; `Suggestions` (Postgres) ficou no
	// código e não é mais roteado.
	SuggestionsHub *handlers.SuggestionsHubHandler
	// HubSSO: entrada pela Central de Clientes (RFC-001 §8.1). nil quando a
	// integracao nao esta configurada — a rota simplesmente nao e registrada.
	HubSSO                *handlers.HubSSOHandler
	// HubSync: mutacoes de identidade empurradas pelo hub (RFC-001 §9.2) — o
	// sentido oposto do HubSSO. nil quando a integracao nao esta configurada.
	HubSync               *handlers.HubSyncHandler
	// HubCodes: a conferencia do codigo da campanha para a TELA (spec do hub
	// 2026-09-18 §4.3). O front daqui pergunta ao proprio backend, e e ele que
	// fala com o hub — a chave da plataforma nao desce para o navegador.
	HubCodes              *handlers.HubCodesHandler
	// HubClient/HubClients: a porta de LEITURA do hub (Central consolidada,
	// spec 2026-09-02 §5.3) — o sentido oposto do HubSync, que ESCREVE. São
	// interfaces, e nao os tipos concretos, para o teste de rota montar o
	// router sem banco; e o mesmo motivo de `InsightsRepo` ser interface no
	// handler. Ambos nil = as rotas /hub/* de leitura nao sao registradas.
	HubClient             auth.HubKeyChecker
	HubClients            auth.HubClientResolver
	// Ativos: checagem de is_active por requisicao, com cache. nil mantem o
	// comportamento antigo (so assinatura do JWT) — e e o que os testes de
	// rota usam, por nao terem banco.
	Ativos                *auth.VerificadorAtivo
	ClientTargetPmm       *handlers.ClientTargetPmmHandler
	// MCP do E-monitor (spec 2026-10-27). Nil = MCP não montado (testes ou
	// JWT_SECRET inválido).
	MCP *mcp.Modulo

	// Reqmetrics writer and block-list. Quando ambos são nil, o router não
	// instala telemetria nem enforcement — útil em testes que não querem
	// inicializar o pgxpool.
	Metrics   *reqmetrics.Writer
	BlockList *reqmetrics.BlockList
}

func NewRouter(d Deps) http.Handler {
	r := chi.NewRouter()
	// We deliberately wrap the *router* (not the per-route handlers) with
	// otelhttp at the bottom of this function so chi.RouteContext is populated
	// by the time the span name formatter runs.
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(60 * time.Second))
	// gzip nas respostas compressíveis. Lista explícita de content-types: os
	// proxies de evidência (audio/*, application/pdf) passam intocados —
	// gzipar binário já comprimido só queima CPU.
	r.Use(middleware.Compress(5, "application/json", "text/csv", "text/plain", "image/svg+xml"))
	r.Use(corsMiddleware)
	r.Use(otelRoutePatternMiddleware)

	// IP block enforcement — roda cedo no pipeline para cortar requests
	// banidos antes de qualquer handler/SQL. Exempta rotas de admin para o
	// operador conseguir se desbloquear (ver reqmetrics/blocked.go).
	if d.BlockList != nil {
		r.Use(reqmetrics.BlockMiddleware(d.BlockList))
	}

	// Request telemetry — captura status/duration/route/IP/user e submete
	// async ao writer. Roda como último middleware antes dos handlers para
	// ler o pattern resolvido pelo chi.
	if d.Metrics != nil {
		r.Use(reqmetrics.Middleware(d.Metrics, 2000))
	}

	// External client API — protected by API key (§13.1).
	if d.APIKey != nil {
		r.Route("/v1", func(r chi.Router) {
			r.Group(func(r chi.Router) {
				r.Use(d.APIKey.Middleware)
				// Scope every API-key request to its own client before any
				// handler runs. Without this the shared internal handlers see
				// no JWT claims → ClientScopesFromContext returns nil → "see
				// everything" (cross-tenant BOLA, audit 2026-07-21 C-01).
				r.Use(auth.APIKeyViewerScope)
				r.Route("/detections", func(r chi.Router) {
					r.Get("/", d.Detections.List)
					r.Get("/{id}", d.Detections.Get)
					r.Get("/{id}/evidence", d.Detections.Evidence)
				})
			})
		})
	}

	// Prometheus metrics — public, no auth required (§15.1).
	r.Handle("/metrics", promhttp.Handler())

	// MCP do E-monitor: /mcp, descoberta OAuth e /mcp/oauth/* — fora do
	// /v1/internal porque não usam o JWT do portal (têm autenticação própria).
	if d.MCP != nil {
		d.MCP.MontarPublico(r)
	}

	// Per-IP throttle for the public login endpoint — brute force /
	// credential stuffing defence (audit 2026-07-21 H-04). 10 attempts per
	// minute per IP is generous for a human, ruinous for a stuffing run.
	loginLimiter := auth.NewLoginRateLimiter(10, time.Minute)

	r.Route("/v1/internal", func(r chi.Router) {
		// Public: health check and login do not require JWT.
		r.Get("/health", d.Health.Check)
		if d.Auth != nil {
			r.With(loginLimiter.Middleware).Post("/auth/login", d.Auth.Login)
		}
		// Convite de boas-vindas: público por definição — o destinatário ainda
		// não tem sessão, é justamente onde ele descobre a senha. O token de 32
		// bytes é a credencial. Throttle no mesmo limiter do login porque o
		// endpoint é enumerável em tese (na prática, 2^256 de espaço de busca).
		// Entrada pela Central de Clientes: publica pelo mesmo motivo do login —
		// quem chega aqui ainda nao tem sessao. O codigo de uso unico e a
		// credencial, e ele vive 60s. Mesmo throttle do login.
		if d.HubSSO != nil {
			r.With(loginLimiter.Middleware).Post("/auth/sso", d.HubSSO.Login)
		}
		// Sync do hub: fica FORA do grupo autenticado por JWT de propósito —
		// quem chama é o hub, servidor a servidor, e a credencial dele é a
		// chave de plataforma no cabeçalho, conferida dentro do handler. Não
		// há sessão nem usuário nesta chamada.
		//
		// Sem o loginLimiter: o hub reentrega em rajada legítima quando volta
		// de uma indisponibilidade, e estrangular isso por IP transformaria a
		// recuperação da fila em oito tentativas perdidas.
		if d.HubSync != nil {
			r.Post("/hub/sync", d.HubSync.Receive)
			// Listagem para a reconciliacao noturna do §9.6. Mesma porta do
			// sync — chave de plataforma, sem sessao.
			r.Get("/hub/users", d.HubSync.ListUsers)
			// Conferência diária do espelho de pós-venda (spec 2026-12-10, §4.3): a mesma
			// porta e a mesma chave do /hub/users.
			r.Get("/hub/pos-vendas", d.HubSync.ListPosVendas)
		}
		// Leitura do hub (Central consolidada, spec 2026-09-02 §5.3): a mesma
		// porta servidor-a-servidor do /hub/sync, e pelo mesmo motivo — quem
		// chama é o hub, e a credencial dele é a chave de plataforma, não um
		// JWT de pessoa.
		//
		// Os handlers são OS MESMOS de /insights, /campaigns/{id} e
		// /campaigns/{campaignID}/daily-summary. Nenhuma fórmula é duplicada:
		// quando o cálculo mudar (como mudou em 2026-08-17), o hub muda junto
		// sem deploy. O middleware injeta Claims de viewer com UM cliente, e a
		// partir daí o 403 cross-client do /insights e o 404 anti-oráculo do
		// /campaigns/{id} valem exatamente como valem para um cliente logado.
		//
		// Este `Route("/hub")` convive com os `/hub/sync` e `/hub/users`
		// literais acima — medido com o chi v5.2.5 do go.mod. O que NÃO pode é
		// um segundo `Route` no mesmo prefixo: dois viram panic no boot.
		if d.HubClient != nil && d.HubClients != nil {
			r.Route("/hub", func(r chi.Router) {
				r.Use(auth.RequireHubKeyScoped(d.HubClient, d.HubClients))
				if d.Insights != nil {
					r.Get("/insights", d.Insights.Get)
				}
				if d.Campaigns != nil {
					r.Get("/campaigns/{id}", d.Campaigns.Get)
				}
				if d.Detections != nil {
					// `{campaignID}` e não `{id}`: é o nome que
					// DetectionsHandler.DailySummary lê com chi.URLParam. A
					// spec §5.3 escreveu {id} — está errada, e um param com
					// nome trocado devolve 400 "invalid campaignID" para sempre.
					r.Get("/campaigns/{campaignID}/daily-summary", d.Detections.DailySummary)
				}

				// ——— Módulo Checking (spec do hub 2026-09-14 §4) ———
				//
				// A grade de /detections não se monta só com o daily-summary:
				// ela precisa do escopo (materiais × emissoras), do plano
				// (regras), do cadastro das emissoras, dos tipos, do preço e do
				// PMM alvo. A modal do dia precisa da lista de veiculações e do
				// áudio de cada uma. São OS MESMOS handlers das rotas com JWT —
				// nenhuma fórmula nova, como na Central consolidada.
				//
				// O escopo de cliente que cada handler aplica para um viewer
				// logado vale aqui porque o RequireHubKeyScoped injeta
				// Claims{Role:"viewer", ClientIDs:[cliente do hub_id]}.
				//
				// ⚠️ O nome do parâmetro é o que o handler LÊ: `campaignID` em
				// materials/rules/pricing, `clientID` em clients/*, `id` em
				// evidence e reports. Há teste enumerando os padrões
				// registrados (TestRotasHub_AsRotasDeLeituraEstaoRegistradas) —
				// nenhum código de status pegaria isso.
				//
				// FORA daqui, e é decisão: `distribution-overrides`. O
				// ListByDateRange (handlers/distribution_overrides.go:135) não
				// chama ScopeAllows em lugar nenhum, então sob esta porta ele
				// entregaria o ajuste de qualquer campanha a qualquer chave.
				// Entra quando ganhar a checagem; até lá a modal do dia do hub
				// mostra a nota honesta de "ajuste manual neste dia" em vez de
				// um detalhamento que não pode buscar.
				if d.CampaignMaterials != nil {
					r.Get("/campaigns/{campaignID}/materials", d.CampaignMaterials.ListByCampaign)
				}
				if d.DistributionRules != nil {
					r.Get("/campaigns/{campaignID}/distribution-rules", d.DistributionRules.ListByCampaign)
				}
				if d.Pricing != nil {
					r.Get("/campaigns/{campaignID}/pricing", d.Pricing.ListByCampaign)
				}
				if d.Materials != nil {
					r.Get("/clients/{clientID}/materials", d.Materials.ListByClient)
				}
				if d.ClientTargetPmm != nil {
					r.Get("/clients/{clientID}/target-pmm", d.ClientTargetPmm.List)
				}
				// Catálogo, não dado de cliente — /stations já é legível por
				// qualquer autenticado aqui dentro. O hub chama sempre com
				// `?ids=` (conjunto fechado, teto de 500 no próprio handler).
				if d.Stations != nil {
					r.Get("/stations", d.Stations.List)
				}
				if d.MaterialTypes != nil {
					r.Get("/material-types", d.MaterialTypes.List)
				}
				if d.Detections != nil {
					// A lista de veiculações de um dia/emissora (a modal) e o
					// áudio de cada uma. O Evidence PROXIA os bytes; a variante
					// presigned (/evidence/url) fica de fora de propósito — a
					// URL que ela assina aponta para o MinIO interno, que o
					// navegador de fora não alcança.
					r.Get("/detections", d.Detections.List)
					r.Get("/detections/{id}/evidence", d.Detections.Evidence)
				}
				if d.Reports != nil {
					// O CSV consolidado que o CLIENTE já recebe hoje pela
					// /detections com JWT. O /detections/export continua
					// admin-only e fora daqui; o detalhado do pós-venda
					// (post-sale/detailed.csv, abaixo) é outra rota, no escopo do
					// cliente da chave.
					r.Get("/reports/campaigns/{id}/consolidated.csv", d.Reports.Consolidated)
				}

				// ——— Pós-venda do hub (spec do hub 2026-11-23 §5) ———
				//
				// O documento unificado (rádio + OOH) mora no hub; o número de
				// rádio continua sendo daqui. O POST leva os ajustes do
				// rascunho do hub e devolve o bloco com o MESMO buildBlock —
				// não grava nada. Os CSVs usam a janela de São Paulo
				// (PeriodCSV), a mesma janela do .zip do pós-venda daqui
				// (corrigida em 2026-11-23, F-129).
				if d.PostSaleHub != nil {
					r.Post("/post-sale/block", d.PostSaleHub.Block)
					r.Get("/post-sale/consolidated.csv", d.PostSaleHub.ConsolidatedCSV)
					r.Get("/post-sale/detailed.csv", d.PostSaleHub.DetailedCSV)
				}
				// ——— Falhas por mês para a pauta do CS (spec do hub 2026-12-14) ———
				//
				// `{campaignID}`: é o nome que HubFailuresHandler.ByMonth lê. O
				// handler confere o cliente das claims contra o dono da campanha
				// (404 anti-oráculo), como as outras rotas deste grupo.
				if d.HubFailures != nil {
					r.Get("/campaigns/{campaignID}/failures-by-month", d.HubFailures.ByMonth)
				}

				// ——— O contexto da cobrança às emissoras (spec do hub 2026-12-16) ———
				//
				// POST porque leva a lista de (emissora, tipo, dias); não grava nada.
				// `{campaignID}`: é o nome que HubBillingHandler.Context lê. O handler
				// confere o cliente das claims contra o dono da campanha (404
				// anti-oráculo). Os contatos são catálogo (como /stations), não dado
				// de cliente.
				if d.HubBilling != nil {
					r.Post("/campaigns/{campaignID}/billing-context", d.HubBilling.Context)
				}
			})
		}
		if d.Welcome != nil {
			r.With(loginLimiter.Middleware).Get("/public/welcome/{token}", d.Welcome.Resolve)
		}
		// Pós-venda: o cliente abre pelo link do email, SEM sessão — o token de
		// 32 bytes é a credencial. Throttle no mesmo limiter do login porque a
		// rota é enumerável em tese. Ver docs/features/post-sale.md.
		if d.PostSalePublic != nil {
			r.With(loginLimiter.Middleware).Get("/public/post-sale/{token}", d.PostSalePublic.Resolve)
			r.With(loginLimiter.Middleware).Get("/public/post-sale/{token}/campaigns/{cid}/bundle.zip", d.PostSalePublic.Bundle)
			r.With(loginLimiter.Middleware).Get("/public/post-sale/{token}/campaigns/{cid}/image/{kind}.png", d.PostSalePublic.Image)
		}

		// Protected: all other internal routes require a valid JWT.
		r.Group(func(r chi.Router) {
			r.Use(auth.RequireJWTAtivo(d.Ativos))

			// ── Subgrupo A — viewer-friendly reads ────────────────────────────
			// Chi accumulates middlewares — inner groups do NOT override an outer
			// RequireRole gate. To allow viewer access, these reads live in their
			// own top-level group with RequireRole(admin/operator/viewer), NOT
			// nested inside the admin/operator group below.
			r.Group(func(r chi.Router) {
				r.Use(auth.RequireRole("admin", "operator", "viewer"))

				// Self-service /auth/me* — any authenticated user can manage their
				// own profile. Role, client_id, is_active are NOT mutable via /me.
				if d.Me != nil {
					r.Get("/auth/me", d.Me.Get)
					r.Patch("/auth/me", d.Me.Patch)
					r.Post("/auth/me/password", d.Me.ChangePassword)
				}

				// Campaign reads — literal prefixes BEFORE /{id} so chi resolves
				// /campaigns/financials correctly and doesn't try to parse
				// "financials" as a UUID.
				r.Get("/campaigns", d.Campaigns.List)
				r.Get("/campaigns/financials", d.Campaigns.Financials)
				r.Get("/campaigns/{id}", d.Campaigns.Get)

				// Daily summary — feeds the /detections UI.
				r.Get("/campaigns/{campaignID}/daily-summary", d.Detections.DailySummary)

				// Detection reads — static prefixes BEFORE /{id} so chi doesn't
				// try to parse "aggregate-by-material" as a UUID.
				r.Get("/detections", d.Detections.List)
				r.Get("/detections/aggregate-by-material", d.Detections.AggregateByMaterial)
				r.Get("/detections/{id}", d.Detections.Get)
				r.Get("/detections/{id}/evidence", d.Detections.Evidence)
				r.Get("/detections/{id}/evidence/url", d.Detections.EvidenceURL)

				// Per-client material library list — handler enforces cross-client
				// isolation via client_id from JWT claims.
				r.Get("/clients/{clientID}/materials", d.Materials.ListByClient)

				// GET /clients — admin/operator vê a lista inteira; viewer recebe
				// uma lista com apenas o próprio cliente (scope-check no handler
				// via auth.ClientScopesFromContext). Isso permite que componentes
				// no frontend (CampaignsPage, DetectionsPage, FiltersBar, …)
				// resolvam o nome/logo do cliente vinculado sem precisar de gates
				// de role nem rotas separadas. Writes seguem admin/operator-only
				// no subgrupo B abaixo.
				r.Get("/clients", d.Clients.List)

				// PMM no target por cliente — leitura viewer-friendly (scope-check
				// no handler): a grid de /detections e o /insights do cliente
				// precisam do mapa para exibir "Impactos no target". A escrita
				// fica admin-only no subgrupo B.
				if d.ClientTargetPmm != nil {
					r.Get("/clients/{clientID}/target-pmm", d.ClientTargetPmm.List)
				}

				// Relatórios consolidados de campanha — CSV resumo + JSON pra PDF.
				// Viewer scope checado dentro do handler (mesmo padrão do
				// /detections/aggregate-by-material). O CSV detalhado continua
				// em /detections/export e é admin-only.
				if d.Reports != nil {
					r.Get("/reports/campaigns/{id}/consolidated.csv", d.Reports.Consolidated)
					r.Get("/reports/campaigns/{id}/summary", d.Reports.Summary)
				}

				// Insights dashboard — admin vê tudo; cliente fica restrito ao
				// próprio scope via auth.ClientScopesFromContext (anti-oracle dentro
				// do handler+repo).
				if d.Insights != nil {
					r.Get("/insights", d.Insights.Get)
				}

				// Mapa ao vivo — admin vê todas as emissoras monitoradas + todas
				// as veiculações; viewer fica restrito ao próprio client via
				// auth.ClientScopesFromContext (scope no repo). Doc:
				// docs/features/live-map.md.
				if d.LiveMap != nil {
					r.Get("/live-map", d.LiveMap.Get)
					// Cobertura (municípios no raio da antena) tem endereço
					// próprio porque é estática — o /live-map faz polling de
					// 20s e não pode carregar dado imutável junto.
					r.Get("/live-map/coverage", d.LiveMap.GetCoverage)
				}

				// Web Vitals telemetry — qualquer usuário autenticado posta
				// LCP/INP/CLS/FCP/TTFB do seu navegador. Painel admin agrega.
				if d.AdminMonitoring != nil {
					r.Post("/web-vitals", d.AdminMonitoring.PostVitals)
				}

				// Lookups + leituras necessárias para a página /detections do
				// cliente. Todas GET-only. Writes desses recursos continuam
				// admin/operator-only no subgrupo abaixo. Notas:
				//   - /stations e /stations/{id}: emissoras são broadcasters
				//     "públicos" (sem proprietário). Cliente precisa pra
				//     renderizar nome/cidade nas células da grade.
				//   - /material-types: registry global, sem client_id.
				//   - /campaigns/{campaignID}/{materials|distribution-rules|pricing}:
				//     fazem scope-check no handler (404 anti-oracle) via
				//     auth.ClientScopesFromContext, mesmo padrão de
				//     /campaigns/{id} e /campaigns/{campaignID}/daily-summary.
				r.Get("/stations", d.Stations.List)
				// Antes de /stations/{id}: chi prioriza rota estática sobre
				// param, mas a ordem deixa explícito que "suggest" não é um id.
				r.Get("/stations/suggest", d.Stations.Suggest)
				r.Get("/stations/{id}", d.Stations.Get)
				r.Get("/material-types", d.MaterialTypes.List)
				r.Get("/campaigns/{campaignID}/materials", d.CampaignMaterials.ListByCampaign)
				r.Get("/campaigns/{campaignID}/distribution-rules", d.DistributionRules.ListByCampaign)
				if d.Pricing != nil {
					r.Get("/campaigns/{campaignID}/pricing", d.Pricing.ListByCampaign)
				}
			})

			// ── Subgrupo B — admin/operator (writes + admin reads) ────────────
			r.Group(func(r chi.Router) {
				r.Use(auth.RequireRole("admin", "operator"))

				// /stations: GET (List, Get) ficam no subgrupo A (viewer-friendly)
				// porque a página /detections do cliente precisa do catálogo
				// pra renderizar nome/cidade nas células. Writes + GetThreshold
				// continuam admin/operator-only aqui.
				r.Post("/stations", d.Stations.Create)
				r.Put("/stations/{id}", d.Stations.Update)
				r.Get("/stations/{id}/threshold", d.Stations.GetThreshold)
				r.Patch("/stations/{id}/stream-url", d.Stations.UpdateStreamURL)
				r.Post("/stations/{id}/connection-test", d.Stations.ConnectionTest)
				// Contatos de cobrança (Sugestão #43): leitura e escrita aqui, não
				// no subgrupo A — é dado interno, o cliente não vê. Rota própria:
				// o PUT /stations/{id} reescreve o cadastro inteiro.
				if d.StationBillingContacts != nil {
					r.Get("/stations/{id}/billing-contacts", d.StationBillingContacts.Get)
					r.Put("/stations/{id}/billing-contacts", d.StationBillingContacts.Put)
				}

				// Visão Gerencial — painel da operação inteira (cross-campanha,
				// cross-cliente). Admin/operator-only (sem scope de viewer): por
				// isso fica aqui, não no subgrupo A. Doc:
				// docs/features/management-overview.md.
				if d.ManagementOverview != nil {
					r.Get("/management-overview", d.ManagementOverview.Get)
				}
				// Assertividade da plataforma — alimenta o card da Visão
				// Gerencial. Mesmo gating e mesmos filtros de escopo do
				// /management-overview, mas SEM from/to: a janela é sempre o
				// mês fechado anterior (o mês em curso mentiria pra cima).
				// Doc: docs/features/assertiveness-metric.md.
				if d.Assertiveness != nil {
					r.Get("/assertiveness", d.Assertiveness.Get)
				}
				// Writes em /clients. NÃO usar r.Route() aqui — Route monta
				// sub-tree que captura todos os métodos do prefixo e mascara o
				// GET registrado no subgrupo A (viewer cai no RequireRole
				// admin/operator deste grupo e leva 403). Mesma justificativa de
				// /materials e /distribution-rules. GET (List) vive no subgrupo
				// A com scope-check no handler.
				r.Post("/clients", d.Clients.Create)
				r.Put("/clients/{id}", d.Clients.Update)
				r.Delete("/clients/{id}", d.Clients.Delete)
				// Desativar/reativar — alternativa reversível ao hard-delete
				// quando o cliente tem vínculos (campanhas/materiais/usuários).
				r.Post("/clients/{id}/deactivate", d.Clients.Deactivate)
				r.Post("/clients/{id}/activate", d.Clients.Activate)
				// Cadastro do PMM no target (bulk upsert). Admin/operator-only —
				// NÃO usar r.Route() aqui pelo mesmo motivo dos writes de /clients:
				// mascararia o GET registrado no subgrupo A.
				if d.ClientTargetPmm != nil {
					r.Put("/clients/{clientID}/target-pmm", d.ClientTargetPmm.Bulk)
				}
				if d.APIKeys != nil {
					r.Get("/clients/{clientID}/api-keys", d.APIKeys.List)
					r.Post("/clients/{clientID}/api-keys", d.APIKeys.Create)
					r.Delete("/clients/{clientID}/api-keys/{keyID}", d.APIKeys.Revoke)
				}
				if d.Webhooks != nil {
					// Webhook config + observability + test dispatcher (§13.1.4).
					//
					// Reads (operator+admin): exposing config and delivery
					// history is fine for any authenticated internal user.
					r.Get("/clients/{id}/webhook", d.Webhooks.GetConfig)
					r.Get("/clients/{id}/webhook-deliveries", d.Webhooks.ListDeliveries)
					// Mutations (admin-only): until tenancy is implemented
					// (see follow-ups F-XX), restrict mutations to admins so a
					// regular operator cannot rotate another client's webhook
					// secret or fire a test POST to an attacker-controlled URL.
					r.Group(func(r chi.Router) {
						r.Use(auth.RequireRole("admin"))
						r.Patch("/clients/{id}/webhook", d.Webhooks.PatchConfig)
						r.Post("/clients/{id}/webhook-test", d.Webhooks.SendTest)
					})
				}

				// Campaign writes — reads are in subgrupo A (viewer-friendly).
				// Lifecycle mutations (cancel/start/pause) are admin-only (§18.2.1):
				// until tenancy is wired (follow-ups F-XX), cancellation requires
				// admin so operators can't terminate arbitrary campaigns. /start and
				// /pause also act on global supervisor state.
				r.Post("/campaigns", d.Campaigns.Create)
				// Edita o trio básico (name, start_date, end_date) — usado
				// pelo Step 1 do wizard em modo edit. client_id continua imutável.
				r.Put("/campaigns/{id}", d.Campaigns.Update)
				r.Put("/campaigns/{id}/stations", d.Campaigns.UpdateStations)
				// CPM fixo opcional, setado no Step 6 (pricing) do wizard.
				// Sobrescreve o CPM derivado nas telas de exibição.
				r.Put("/campaigns/{id}/fixed-cpm", d.Campaigns.UpdateFixedCPM)
				r.Delete("/campaigns/{id}", d.Campaigns.Delete)
				/* A conferência do código do hub para a TELA (spec do hub
				   2026-09-18 §4.3). Fica no bloco de ESCRITA de campanha, e não
				   no subgrupo A: quem precisa dela é quem cadastra campanha, e
				   esse é exatamente o par de papéis do `POST /campaigns` deste
				   mesmo bloco.

				   ⚠️ E ela NÃO pode ir para o subgrupo viewer. A resposta diz o
				   nome da campanha e o nome do cliente de qualquer código que se
				   adivinhe — é um oráculo sobre o hub inteiro, e viewer é papel
				   de cliente externo.

				   ⚠️ Nem sob `/v1/internal/hub`: aquele sub-router é guardado
				   por `RequireHubKeyScoped`, a porta por onde o HUB entra aqui
				   com a chave da plataforma. Esta rota é o contrário — o front
				   daqui, com JWT de pessoa, pedindo ao próprio backend que
				   pergunte ao hub, justamente para a chave não descer para o
				   navegador. */
				if d.HubCodes != nil {
					r.Get("/hub-codes/{code}", d.HubCodes.Get)
					// O botão "Ligar os dois clientes" (spec 2026-10-22). Mesmo
					// bloco de escrita de campanha: quem cadastra campanha é quem
					// precisa ligar (decisão 2).
					r.Post("/hub-codes/{code}/ligar", d.HubCodes.Ligar)
				}

				r.Group(func(r chi.Router) {
					r.Use(auth.RequireRole("admin"))
					r.Post("/campaigns/{id}/cancel", d.Campaigns.Cancel)
					r.Put("/campaigns/{id}/start", d.Campaigns.Start)
					r.Put("/campaigns/{id}/pause", d.Campaigns.Pause)
				})

				r.Route("/commercials", func(r chi.Router) {
					r.Get("/", d.Commercials.List)
					r.Post("/", d.Commercials.Upload)
					r.Get("/{id}", d.Commercials.Get)
					r.Get("/{id}/audio", d.Commercials.Audio)
					r.Put("/{id}/stations", d.Commercials.UpdateStations)
					r.Delete("/{id}", d.Commercials.Delete)
				})

				// Material types — global registry (Tasks 13-19).
				// GET (List) ficou no subgrupo A (viewer-friendly): registry
				// global sem client_id, e a página /detections do cliente
				// precisa pra renderizar cor/nome dos tipos. Writes seguem
				// admin/operator-only aqui.
				r.Post("/material-types", d.MaterialTypes.Create)
				r.Put("/material-types/{id}", d.MaterialTypes.Update)
				r.Delete("/material-types/{id}", d.MaterialTypes.Delete)

				// Materials — per-client library (writes and individual reads).
				// ListByClient (GET /clients/{clientID}/materials) lives in subgrupo A.
				r.Route("/materials", func(r chi.Router) {
					r.Post("/", d.Materials.Upload)
					r.Get("/{id}", d.Materials.Get)
					r.Get("/{id}/audio", d.Materials.Audio)
					r.Post("/{id}/similarity/acknowledge", d.Materials.Acknowledge)
					r.Patch("/{id}/title", d.Materials.UpdateTitle)
					r.Patch("/{id}/type", d.Materials.UpdateType)
					r.Patch("/{id}/script", d.Materials.UpdateScript)
					r.Delete("/{id}", d.Materials.Delete)
				})

				// Campaign ↔ Materials link.
				// GET (ListByCampaign) ficou no subgrupo A com scope-check no
				// handler. Writes seguem admin/operator-only aqui.
				//
				// IMPORTANTE: NÃO usar r.Route() aqui — Route cria sub-tree
				// montada no path, capturando todos os métodos do pattern e
				// mascarando o GET registrado no subgrupo A (viewer cai no
				// RequireRole admin/operator deste grupo e leva 403). Registrar
				// método a método mantém os routes folha no mux do parent e
				// cada um respeita o middleware do seu próprio Group.
				r.Post("/campaigns/{campaignID}/materials", d.CampaignMaterials.Link)
				r.Put("/campaigns/{campaignID}/materials/{materialID}/stations", d.CampaignMaterials.UpdateStations)
				r.Delete("/campaigns/{campaignID}/materials/{materialID}", d.CampaignMaterials.Unlink)

				// Distribution rules.
				// GET (ListByCampaign) ficou no subgrupo A com scope-check.
				// Writes seguem admin/operator-only. Mesma justificativa de
				// /materials acima — sem r.Route() pra não engolir o GET do A.
				r.Post("/campaigns/{campaignID}/distribution-rules", d.DistributionRules.Create)
				r.Put("/campaigns/{campaignID}/distribution-rules/{ruleID}", d.DistributionRules.Update)
				r.Delete("/campaigns/{campaignID}/distribution-rules/{ruleID}", d.DistributionRules.Delete)

				// Distribution overrides.
				r.Route("/campaigns/{campaignID}/distribution-overrides", func(r chi.Router) {
					r.Get("/", d.DistributionOverrides.ListByDateRange)
					r.Put("/", d.DistributionOverrides.Upsert)
					r.Delete("/", d.DistributionOverrides.Delete)
				})

				// Pricing por (campanha × emissora) — alimenta o Step 5 do
				// wizard e os valores do resumo em /detections + CPM em
				// /campaigns. Mode: consolidated | per_insertion. Validação
				// forte no repo, retorna 422 em payload inválido.
				// GET (ListByCampaign) ficou no subgrupo A com scope-check.
				// Writes seguem admin/operator-only. Mesma justificativa de
				// /materials e /distribution-rules — sem r.Route() pra não
				// engolir o GET do A.
				if d.Pricing != nil {
					r.Put("/campaigns/{campaignID}/pricing/{stationID}", d.Pricing.Upsert)
					r.Delete("/campaigns/{campaignID}/pricing/{stationID}", d.Pricing.Delete)
				}

				// Detection writes — reads live in subgrupo A (viewer-friendly).
				//
				// Admin-only soft-delete ("desconsiderar veiculação"). Reverter
				// é a operação simétrica via /restore. Veiculação fica zerada
				// nos agregados (daily_play_summary filtra ignored_at IS NULL)
				// mas a evidência e o registro continuam intactos.
				//
				// Admin-only manual entry ("Adicionar veiculação manualmente"):
				// veiculações retroativas. A linha entra em daily_play_summary
				// igual à automática — o categorizer roda pra decidir
				// in_slot/out_slot/out_date/bonus.
				r.Group(func(r chi.Router) {
					r.Use(auth.RequireRole("admin"))
					r.Post("/detections/manual", d.Detections.CreateManual)
					r.Post("/detections/manual/batch", d.Detections.CreateManualBatch)
					r.Post("/detections/{id}/evidence", d.Detections.UploadEvidence)
					r.Get("/detections/{id}/proof/url", d.Detections.ProofURL) // legado (presigned) — browser não alcança localhost:9000
					r.Get("/detections/{id}/proof", d.Detections.Proof)        // proxy dos bytes (JWT) — usado pelo front
					r.Post("/detections/{id}/ignore", d.Detections.Ignore)
					r.Post("/detections/{id}/restore", d.Detections.Restore)
					// CSV export do relatório data/hora — streaming. Prefixo
					// estático /export não colide com /{id} porque ambos estão
					// neste grupo e chi resolve por especificidade.
					r.Get("/detections/export", d.Detections.Export)
				})

				r.Route("/stream-health", func(r chi.Router) {
					r.Get("/", d.StreamHealth.List)
					r.Get("/{stationId}", d.StreamHealth.Detail)
				})
				r.Get("/workers", d.Health.WorkerStatus)

				// Admin-only operational endpoints (§11.4 / §14.4 / §9.4).
				if d.Admin != nil {
					r.Group(func(r chi.Router) {
						r.Use(auth.RequireRole("admin"))
						r.Post("/admin/evidence/tiering/run", d.Admin.RunTiering)
						r.Post("/admin/stations/{id}/threshold/refresh", d.Admin.RefreshThreshold)
						r.Post("/admin/calibration/run", d.Admin.RunCalibration)
					})
				}

				// Admin system-health dashboard endpoint. Single GET that pings
				// every dependency (infra + observability) in parallel and rolls
				// up an "attention" list of currently-broken things. See
				// handlers/system_health.go.
				if d.SystemHealth != nil {
					r.Group(func(r chi.Router) {
						r.Use(auth.RequireRole("admin"))
						r.Get("/admin/system-health", d.SystemHealth.Get)
					})
				}

				// /admin/monitoring — painel de telemetria HTTP, identidades,
				// vitals e bloqueio de IP. Admin-only por completo.
				// Documentado em docs/features/admin-monitoring.md.
				if d.AdminMonitoring != nil {
					r.Group(func(r chi.Router) {
						r.Use(auth.RequireRole("admin"))
						r.Get("/admin/monitoring/overview", d.AdminMonitoring.Overview)
						r.Get("/admin/monitoring/routes", d.AdminMonitoring.Routes)
						r.Get("/admin/monitoring/errors", d.AdminMonitoring.Errors)
						r.Get("/admin/monitoring/slow", d.AdminMonitoring.Slow)
						r.Get("/admin/monitoring/timeline", d.AdminMonitoring.Timeline)
						r.Get("/admin/monitoring/vitals", d.AdminMonitoring.Vitals)
						r.Get("/admin/monitoring/top-actors", d.AdminMonitoring.TopActors)
						r.Get("/admin/monitoring/actor-detail", d.AdminMonitoring.ActorDetail)
						r.Get("/admin/monitoring/blocked-ips", d.AdminMonitoring.BlockedIPs)
						r.Post("/admin/monitoring/block-ip", d.AdminMonitoring.BlockIP)
						r.Delete("/admin/monitoring/block-ip/{ip}", d.AdminMonitoring.UnblockIP)
						r.Post("/admin/monitoring/block-user/{userId}", d.AdminMonitoring.BlockUser)
					})
				}

				// /admin/station-failures — cruzamento de quedas de stream com
				// déficits de campanha por dia. Lista cada emissora que falhou
				// + as campanhas com slots perdidos. Documentado em
				// docs/features/admin-station-failures.md.
				if d.StationFailures != nil {
					r.Group(func(r chi.Router) {
						r.Use(auth.RequireRole("admin"))
						r.Get("/admin/station-failures", d.StationFailures.Get)
					})
				}

				// /admin/campaign-failures — same intent as station-failures but
				// pivoted by campaign. Two list modes (date / historical) plus a
				// drill-in by campaign id. Docs em docs/features/admin-campaign-failures.md.
				if d.CampaignFailures != nil {
					r.Group(func(r chi.Router) {
						r.Use(auth.RequireRole("admin"))
						r.Get("/admin/campaign-failures", d.CampaignFailures.GetList)
						r.Get("/admin/campaign-failures/{id}", d.CampaignFailures.GetByID)
					})
				}

				// /admin/failures-daily — série temporal por dia das MESMAS
				// falhas das duas rotas acima, pra responder "qual parte do mês
				// quebra mais". Aba "Por dia" da mesma página. Docs em
				// docs/features/admin-failures-daily.md.
				if d.FailuresDaily != nil {
					r.Group(func(r chi.Router) {
						r.Use(auth.RequireRole("admin"))
						r.Get("/admin/failures-daily", d.FailuresDaily.Get)
					})
				}

				// /admin/notifications — sininho do dashboard admin.
				// Spec: docs/superpowers/specs/2026-05-25-admin-notifications-and-failure-filter-design.md
				if d.Notifications != nil {
					r.Group(func(r chi.Router) {
						r.Use(auth.RequireRole("admin"))
						r.Get("/admin/notifications", d.Notifications.List)
						r.Post("/admin/notifications/mark-read", d.Notifications.MarkRead)
						r.Post("/admin/notifications/mark-all-read", d.Notifications.MarkAllRead)
					})
				}

				// /admin/daily-failures-digest — modal de resumo diário de
				// falhas (1x/dia/usuário). Reusa notification_reads pro flag
				// "visto". Doc: docs/features/daily-failures-digest-modal.md
				if d.DailyFailuresDigest != nil {
					r.Group(func(r chi.Router) {
						r.Use(auth.RequireRole("admin"))
						r.Get("/admin/daily-failures-digest", d.DailyFailuresDigest.Get)
						r.Post("/admin/daily-failures-digest/ack", d.DailyFailuresDigest.Ack)
					})
				}

				// /recordings — programar gravação de um trecho de stream.
				// Admin-only por completo. Doc: docs/features/scheduled-recording.md
				if d.Recordings != nil {
					r.Group(func(r chi.Router) {
						r.Use(auth.RequireRole("admin"))
						r.Get("/recordings", d.Recordings.List)
						r.Post("/recordings", d.Recordings.Create)
						r.Post("/recordings/{id}/cancel", d.Recordings.Cancel)
						r.Delete("/recordings/{id}", d.Recordings.Delete)
						r.Get("/recordings/{id}/audio", d.Recordings.Audio)
						// Editor de trechos: docs/features/recording-clip-editor.md
						r.Get("/recordings/{id}", d.Recordings.Get)
						r.Get("/recordings/{id}/peaks", d.Recordings.Peaks)
						r.Get("/recordings/{id}/clip", d.Recordings.Clip)
						r.Post("/recordings/{id}/clips", d.Recordings.Clips)
					})
				}

				// Central de Sugestões — admin/operator entram. Desde 2026-10-26 a
				// fila MORA no hub: o handler fala com a porta
				// /api/platform/sugestoes e devolve o JSON de sempre. Rotas
				// método a método (sem r.Route), pela mesma razão de /materials
				// acima; as estáticas vêm ANTES de /{id} — inclusive o
				// POST /suggestions/attachments, que é o upload "sem dono".
				// O SuggestionsHandler de antes (Postgres) não é mais roteado.
				// Doc: docs/features/suggestions-board.md.
				if d.SuggestionsHub != nil {
					r.Post("/suggestions", d.SuggestionsHub.Create)
					r.Get("/suggestions", d.SuggestionsHub.List)
					r.Get("/suggestions/summary", d.SuggestionsHub.Gone)
					r.Get("/suggestions/unread-count", d.SuggestionsHub.UnreadCount)
					r.Post("/suggestions/attachments", d.SuggestionsHub.StageAttachment)
					r.Get("/suggestions/attachments/{aid}/url", d.SuggestionsHub.Gone)
					r.Get("/suggestions/attachments/{aid}", d.SuggestionsHub.ProxyAttachment) // bytes pela API — o navegador nunca recebe URL de bucket
					r.Get("/suggestions/{id}", d.SuggestionsHub.Get)
					r.Patch("/suggestions/{id}", d.SuggestionsHub.Gone) // triagem é no hub
					r.Post("/suggestions/{id}/comments", d.SuggestionsHub.AddComment)
					r.Post("/suggestions/{id}/attachments", d.SuggestionsHub.UploadAttachment)
					r.Post("/suggestions/{id}/read", d.SuggestionsHub.MarkRead)
				}
			}) // end admin/operator group

			// ── MCP: credenciais e consentimento OAuth (admin-only) ──────────
			if d.MCP != nil {
				r.Group(func(r chi.Router) {
					r.Use(auth.RequireRole("admin"))
					d.MCP.MontarAdmin(r)
				})
			}

			// ── Subgrupo C — admin-only: user management CRUD ────────────────
			// New endpoints for managing platform users. Nil-guarded so the
			// handler can be omitted in test harnesses without panicking.
			if d.Users != nil {
				r.Group(func(r chi.Router) {
					r.Use(auth.RequireRole("admin"))
					r.Route("/admin/users", func(r chi.Router) {
						r.Get("/", d.Users.List)
						r.Post("/", d.Users.Create)
						r.Get("/{id}", d.Users.Get)
						r.Patch("/{id}", d.Users.Patch)
						r.Delete("/{id}", d.Users.Delete)
						r.Post("/{id}/password", d.Users.ResetPassword)
					})
				})
			}

			// ── Subgrupo D — admin-only: revogar convite de boas-vindas ──────
			// O convite não expira por tempo (decisão do dono), então revogar é
			// o único jeito de cortar um link vazado.
			if d.Welcome != nil {
				r.Group(func(r chi.Router) {
					r.Use(auth.RequireRole("admin"))
					r.Post("/admin/welcome-invites/{id}/revoke", d.Welcome.Revoke)
				})
			}

			// ── Subgrupo E — admin-only: Pós-venda ──────────────────────────
			// Tela exclusiva de admin: monta o fechamento, revisa o preview e
			// dispara o email com o link pessoal de cada usuário do cliente.
			// Ver docs/features/post-sale.md.
			if d.PostSale != nil {
				r.Group(func(r chi.Router) {
					r.Use(auth.RequireRole("admin"))
					r.Get("/post-sale/reports", d.PostSale.List)
					r.Post("/post-sale/reports", d.PostSale.Create)
					r.Get("/post-sale/reports/{id}", d.PostSale.Get)
					r.Patch("/post-sale/reports/{id}", d.PostSale.Update)
					r.Get("/post-sale/reports/{id}/preview", d.PostSale.Preview)
					r.Get("/post-sale/reports/{id}/recipients", d.PostSale.Recipients)
					r.Post("/post-sale/reports/{id}/assets", d.PostSale.UploadAssets)
					r.Post("/post-sale/reports/{id}/publish", d.PostSale.Publish)
					r.Post("/post-sale/reports/{id}/resend", d.PostSale.Resend)
					// Antes do rascunho existir: o passo 1 do wizard pergunta
					// quem receberia pelo cliente escolhido.
					r.Get("/post-sale/recipients", d.PostSale.RecipientsPreview)
					r.Post("/post-sale/recipients/{rid}/revoke", d.PostSale.RevokeRecipient)
				})
			}
		}) // end RequireJWT group
	})

	// Wrap the whole router with OpenTelemetry's HTTP instrumentation. The
	// otelhttp handler reads any inbound traceparent header, starts a server
	// span, and terminates it when the response is flushed. Outbound calls
	// made with otelhttp.NewTransport (e.g. webhook deliveries) become
	// children of the active span.
	//
	// Span names default to "<method> <url-path>". A chi middleware at the
	// top of the stack rewrites them to the matched route pattern (e.g.
	// "GET /v1/internal/clients/{clientID}/api-keys") once chi resolves it,
	// so dashboards don't blow up cardinality with raw IDs.
	return Router{
		Handler: otelhttp.NewHandler(r, "radiocheck-api",
			otelhttp.WithSpanNameFormatter(func(_ string, req *http.Request) string {
				return req.Method + " " + req.URL.Path
			}),
		),
		Mux: r,
	}
}

// Router é o que NewRouter devolve: o handler embrulhado em telemetria, com o
// roteador chi por baixo exposto.
//
// O `Mux` existe por uma razão só, e é de TESTE: sem ele não há como enumerar
// as rotas registradas (`chi.Walk`), porque o `otelhttp.NewHandler` esconde o
// mux atrás de um `http.Handler` opaco. E enumerar é a ÚNICA forma honesta de
// provar que uma rota do grupo `/hub` existe: um caminho inventado ali dentro
// responde 401, não 404 — o middleware do grupo roda antes do roteamento
// interno —, então nenhum código de status distingue "rota registrada" de
// "rota que nunca existiu". Medido em produção em 2026-09-14.
//
// O embedding mantém `NewRouter` com assinatura `http.Handler`: nada fora dos
// testes precisa saber que este tipo existe.
type Router struct {
	http.Handler
	Mux *chi.Mux
}

// otelRoutePatternMiddleware rewrites the active span name to the matched
// chi route pattern after the inner handler returns.
func otelRoutePatternMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		if rctx := chi.RouteContext(r.Context()); rctx != nil && rctx.RoutePattern() != "" {
			trace.SpanFromContext(r.Context()).SetName(r.Method + " " + rctx.RoutePattern())
		}
	})
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Mcp-Protocol-Version, Mcp-Session-Id, Mcp-Method, Mcp-Name, Last-Event-ID")
		w.Header().Set("Access-Control-Expose-Headers", "WWW-Authenticate, Mcp-Session-Id, Mcp-Protocol-Version, Retry-After")
		if r.Method == "OPTIONS" {
			w.WriteHeader(204)
			return
		}
		next.ServeHTTP(w, r)
	})
}
