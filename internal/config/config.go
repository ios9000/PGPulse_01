package config

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/ios9000/PGPulse_01/internal/connprofile"
)

// Config is the top-level PGPulse configuration.
type Config struct {
	Server             ServerConfig             `koanf:"server"`
	Storage            StorageConfig            `koanf:"storage"`
	Auth               AuthConfig               `koanf:"auth"`
	Alerting           AlertingConfig           `koanf:"alerting"`
	PlanCapture        PlanCaptureConfig        `koanf:"plan_capture"`
	SettingsSnapshot   SettingsSnapshotConfig   `koanf:"settings_snapshot"`
	StatementSnapshots StatementSnapshotsConfig `koanf:"statement_snapshots"`
	ML                 MLConfig                 `koanf:"ml"`
	Remediation        RemediationConfig        `koanf:"remediation"`
	RCA                RCAConfig                `koanf:"rca"`
	Playbooks              PlaybooksConfig              `koanf:"playbooks"`
	MaintenanceForecast    MaintenanceForecastConfig    `koanf:"maintenance_forecast"`
	OSMetrics              OSMetricsConfig              `koanf:"os_metrics"`
	Instances              []InstanceConfig             `koanf:"instances"`

	// ConnectionProfiles are the named TLS identities that instances refer to,
	// for example with patroni_profile. They exist in the YAML file only.
	ConnectionProfiles []connprofile.Profile `koanf:"connection_profiles"`
}

// RCAConfig holds root cause analysis engine settings (M14).
type RCAConfig struct {
	Enabled                 bool          `koanf:"enabled"`
	LookbackWindow          time.Duration `koanf:"lookback_window"`
	AutoTriggerSeverity     string        `koanf:"auto_trigger_severity"`
	MaxIncidentsPerHour     int           `koanf:"max_incidents_per_hour"`
	RetentionDays           int           `koanf:"retention_days"`
	MaxTraversalDepth       int           `koanf:"max_traversal_depth"`
	MaxCandidateChains      int           `koanf:"max_candidate_chains"`
	MaxMetricsPerRun        int           `koanf:"max_metrics_per_run"`
	MinEdgeScore            float64       `koanf:"min_edge_score"`
	MinChainScore           float64       `koanf:"min_chain_score"`
	DeferredForwardTail     time.Duration `koanf:"deferred_forward_tail"`
	QualityBannerEnabled    bool          `koanf:"quality_banner_enabled"`
	RemediationHooksEnabled  bool          `koanf:"remediation_hooks_enabled"`
	ThresholdBaselineWindow  time.Duration `koanf:"threshold_baseline_window"`
	ThresholdCalmPeriod      time.Duration `koanf:"threshold_calm_period"`
	ThresholdCalmSigma       float64       `koanf:"threshold_calm_sigma"`
}

// StatementSnapshotsConfig holds PGSS snapshot capture settings (M11_01).
type StatementSnapshotsConfig struct {
	Enabled          bool          `koanf:"enabled"`
	Interval         time.Duration `koanf:"interval"`
	RetentionDays    int           `koanf:"retention_days"`
	CaptureOnStartup bool         `koanf:"capture_on_startup"`
	TopN             int           `koanf:"top_n"`
}

// RemediationConfig holds background advisor evaluation settings.
type RemediationConfig struct {
	Enabled              bool          `koanf:"enabled"`
	BackgroundInterval   time.Duration `koanf:"background_interval"`
	RetentionDays        int           `koanf:"retention_days"`
	RCAUrgencyDelta      float64       `koanf:"rca_urgency_delta"`
	ForecastUrgencyDelta float64       `koanf:"forecast_urgency_delta"`
}

// OSMetricsConfig holds global OS metrics collection settings.
type OSMetricsConfig struct {
	Method string `koanf:"method"` // "agent" (default), "sql" (explicit opt-in), "disabled"
}

// AlertingConfig holds alerting engine settings.
type AlertingConfig struct {
	Enabled                 bool         `koanf:"enabled"`
	DefaultConsecutiveCount int          `koanf:"default_consecutive_count"`
	DefaultCooldownMinutes  int          `koanf:"default_cooldown_minutes"`
	DefaultChannels         []string     `koanf:"default_channels"`
	EvaluationTimeoutSec    int          `koanf:"evaluation_timeout_seconds"`
	HistoryRetentionDays    int          `koanf:"history_retention_days"`
	DashboardURL            string       `koanf:"dashboard_url"`
	Email                   *EmailConfig `koanf:"email"`
}

// EmailConfig holds SMTP email notification settings.
type EmailConfig struct {
	Host               string   `koanf:"host"`
	Port               int      `koanf:"port"`
	Username           string   `koanf:"username"`
	Password           string   `koanf:"password"`
	From               string   `koanf:"from"`
	Recipients         []string `koanf:"recipients"`
	TLSSkipVerify      bool     `koanf:"tls_skip_verify"`
	SendTimeoutSeconds int      `koanf:"send_timeout_seconds"`
}

// AuthConfig holds JWT authentication settings.
type AuthConfig struct {
	Enabled         bool                `koanf:"enabled"`           // default: true when storage.dsn is set, false otherwise
	JWTSecret       string              `koanf:"jwt_secret"`        // required when enabled
	RefreshSecret   string              `koanf:"refresh_secret"`    // separate secret for refresh tokens; empty derives one from jwt_secret
	AccessTokenTTL  time.Duration       `koanf:"access_token_ttl"`  // default 24h
	RefreshTokenTTL time.Duration       `koanf:"refresh_token_ttl"` // default 168h (7d)
	BcryptCost      int                 `koanf:"bcrypt_cost"`       // default 12
	InitialAdmin    *InitialAdminConfig `koanf:"initial_admin"`
	LoginRateLimit  LoginRateLimitConfig `koanf:"login_rate_limit"`
}

// LoginRateLimitConfig bounds failed logins on POST /auth/login. A client or
// username that reaches its limit gets 429 until its oldest failure leaves the
// window.
type LoginRateLimitConfig struct {
	// PerIP is the number of failed logins allowed per client address
	// (per /64 for IPv6) in Window. Default 10.
	PerIP int `koanf:"per_ip"`
	// PerUsername is the number of failed logins allowed per username, from
	// all addresses together, in Window. Default 50; -1 turns the
	// per-username limit off.
	PerUsername int `koanf:"per_username"`
	// Window is the sliding window. Default 15m.
	Window time.Duration `koanf:"window"`
}

// WithDefaults returns c with unset fields replaced by their defaults.
func (c LoginRateLimitConfig) WithDefaults() LoginRateLimitConfig {
	if c.PerIP == 0 {
		c.PerIP = 10
	}
	if c.PerUsername == 0 {
		c.PerUsername = 50
	}
	if c.Window == 0 {
		c.Window = 15 * time.Minute
	}
	return c
}

// InitialAdminConfig holds credentials for the first admin user seeded on startup.
type InitialAdminConfig struct {
	Username string `koanf:"username"`
	Password string `koanf:"password"`
}

// ServerConfig holds HTTP server settings.
type ServerConfig struct {
	Listen          string        `koanf:"listen"`
	Port            int           `koanf:"port"`
	LogLevel        string        `koanf:"log_level"`
	CORSEnabled     bool          `koanf:"cors_enabled"`
	CORSOrigin      string        `koanf:"cors_origin"`
	// TrustedProxies lists the IP addresses and CIDR ranges of reverse proxies
	// whose X-Forwarded-For / X-Real-IP headers are believed. Empty (the
	// default) means the headers are ignored and the TCP peer is the client.
	TrustedProxies  []string      `koanf:"trusted_proxies"`
	ReadTimeout     time.Duration `koanf:"read_timeout"`
	WriteTimeout    time.Duration `koanf:"write_timeout"`
	ShutdownTimeout time.Duration `koanf:"shutdown_timeout"`
	// AllowUnixSocketDSN lets instance DSNs sent through the API use a
	// Unix-socket directory as host. Off by default: a socket reaches local
	// databases as the PGPulse OS user.
	AllowUnixSocketDSN bool `koanf:"allow_unix_socket_dsn"`

	// ReadHeaderTimeout bounds how long a client may take to send the request
	// headers. IdleTimeout bounds how long a keep-alive connection may sit
	// between requests. MaxHeaderBytes bounds the size of the request headers.
	ReadHeaderTimeout time.Duration `koanf:"read_header_timeout"`
	IdleTimeout       time.Duration `koanf:"idle_timeout"`
	MaxHeaderBytes    int           `koanf:"max_header_bytes"`

	// MaxBodyBytes is the largest request body any route accepts, except the
	// CSV bulk import, which has its own limit and a row cap.
	MaxBodyBytes           int64 `koanf:"max_body_bytes"`
	BulkImportMaxBodyBytes int64 `koanf:"bulk_import_max_body_bytes"`
	BulkImportMaxRows      int   `koanf:"bulk_import_max_rows"`

	// TLSCert and TLSKey are paths to a PEM certificate (chain) and its
	// private key. When both are set the server speaks HTTPS only.
	TLSCert string `koanf:"tls_cert"`
	TLSKey  string `koanf:"tls_key"`

	// AllowInsecureHTTP permits plain HTTP on a non-loopback address. It is
	// meant for a server whose TLS is terminated by a reverse proxy. The
	// --insecure-http flag sets it too.
	AllowInsecureHTTP bool `koanf:"allow_insecure_http"`
}

// Defaults for the HTTP server limits.
const (
	DefaultReadTimeout            = 30 * time.Second
	DefaultWriteTimeout           = 60 * time.Second
	DefaultShutdownTimeout        = 10 * time.Second
	DefaultReadHeaderTimeout      = 10 * time.Second
	DefaultIdleTimeout            = 120 * time.Second
	DefaultMaxHeaderBytes         = 64 << 10
	DefaultMaxBodyBytes           = 1 << 20
	DefaultBulkImportMaxBodyBytes = 8 << 20
	DefaultBulkImportMaxRows      = 1000
)

// TLSEnabled reports whether the server is configured to serve HTTPS.
func (c ServerConfig) TLSEnabled() bool {
	return c.TLSCert != "" && c.TLSKey != ""
}

// ApplyDefaults fills every unset timeout and size limit with its default.
// Load calls it; callers that build a Config without Load (live mode without
// a config file) must call it themselves.
func (c *ServerConfig) ApplyDefaults() {
	if c.ReadTimeout == 0 {
		c.ReadTimeout = DefaultReadTimeout
	}
	if c.WriteTimeout == 0 {
		c.WriteTimeout = DefaultWriteTimeout
	}
	if c.ShutdownTimeout == 0 {
		c.ShutdownTimeout = DefaultShutdownTimeout
	}
	if c.ReadHeaderTimeout == 0 {
		c.ReadHeaderTimeout = DefaultReadHeaderTimeout
	}
	if c.IdleTimeout == 0 {
		c.IdleTimeout = DefaultIdleTimeout
	}
	if c.MaxHeaderBytes == 0 {
		c.MaxHeaderBytes = DefaultMaxHeaderBytes
	}
	if c.MaxBodyBytes == 0 {
		c.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if c.BulkImportMaxBodyBytes == 0 {
		c.BulkImportMaxBodyBytes = DefaultBulkImportMaxBodyBytes
	}
	if c.BulkImportMaxRows == 0 {
		c.BulkImportMaxRows = DefaultBulkImportMaxRows
	}
}

// StorageConfig holds the PGPulse metadata storage settings.
type StorageConfig struct {
	DSN            string `koanf:"dsn"`
	UseTimescaleDB bool   `koanf:"use_timescaledb"`
	// RetentionDays is how many days of metric data to keep. 0 means the
	// default (30); a negative value disables deletion.
	RetentionDays int `koanf:"retention_days"`
}

// InstanceConfig holds configuration for a single monitored PostgreSQL instance.
type InstanceConfig struct {
	ID          string         `koanf:"id"`
	Name        string         `koanf:"name"`
	DSN         string         `koanf:"dsn"`
	Description string         `koanf:"description"` // optional human-readable label
	Enabled     *bool          `koanf:"enabled"`     // pointer: nil means "not set" → default true
	MaxConns    int            `koanf:"max_conns"`   // max pool connections per instance; default 5
	Intervals   IntervalConfig `koanf:"intervals"`

	// OS Agent (M6)
	AgentURL     string `koanf:"agent_url"`     // optional: "https://host:9187"
	AgentProfile string `koanf:"agent_profile"` // optional: connection_profiles name; needs an https agent_url

	// Patroni (M6)
	PatroniURL     string `koanf:"patroni_url"`      // optional: "http://host:8008"
	PatroniConfig  string `koanf:"patroni_config"`   // optional: "/etc/patroni/patroni.yml"
	PatroniCtlPath string `koanf:"patroni_ctl_path"` // optional: "/usr/bin/patronictl"
	PatroniProfile string `koanf:"patroni_profile"`  // optional: connection_profiles name; needs an https patroni_url

	// ETCD (M6)
	ETCDEndpoints []string `koanf:"etcd_endpoints"` // optional: ["http://host:2379"]
	ETCDProfile   string   `koanf:"etcd_profile"`   // optional: connection_profiles name; needs https endpoints
	ETCDCtlPath   string   `koanf:"etcd_ctl_path"`  // optional: "/usr/local/bin/etcdctl"

	// Per-database analysis (M7)
	IncludeDatabases []string `koanf:"include_databases"`   // glob patterns; empty = include all
	ExcludeDatabases []string `koanf:"exclude_databases"`   // glob patterns; empty = exclude none
	MaxConcurrentDBs int      `koanf:"max_concurrent_dbs"`  // default 5 if zero

	// OS metrics method override (M8_11) — overrides global os_metrics.method for this instance.
	OSMetricsMethod string `koanf:"os_metrics_method"` // "agent", "sql", "disabled"; empty = use global
}

// AgentConfig holds configuration for the pgpulse-agent binary.
type AgentConfig struct {
	ListenAddr     string   `koanf:"listen_addr"`      // default: "0.0.0.0:9187"
	PatroniURL     string   `koanf:"patroni_url"`
	PatroniConfig  string   `koanf:"patroni_config"`
	PatroniCtlPath string   `koanf:"patroni_ctl_path"`
	ETCDEndpoints  []string `koanf:"etcd_endpoints"`
	ETCDCtlPath    string   `koanf:"etcd_ctl_path"`
	MountPoints    []string `koanf:"mount_points"` // empty = all non-tmpfs
}

// IntervalConfig defines collection frequency tiers for an instance.
type IntervalConfig struct {
	High   time.Duration `koanf:"high"`   // default 10s  — connections, locks, wait events
	Medium time.Duration `koanf:"medium"` // default 60s  — replication, statements, checkpoint
	Low    time.Duration `koanf:"low"`    // default 300s — server info, sizes, settings
}

// PlanCaptureConfig holds auto-capture plan settings (M8_02).
type PlanCaptureConfig struct {
	Enabled               bool          `koanf:"enabled"`
	DurationThresholdMs   int64         `koanf:"duration_threshold_ms"`
	DedupWindowSeconds    int           `koanf:"dedup_window_seconds"`
	ScheduledTopNCount    int           `koanf:"scheduled_topn_count"`
	ScheduledTopNInterval time.Duration `koanf:"scheduled_topn_interval"`
	MaxPlanBytes          int           `koanf:"max_plan_bytes"`
	RetentionDays         int           `koanf:"retention_days"`
}

// SettingsSnapshotConfig holds temporal settings snapshot settings (M8_02).
type SettingsSnapshotConfig struct {
	Enabled           bool          `koanf:"enabled"`
	ScheduledInterval time.Duration `koanf:"scheduled_interval"`
	CaptureOnStartup  bool          `koanf:"capture_on_startup"`
	// RetentionDays is how many days of settings snapshots to keep. 0 means
	// the default (90); a negative value disables deletion. The newest
	// snapshot of each instance is never deleted.
	RetentionDays int `koanf:"retention_days"`
}

// MLMetricConfig defines a single metric to track with ML anomaly detection.
type MLMetricConfig struct {
	Key             string `koanf:"key"`
	Period          int    `koanf:"period"`
	Enabled         bool   `koanf:"enabled"`
	ForecastHorizon int    `koanf:"forecast_horizon"`
}

// ForecastConfig holds forecast horizon settings (M8_04).
type ForecastConfig struct {
	Horizon             int     `koanf:"horizon"`
	ConfidenceZ         float64 `koanf:"confidence_z"`
	AlertMinConsecutive int     `koanf:"alert_min_consecutive"`
}

// MLConfig holds ML anomaly detection settings (M8_02).
type MLConfig struct {
	Enabled            bool                `koanf:"enabled"`
	ZScoreWarn         float64             `koanf:"zscore_threshold_warning"`
	ZScoreCrit         float64             `koanf:"zscore_threshold_critical"`
	AnomalyLogic       string              `koanf:"anomaly_logic"`
	CollectionInterval time.Duration       `koanf:"collection_interval"`
	Metrics            []MLMetricConfig    `koanf:"metrics"`
	Persistence        MLPersistenceConfig `koanf:"persistence"`
	Forecast           ForecastConfig      `koanf:"forecast"`
}

// MLPersistenceConfig holds ML baseline persistence settings (M8_03).
type MLPersistenceConfig struct {
	Enabled bool `koanf:"enabled"`
}

// MaintenanceForecastConfig holds maintenance operation forecasting settings (M15_01).
type MaintenanceForecastConfig struct {
	Enabled                    bool          `koanf:"enabled"`
	ETAWindowSize              int           `koanf:"eta_window_size"`
	ETADecayFactor             float64       `koanf:"eta_decay_factor"`
	ETAMinSamples              int           `koanf:"eta_min_samples"`
	EvaluationInterval         time.Duration `koanf:"evaluation_interval"`
	MinDataPoints              int           `koanf:"min_data_points"`
	LookbackWindow             time.Duration `koanf:"lookback_window"`
	VacuumThresholdFallback    int           `koanf:"vacuum_threshold_fallback"`
	VacuumScaleFactorFallback  float64       `koanf:"vacuum_scale_factor_fallback"`
	AnalyzeThresholdFallback   int           `koanf:"analyze_threshold_fallback"`
	AnalyzeScaleFactorFallback float64       `koanf:"analyze_scale_factor_fallback"`
	ReindexBloatThresholdTable float64       `koanf:"reindex_bloat_threshold_table"`
	ReindexBloatThresholdIndex float64       `koanf:"reindex_bloat_threshold_index"`
	BasebackupInterval         time.Duration `koanf:"basebackup_interval"`
	RetentionDays              int           `koanf:"retention_days"`
}

// ApplyDefaults sets zero-value fields to their defaults.
func (c *MaintenanceForecastConfig) ApplyDefaults() {
	if c.ETAWindowSize == 0 {
		c.ETAWindowSize = 10
	}
	if c.ETADecayFactor == 0 {
		c.ETADecayFactor = 0.85
	}
	if c.ETAMinSamples == 0 {
		c.ETAMinSamples = 4
	}
	if c.EvaluationInterval == 0 {
		c.EvaluationInterval = 5 * time.Minute
	}
	if c.MinDataPoints == 0 {
		c.MinDataPoints = 3
	}
	if c.LookbackWindow == 0 {
		c.LookbackWindow = 24 * time.Hour
	}
	if c.VacuumThresholdFallback == 0 {
		c.VacuumThresholdFallback = 50
	}
	if c.VacuumScaleFactorFallback == 0 {
		c.VacuumScaleFactorFallback = 0.2
	}
	if c.AnalyzeThresholdFallback == 0 {
		c.AnalyzeThresholdFallback = 50
	}
	if c.AnalyzeScaleFactorFallback == 0 {
		c.AnalyzeScaleFactorFallback = 0.1
	}
	if c.ReindexBloatThresholdTable == 0 {
		c.ReindexBloatThresholdTable = 0.40
	}
	if c.ReindexBloatThresholdIndex == 0 {
		c.ReindexBloatThresholdIndex = 0.30
	}
	// BasebackupInterval defaults to 0 (disabled) — C4: no pg.wal.bytes_rate metric.
	if c.RetentionDays == 0 {
		c.RetentionDays = 90
	}
}

// PlaybooksConfig holds guided remediation playbook settings (M14_04).
type PlaybooksConfig struct {
	Enabled                 bool          `koanf:"enabled"`
	DefaultStatementTimeout int           `koanf:"default_statement_timeout"`
	DefaultLockTimeout      int           `koanf:"default_lock_timeout"`
	ResultRowLimit          int           `koanf:"result_row_limit"`
	// RunRetentionDays is how many days of playbook runs to keep. 0 means the
	// default (90); a negative value disables deletion.
	RunRetentionDays        int           `koanf:"run_retention_days"`
	ImplicitFeedbackWindow  time.Duration `koanf:"implicit_feedback_window"`
}

// OS metrics collection methods (see docs/security/VETTING.md for the blast radius of each).
const (
	OSMetricsMethodSQL      = "sql"      // reads /proc on the monitored host via pg_read_file()
	OSMetricsMethodAgent    = "agent"    // polls the separate pgpulse-agent over HTTP
	OSMetricsMethodDisabled = "disabled" // no OS metrics
)

// EffectiveOSMetricsMethod returns the OS metrics method that applies to inst:
// the per-instance os_metrics_method override, else the global os_metrics.method,
// else "agent". The pg_read_file() path ("sql") is never chosen implicitly: it
// has to be named in the config. instanceRunner.resolveOSMethod in
// internal/orchestrator/runner.go delegates to this function.
func (c Config) EffectiveOSMetricsMethod(inst InstanceConfig) string {
	if inst.OSMetricsMethod != "" {
		return inst.OSMetricsMethod
	}
	if c.OSMetrics.Method != "" {
		return c.OSMetrics.Method
	}
	return OSMetricsMethodAgent
}

// validOSMetricsMethod reports whether m is a known OS metrics method.
// The empty string is valid and means "not set".
func validOSMetricsMethod(m string) bool {
	switch m {
	case "", OSMetricsMethodAgent, OSMetricsMethodSQL, OSMetricsMethodDisabled:
		return true
	}
	return false
}

// ValidateOSMetrics rejects unknown values of os_metrics.method and
// instances[].os_metrics_method, so a typo cannot silently switch OS metrics off.
func (c Config) ValidateOSMetrics() error {
	if !validOSMetricsMethod(c.OSMetrics.Method) {
		return fmt.Errorf("os_metrics.method %q must be one of: agent, sql, disabled", c.OSMetrics.Method)
	}
	for _, inst := range c.Instances {
		if !validOSMetricsMethod(inst.OSMetricsMethod) {
			return fmt.Errorf("instance %q: os_metrics_method %q must be one of: agent, sql, disabled",
				inst.ID, inst.OSMetricsMethod)
		}
	}
	return nil
}

// SQLOSMetricsInstances returns the IDs of enabled instances whose effective
// OS metrics method is "sql". An instance with Enabled == nil counts as enabled.
func (c Config) SQLOSMetricsInstances() []string {
	var ids []string
	for _, inst := range c.Instances {
		if inst.Enabled != nil && !*inst.Enabled {
			continue
		}
		if c.EffectiveOSMetricsMethod(inst) == OSMetricsMethodSQL {
			ids = append(ids, inst.ID)
		}
	}
	return ids
}

// WarnOSMetricsSQL logs a single WARN line at startup when any enabled instance
// has opted in to os_metrics_method "sql", because that path calls pg_read_file()
// on the monitored server. It reports whether the warning was logged.
func WarnOSMetricsSQL(logger *slog.Logger, cfg Config) bool {
	ids := cfg.SQLOSMetricsInstances()
	if len(ids) == 0 {
		return false
	}
	logger.Warn("os_metrics_method=sql: OS metrics are read with pg_read_file() on the monitored server, "+
		"which needs pg_read_server_files and EXECUTE on pg_read_file(text); consider os_metrics_method agent or disabled, see docs/security/VETTING.md",
		"instances", ids)
	return true
}
