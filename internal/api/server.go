package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ios9000/PGPulse_01/internal/alert"
	"github.com/ios9000/PGPulse_01/internal/audit"
	"github.com/ios9000/PGPulse_01/internal/auth"
	"github.com/ios9000/PGPulse_01/internal/collector"
	"github.com/ios9000/PGPulse_01/internal/config"
	"github.com/ios9000/PGPulse_01/internal/connprofile"
	"github.com/ios9000/PGPulse_01/internal/forecast"
	"github.com/ios9000/PGPulse_01/internal/ml"
	"github.com/ios9000/PGPulse_01/internal/playbook"
	"github.com/ios9000/PGPulse_01/internal/plans"
	"github.com/ios9000/PGPulse_01/internal/rca"
	"github.com/ios9000/PGPulse_01/internal/remediation"
	"github.com/ios9000/PGPulse_01/internal/settings"
	"github.com/ios9000/PGPulse_01/internal/statements"
	"github.com/ios9000/PGPulse_01/internal/storage"
)

// Version is set at build time; defaults to "dev".
var Version = "0.1.0-dev"

// Pinger is satisfied by *pgxpool.Pool. Allows mock in tests.
type Pinger interface {
	Ping(ctx context.Context) error
}

// APIServer holds dependencies for all HTTP handlers.
type APIServer struct {
	store             collector.MetricStore
	instances         []config.InstanceConfig
	profiles          *connprofile.Registry // for the agents of the instances; nil without connection profiles
	serverCfg         config.ServerConfig
	authCfg           config.AuthConfig
	jwtService        *auth.JWTService         // nil when auth disabled
	userStore         auth.UserStore            // nil when auth disabled
	rateLimiter       *auth.RateLimiter         // per client address; nil when auth disabled
	userRateLimiter   *auth.RateLimiter         // per username; nil when auth disabled or the limit is off
	trustedProxies    []netip.Prefix            // proxies whose forwarding headers are believed
	proxyHintOnce     sync.Once                 // logs the trusted_proxies hint at most once
	sessionGuard      *auth.SessionGuard        // nil when auth disabled
	logger            *slog.Logger
	startTime         time.Time
	pool              Pinger                    // nil when using LogStore
	alertRuleStore    alert.AlertRuleStore      // nil when alerting disabled
	alertHistoryStore alert.AlertHistoryStore   // nil when alerting disabled
	evaluator         *alert.Evaluator          // nil when alerting disabled
	notifierRegistry  *alert.NotifierRegistry   // nil when alerting disabled
	alertingCfg       config.AlertingConfig
	connProvider      InstanceConnProvider      // nil until SetConnProvider called
	instanceStore     storage.InstanceStore     // nil when no storage DSN
	planStore         *plans.PGPlanStore        // nil when plan capture disabled
	snapshotStore     *settings.PGSnapshotStore // nil when settings snapshot disabled
	mlDetector        *ml.Detector              // nil until SetMLDetector called
	mlConfig          config.MLConfig
	remediationEngine *remediation.Engine            // nil until SetRemediation called
	remediationStore  remediation.RecommendationStore // nil until SetRemediation called
	metricSource      remediation.MetricSource        // nil until SetRemediation called
	pgssStore         statements.SnapshotStore        // nil when statement snapshots disabled
	pgssCapturer      *statements.SnapshotCapturer    // nil when statement snapshots disabled
	stmtSnapshotsCfg  config.StatementSnapshotsConfig
	rcaEngine         *rca.Engine                     // nil when RCA disabled
	rcaStore          rca.IncidentStore               // nil when RCA disabled
	playbookStore     playbook.PlaybookStore          // nil when playbooks disabled
	playbookExecutor  *playbook.Executor              // nil when playbooks disabled
	playbookResolver  *playbook.Resolver              // nil when playbooks disabled
	forecastEngine    *forecast.ForecastEngine         // nil when forecast disabled
	auditStore        audit.Store                      // nil without persistent storage: audit goes to the log
	liveMode          bool
	memoryRetention   time.Duration
	authMode          auth.AuthMode
}

// New creates an APIServer. jwtSvc and userStore are nil when auth is disabled.
// pool may be nil (LogStore/no-storage mode).
// alertRuleStore, alertHistoryStore, evaluator, and registry are nil when alerting is disabled.
// instanceStore is nil when no storage DSN is configured.
func New(cfg config.Config, store collector.MetricStore, pool Pinger,
	jwtSvc *auth.JWTService, userStore auth.UserStore, logger *slog.Logger,
	alertRuleStore alert.AlertRuleStore, alertHistoryStore alert.AlertHistoryStore,
	evaluator *alert.Evaluator, registry *alert.NotifierRegistry,
	instanceStore storage.InstanceStore,
	liveMode bool, memoryRetention time.Duration, authMode auth.AuthMode,
) *APIServer {
	var rl, userRL *auth.RateLimiter
	if cfg.Auth.Enabled && authMode == auth.AuthEnabled {
		limits := cfg.Auth.LoginRateLimit.WithDefaults()
		rl = auth.NewRateLimiter(limits.PerIP, limits.Window)
		if limits.PerUsername > 0 {
			userRL = auth.NewRateLimiter(limits.PerUsername, limits.Window)
		}
	}
	// config.Load has validated the list. If a config built in code still
	// fails to parse, no proxy is trusted, which is the safe direction.
	trustedProxies, err := auth.ParseTrustedProxies(cfg.Server.TrustedProxies)
	if err != nil {
		if logger != nil {
			logger.Warn("ignoring server.trusted_proxies", "err", err)
		}
		trustedProxies = nil
	}
	var guard *auth.SessionGuard
	if userStore != nil {
		guard = auth.NewSessionGuard(userStore, auth.DefaultSessionCacheTTL)
	}
	return &APIServer{
		sessionGuard:      guard,
		store:             store,
		instances:         cfg.Instances,
		serverCfg:         cfg.Server,
		authCfg:           cfg.Auth,
		jwtService:        jwtSvc,
		userStore:         userStore,
		rateLimiter:       rl,
		userRateLimiter:   userRL,
		trustedProxies:    trustedProxies,
		logger:            logger,
		startTime:         time.Now(),
		pool:              pool,
		alertRuleStore:    alertRuleStore,
		alertHistoryStore: alertHistoryStore,
		evaluator:         evaluator,
		notifierRegistry:  registry,
		alertingCfg:       cfg.Alerting,
		instanceStore:     instanceStore,
		liveMode:          liveMode,
		memoryRetention:   memoryRetention,
		authMode:          authMode,
	}
}

// SetConnectionProfiles sets the opened connection profiles that instances
// refer to by name.
func (s *APIServer) SetConnectionProfiles(profiles *connprofile.Registry) {
	s.profiles = profiles
}

// SetConnProvider sets the connection provider for live-query endpoints
// (replication, activity). Called from main.go after both API server and
// orchestrator are created.
func (s *APIServer) SetConnProvider(cp InstanceConnProvider) {
	s.connProvider = cp
}

// SetPlanStore sets the plan capture store for plan API endpoints.
func (s *APIServer) SetPlanStore(ps *plans.PGPlanStore) {
	s.planStore = ps
}

// SetSnapshotStore sets the settings snapshot store for settings API endpoints.
func (s *APIServer) SetSnapshotStore(ss *settings.PGSnapshotStore) {
	s.snapshotStore = ss
}

// SetMLDetector sets the ML detector for forecast endpoints.
func (s *APIServer) SetMLDetector(d *ml.Detector, cfg config.MLConfig) {
	s.mlDetector = d
	s.mlConfig = cfg
}

// SetRemediation sets the remediation engine, store, and metric source.
func (s *APIServer) SetRemediation(engine *remediation.Engine, store remediation.RecommendationStore, source remediation.MetricSource) {
	s.remediationEngine = engine
	s.remediationStore = store
	s.metricSource = source
}

// SetPGSSStore sets the PGSS snapshot store for statement snapshot endpoints.
func (s *APIServer) SetPGSSStore(store statements.SnapshotStore, cfg config.StatementSnapshotsConfig) {
	s.pgssStore = store
	s.stmtSnapshotsCfg = cfg
}

// SetPGSSCapturer sets the PGSS snapshot capturer for manual capture endpoint.
func (s *APIServer) SetPGSSCapturer(c *statements.SnapshotCapturer) {
	s.pgssCapturer = c
}

// SetRCA sets the RCA engine and incident store for RCA endpoints.
func (s *APIServer) SetRCA(engine *rca.Engine, store rca.IncidentStore) {
	s.rcaEngine = engine
	s.rcaStore = store
}

// SetPlaybooks sets the playbook store, executor, and resolver for playbook endpoints.
func (s *APIServer) SetPlaybooks(store playbook.PlaybookStore, executor *playbook.Executor, resolver *playbook.Resolver) {
	s.playbookStore = store
	s.playbookExecutor = executor
	s.playbookResolver = resolver
}

// SetForecastEngine sets the maintenance forecast engine for forecast endpoints (M15_01).
func (s *APIServer) SetForecastEngine(engine *forecast.ForecastEngine) {
	s.forecastEngine = engine
}

// Routes builds the chi router with all middleware and endpoints.
func (s *APIServer) Routes() http.Handler {
	r := chi.NewRouter()
	root := r

	r.Use(requestIDMiddleware)
	r.Use(securityHeadersMiddleware)
	r.Use(loggerMiddleware(s.logger))
	r.Use(recovererMiddleware(s.logger))
	r.Use(s.bodyLimitMiddleware)
	if s.serverCfg.TLSEnabled() {
		r.Use(hstsMiddleware)
	}
	if s.serverCfg.CORSEnabled {
		r.Use(corsMiddleware(s.serverCfg.CORSOrigin))
	}

	r.Route("/api/v1", func(r chi.Router) {
		// Public endpoints — no auth required.
		r.Get("/health", s.handleHealth)
		r.Get("/system/mode", s.handleSystemMode)

		if s.authCfg.Enabled {
			// Login is rate-limited and public.
			r.Group(func(r chi.Router) {
				r.Use(s.rateLimitMiddleware)
				r.Post("/auth/login", s.handleLogin)
			})
			// Refresh is public (token is the credential).
			r.Post("/auth/refresh", s.handleRefresh)
			// Logout is public for the same reason: it takes the refresh token.
			r.Post("/auth/logout", s.handleLogout)

			// Protected routes — require a valid access token.
			r.Group(func(r chi.Router) {
				r.Use(auth.RequireAuth(s.jwtService, s.sessionGuard, writeErrorRaw))
				// After authentication, before any permission check, so that
				// refused attempts are recorded too.
				r.Use(s.auditMiddleware(root))
				r.Get("/auth/me", s.handleMe)
				r.With(requireSuperAdmin).Get("/audit-log", s.handleListAuditLog)
				r.Get("/instances", s.handleListInstances)
				r.Get("/instances/{id}", s.handleGetInstance)
				r.Get("/instances/{id}/metrics", s.handleQueryMetrics)
				r.Get("/instances/{id}/metrics/current", s.handleCurrentMetrics)
				r.Get("/instances/{id}/metrics/history", s.handleMetricsHistory)
				r.Get("/instances/{id}/metrics/{metric}/forecast", s.handleGetMetricForecast)
				r.Get("/instances/{id}/replication", s.handleReplication)
				r.Get("/instances/{id}/activity/wait-events", s.handleWaitEvents)
				r.Get("/instances/{id}/activity/long-transactions", s.handleLongTransactions)
				r.Get("/instances/{id}/activity/statements", s.handleStatements)
				r.Get("/instances/{id}/activity/locks", s.handleLockTree)
				r.Get("/instances/{id}/activity/progress", s.handleProgress)
				r.Get("/instances/{id}/os", s.handleOSMetrics)
				r.Get("/instances/{id}/cluster", s.handleClusterMetrics)
				r.Get("/instances/{id}/databases", s.handleListDatabases)
				r.Get("/instances/{id}/databases/{dbname}/metrics", s.handleGetDatabaseMetrics)
				r.Get("/instances/{id}/logical-replication", s.handleLogicalReplication)

				// Plan capture routes (M8_02).
				r.Get("/instances/{id}/plans", s.handleListPlans)
				r.Get("/instances/{id}/plans/regressions", s.handleListRegressions)
				r.Get("/instances/{id}/plans/{plan_id}", s.handleGetPlan)

				// Settings snapshot routes (M8_02).
				r.Get("/instances/{id}/settings/history", s.handleSettingsHistory)
				r.Get("/instances/{id}/settings/diff", s.handleSettingsDiff)
				r.Get("/instances/{id}/settings/latest", s.handleSettingsLatest)
				r.Get("/instances/{id}/settings/pending-restart", s.handleSettingsPendingRestart)

				// PGSS snapshot routes (M11_01).
				r.Get("/instances/{id}/snapshots/diff", s.handleSnapshotDiff)
				r.Get("/instances/{id}/snapshots/latest-diff", s.handleLatestDiff)
				r.Get("/instances/{id}/snapshots", s.handleListSnapshots)
				r.Get("/instances/{id}/snapshots/{snapId}", s.handleGetSnapshot)
				r.Get("/instances/{id}/query-insights/{queryid}", s.handleQueryInsights)
				r.Get("/instances/{id}/workload-report/html", s.handleWorkloadReportHTML)
				r.Get("/instances/{id}/workload-report", s.handleWorkloadReport)

				// Plan/settings mutation — require instance_management permission.
				r.Group(func(r chi.Router) {
					r.Use(auth.RequirePermission(auth.PermInstanceManagement, writeErrorRaw))
					r.Post("/instances/{id}/plans/capture", s.handleManualCapture)
					r.Post("/instances/{id}/settings/snapshot", s.handleSettingsManualSnapshot)
					r.Post("/instances/{id}/snapshots/capture", s.handleManualSnapshotCapture)
					r.Post("/instances/{id}/sessions/{pid}/cancel", s.handleSessionCancel)
					r.Post("/instances/{id}/sessions/{pid}/terminate", s.handleSessionTerminate)
					r.Post("/instances/{id}/explain", s.handleExplain)
				})

				// Alert routes (only when alerting enabled).
				if s.alertRuleStore != nil {
					r.Get("/alerts", s.handleGetActiveAlerts)
					r.Get("/alerts/history", s.handleGetAlertHistory)
					r.Get("/alerts/rules", s.handleGetAlertRules)

					// Alert management — require alert_management permission.
					r.Group(func(r chi.Router) {
						r.Use(auth.RequirePermission(auth.PermAlertManagement, writeErrorRaw))
						r.Post("/alerts/rules", s.handleCreateAlertRule)
						r.Put("/alerts/rules/{id}", s.handleUpdateAlertRule)
						r.Delete("/alerts/rules/{id}", s.handleDeleteAlertRule)
						r.Post("/alerts/test", s.handleTestNotification)
					})
				}


				// Remediation routes (always available when engine is set).
				if s.remediationEngine != nil {
					r.Get("/instances/{id}/recommendations", s.handleListRecommendations)
					r.Post("/instances/{id}/diagnose", s.handleDiagnose)
					r.Get("/recommendations", s.handleListAllRecommendations)
					r.Get("/recommendations/rules", s.handleListRemediationRules)

					r.Group(func(r chi.Router) {
						r.Use(auth.RequirePermission(auth.PermAlertManagement, writeErrorRaw))
						r.Put("/recommendations/{id}/acknowledge", s.handleAcknowledgeRecommendation)
					})
				}

				// RCA routes (M14).
				if s.rcaEngine != nil {
					r.Post("/instances/{id}/rca/analyze", s.handleRCAAnalyze)
					r.Get("/instances/{id}/rca/incidents", s.handleRCAListIncidents)
					r.Get("/instances/{id}/rca/incidents/{incidentId}", s.handleRCAGetIncident)
					r.Get("/rca/incidents", s.handleRCAListAllIncidents)
					r.Get("/rca/graph", s.handleRCAGetGraph)

					r.Group(func(r chi.Router) {
						r.Use(auth.RequirePermission(auth.PermAlertManagement, writeErrorRaw))
						r.Put("/rca/incidents/{incidentId}/review", s.handleRCAReviewIncident)
					})
				}

								// Playbook routes (M14_04).
				if s.playbookStore != nil {
					r.Get("/playbooks", s.handleListPlaybooks)
					r.Get("/playbooks/resolve", s.handleResolvePlaybook)

					// Writing a playbook means writing SQL that runs against
					// monitored databases, and promoting one makes it runnable,
					// so every playbook mutation needs instance_management.
					r.Group(func(r chi.Router) {
						r.Use(auth.RequirePermission(auth.PermInstanceManagement, writeErrorRaw))
						r.Post("/playbooks", s.handleCreatePlaybook)
					})

					r.Route("/playbooks/{id}", func(r chi.Router) {
						r.Get("/", s.handleGetPlaybook)
						r.Group(func(r chi.Router) {
							r.Use(auth.RequirePermission(auth.PermInstanceManagement, writeErrorRaw))
							r.Put("/", s.handleUpdatePlaybook)
							r.Post("/deprecate", s.handleDeprecatePlaybook)
							r.Delete("/", s.handleDeletePlaybook)
							r.Post("/promote", s.handlePromotePlaybook)
						})
					})

					r.Post("/instances/{id}/playbooks/{playbookId}/run", s.handleStartRun)
					r.Get("/instances/{id}/playbook-runs", s.handleListInstanceRuns)

					r.Route("/playbook-runs", func(r chi.Router) {
						r.Get("/", s.handleListAllRuns)
						r.Route("/{runId}", func(r chi.Router) {
							r.Get("/", s.handleGetRun)
							r.Post("/abandon", s.handleAbandonRun)
							r.Post("/feedback", s.handleSubmitFeedback)
							r.Route("/steps/{stepOrder}", func(r chi.Router) {
								r.Post("/execute", s.handleExecuteStep)
								r.Post("/skip", s.handleSkipStep)
								r.Post("/retry", s.handleRetryStep)
								r.Post("/request-approval", s.handleRequestApproval)
								r.Group(func(r chi.Router) {
									r.Use(auth.RequirePermission(auth.PermInstanceManagement, writeErrorRaw))
									r.Post("/confirm", s.handleConfirmStep)
									r.Post("/approve", s.handleApproveStep)
								})
							})
						})
					})
				}

				// Forecast routes (M15_01).
				if s.forecastEngine != nil {
					r.Route("/instances/{id}/forecast", func(r chi.Router) {
						r.Get("/eta", s.handleForecastETA)
						r.Get("/eta/{pid}", s.handleForecastETAByPID)
						r.Get("/needs", s.handleForecastNeeds)
						r.Get("/needs/{database}/{table}", s.handleForecastNeedsForTable)
						r.Get("/history", s.handleForecastHistory)
					})
				}

// Instance management — require instance_management permission.
				if s.instanceStore != nil {
					r.Group(func(r chi.Router) {
						r.Use(auth.RequirePermission(auth.PermInstanceManagement, writeErrorRaw))
						r.Post("/instances", s.handleCreateInstance)
						r.Put("/instances/{id}", s.handleUpdateInstance)
						r.Delete("/instances/{id}", s.handleDeleteInstance)
						r.Post("/instances/bulk", s.handleBulkImport)
						r.Post("/instances/{id}/test", s.handleTestConnection)
					})
				}

				// User management routes — require user_management permission.
				r.Group(func(r chi.Router) {
					r.Use(auth.RequirePermission(auth.PermUserManagement, writeErrorRaw))
					r.Post("/auth/register", s.handleRegister)
					r.Get("/auth/users", s.handleListUsers)
					r.Put("/auth/users/{id}", s.handleUpdateUser)
					r.Delete("/auth/users/{id}", s.handleDeleteUser)
					r.Put("/auth/users/{id}/password", s.handleAdminResetPassword)
				})
				r.Put("/auth/me/password", s.handleChangePassword)
			})
		} else {
			// Auth disabled — stub login/refresh so the frontend doesn't break.
			r.Post("/auth/login", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, map[string]interface{}{
					"access_token":  "disabled",
					"refresh_token": "disabled",
				})
			})
			r.Post("/auth/refresh", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, map[string]interface{}{
					"access_token":  "disabled",
					"refresh_token": "disabled",
				})
			})
			r.Post("/auth/logout", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, map[string]string{"status": "signed out"})
			})
			// Inject implicit admin claims for downstream handlers.
			r.Group(func(r chi.Router) {
				r.Use(auth.NewAuthMiddleware(nil, nil, auth.AuthDisabled, writeErrorRaw))
				r.Use(s.auditMiddleware(root))
				r.Get("/auth/me", s.handleMe)
				r.Get("/audit-log", s.handleListAuditLog)
				r.Get("/instances", s.handleListInstances)
				r.Get("/instances/{id}", s.handleGetInstance)
				r.Get("/instances/{id}/metrics", s.handleQueryMetrics)
				r.Get("/instances/{id}/metrics/current", s.handleCurrentMetrics)
				r.Get("/instances/{id}/metrics/history", s.handleMetricsHistory)
				r.Get("/instances/{id}/metrics/{metric}/forecast", s.handleGetMetricForecast)
				r.Get("/instances/{id}/replication", s.handleReplication)
				r.Get("/instances/{id}/activity/wait-events", s.handleWaitEvents)
				r.Get("/instances/{id}/activity/long-transactions", s.handleLongTransactions)
				r.Get("/instances/{id}/activity/statements", s.handleStatements)
				r.Get("/instances/{id}/activity/locks", s.handleLockTree)
				r.Get("/instances/{id}/activity/progress", s.handleProgress)
				r.Get("/instances/{id}/os", s.handleOSMetrics)
				r.Get("/instances/{id}/cluster", s.handleClusterMetrics)
				r.Get("/instances/{id}/databases", s.handleListDatabases)
				r.Get("/instances/{id}/databases/{dbname}/metrics", s.handleGetDatabaseMetrics)
				r.Get("/instances/{id}/logical-replication", s.handleLogicalReplication)

				// Plan capture routes (M8_02).
				r.Get("/instances/{id}/plans", s.handleListPlans)
				r.Get("/instances/{id}/plans/regressions", s.handleListRegressions)
				r.Get("/instances/{id}/plans/{plan_id}", s.handleGetPlan)
				r.Post("/instances/{id}/plans/capture", s.handleManualCapture)

				// Settings snapshot routes (M8_02).
				r.Get("/instances/{id}/settings/history", s.handleSettingsHistory)
				r.Get("/instances/{id}/settings/diff", s.handleSettingsDiff)
				r.Get("/instances/{id}/settings/latest", s.handleSettingsLatest)
				r.Get("/instances/{id}/settings/pending-restart", s.handleSettingsPendingRestart)
				r.Post("/instances/{id}/settings/snapshot", s.handleSettingsManualSnapshot)

				// PGSS snapshot routes (M11_01).
				r.Get("/instances/{id}/snapshots/diff", s.handleSnapshotDiff)
				r.Get("/instances/{id}/snapshots/latest-diff", s.handleLatestDiff)
				r.Get("/instances/{id}/snapshots", s.handleListSnapshots)
				r.Get("/instances/{id}/snapshots/{snapId}", s.handleGetSnapshot)
				r.Get("/instances/{id}/query-insights/{queryid}", s.handleQueryInsights)
				r.Get("/instances/{id}/workload-report/html", s.handleWorkloadReportHTML)
				r.Get("/instances/{id}/workload-report", s.handleWorkloadReport)
				r.Post("/instances/{id}/snapshots/capture", s.handleManualSnapshotCapture)

				// Session kill routes (M8_03).
				r.Post("/instances/{id}/sessions/{pid}/cancel", s.handleSessionCancel)
				r.Post("/instances/{id}/sessions/{pid}/terminate", s.handleSessionTerminate)

				// Explain route (M8_10).
				r.Post("/instances/{id}/explain", s.handleExplain)

				// Alert routes (only when alerting enabled).
				if s.alertRuleStore != nil {
					r.Get("/alerts", s.handleGetActiveAlerts)
					r.Get("/alerts/history", s.handleGetAlertHistory)
					r.Get("/alerts/rules", s.handleGetAlertRules)
					r.Post("/alerts/rules", s.handleCreateAlertRule)
					r.Put("/alerts/rules/{id}", s.handleUpdateAlertRule)
					r.Delete("/alerts/rules/{id}", s.handleDeleteAlertRule)
					r.Post("/alerts/test", s.handleTestNotification)
				}


				// Remediation routes (no auth check when auth disabled).
				if s.remediationEngine != nil {
					r.Get("/instances/{id}/recommendations", s.handleListRecommendations)
					r.Post("/instances/{id}/diagnose", s.handleDiagnose)
					r.Get("/recommendations", s.handleListAllRecommendations)
					r.Get("/recommendations/rules", s.handleListRemediationRules)
					r.Put("/recommendations/{id}/acknowledge", s.handleAcknowledgeRecommendation)
				}

				// RCA routes (M14, no auth check when auth disabled).
				if s.rcaEngine != nil {
					r.Post("/instances/{id}/rca/analyze", s.handleRCAAnalyze)
					r.Get("/instances/{id}/rca/incidents", s.handleRCAListIncidents)
					r.Get("/instances/{id}/rca/incidents/{incidentId}", s.handleRCAGetIncident)
					r.Get("/rca/incidents", s.handleRCAListAllIncidents)
					r.Get("/rca/graph", s.handleRCAGetGraph)
					r.Put("/rca/incidents/{incidentId}/review", s.handleRCAReviewIncident)
				}

								// Playbook routes (M14_04, no auth check when auth disabled).
				if s.playbookStore != nil {
					r.Get("/playbooks", s.handleListPlaybooks)
					r.Get("/playbooks/resolve", s.handleResolvePlaybook)
					r.Post("/playbooks", s.handleCreatePlaybook)
					r.Route("/playbooks/{id}", func(r chi.Router) {
						r.Get("/", s.handleGetPlaybook)
						r.Put("/", s.handleUpdatePlaybook)
						r.Delete("/", s.handleDeletePlaybook)
						r.Post("/promote", s.handlePromotePlaybook)
						r.Post("/deprecate", s.handleDeprecatePlaybook)
					})
					r.Post("/instances/{id}/playbooks/{playbookId}/run", s.handleStartRun)
					r.Get("/instances/{id}/playbook-runs", s.handleListInstanceRuns)
					r.Route("/playbook-runs", func(r chi.Router) {
						r.Get("/", s.handleListAllRuns)
						r.Route("/{runId}", func(r chi.Router) {
							r.Get("/", s.handleGetRun)
							r.Post("/abandon", s.handleAbandonRun)
							r.Post("/feedback", s.handleSubmitFeedback)
							r.Route("/steps/{stepOrder}", func(r chi.Router) {
								r.Post("/execute", s.handleExecuteStep)
								r.Post("/skip", s.handleSkipStep)
								r.Post("/retry", s.handleRetryStep)
								r.Post("/request-approval", s.handleRequestApproval)
								r.Post("/confirm", s.handleConfirmStep)
								r.Post("/approve", s.handleApproveStep)
							})
						})
					})
				}

				// Forecast routes (M15_01, no auth check when auth disabled).
				if s.forecastEngine != nil {
					r.Route("/instances/{id}/forecast", func(r chi.Router) {
						r.Get("/eta", s.handleForecastETA)
						r.Get("/eta/{pid}", s.handleForecastETAByPID)
						r.Get("/needs", s.handleForecastNeeds)
						r.Get("/needs/{database}/{table}", s.handleForecastNeedsForTable)
						r.Get("/history", s.handleForecastHistory)
					})
				}

// Instance management (no auth check when auth disabled).
				if s.instanceStore != nil {
					r.Post("/instances", s.handleCreateInstance)
					r.Put("/instances/{id}", s.handleUpdateInstance)
					r.Delete("/instances/{id}", s.handleDeleteInstance)
					r.Post("/instances/bulk", s.handleBulkImport)
					r.Post("/instances/{id}/test", s.handleTestConnection)
				}
			})
		}
	})

	// Serve embedded frontend — catch-all after API routes.
	r.Handle("/*", s.staticHandler())

	return r
}

// rateLimitMiddleware checks the per-client-address limit before the login
// handler. The per-username limit is checked in handleLogin, once the body
// has been read.
func (s *APIServer) rateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.rateLimiter == nil {
			next.ServeHTTP(w, r)
			return
		}

		s.hintUntrustedProxy(r)
		key := s.loginIPKey(r)
		if !s.rateLimiter.Allow(key) {
			writeRateLimited(w, s.rateLimiter.RetryAfter(key))
			return
		}

		next.ServeHTTP(w, r)
	})
}

// loginIPKey returns the rate-limit key for the client that sent r.
func (s *APIServer) loginIPKey(r *http.Request) string {
	return auth.IPRateKey(auth.ClientIP(r, s.trustedProxies))
}

// hintUntrustedProxy logs, once per process, that a login carried forwarding
// headers from a peer that is not a trusted proxy. Behind a reverse proxy that
// is not listed, every user shares the proxy's address and its login limit.
func (s *APIServer) hintUntrustedProxy(r *http.Request) {
	if s.logger == nil || len(s.trustedProxies) > 0 {
		return
	}
	if r.Header.Get("X-Forwarded-For") == "" && r.Header.Get("X-Real-IP") == "" {
		return
	}
	s.proxyHintOnce.Do(func() {
		s.logger.Warn("login request carries X-Forwarded-For or X-Real-IP, which is ignored because "+
			"server.trusted_proxies is empty; if PGPulse runs behind a reverse proxy, list the proxy's address "+
			"there, otherwise all users share one login rate limit",
			"peer", r.RemoteAddr)
	})
}

// recordLoginFailure counts a failed login against the client address and
// against the username that was tried.
func (s *APIServer) recordLoginFailure(r *http.Request, username string) {
	if s.rateLimiter != nil {
		s.rateLimiter.RecordFailure(s.loginIPKey(r))
	}
	if s.userRateLimiter != nil {
		s.userRateLimiter.RecordFailure(auth.UsernameRateKey(username))
	}
}

func writeRateLimited(w http.ResponseWriter, retryAfter int) {
	if retryAfter < 1 {
		retryAfter = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	writeError(w, http.StatusTooManyRequests, "RATE_LIMITED", "too many login attempts")
}

// handleSystemMode returns the current operating mode (live or persistent).
func (s *APIServer) handleSystemMode(w http.ResponseWriter, _ *http.Request) {
	resp := map[string]any{
		"mode": "persistent",
	}
	if s.liveMode {
		resp["mode"] = "live"
		resp["retention"] = s.memoryRetention.String()
	}
	writeJSON(w, http.StatusOK, resp)
}

// instanceExists reports whether an instance with the given ID is known (DB store or config).
func (s *APIServer) instanceExists(id string) bool {
	if s.instanceStore != nil {
		rec, err := s.instanceStore.Get(context.Background(), id)
		if err == nil && rec != nil {
			return true
		}
	}
	for _, inst := range s.instances {
		if inst.ID == id {
			return true
		}
	}
	return false
}
