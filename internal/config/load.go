package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"

	"github.com/ios9000/PGPulse_01/internal/metrickey"
)

// Load reads configuration from the YAML file at path, applies
// PGPULSE_* environment variable overrides, and validates the result.
func Load(path string) (Config, error) {
	return LoadWithOptions(path, LoadOptions{})
}

// LoadWithOptions is Load with command-line overrides applied before
// validation.
func LoadWithOptions(path string, opts LoadOptions) (Config, error) {
	k := koanf.New(".")

	if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
		return Config{}, fmt.Errorf("load config file %q: %w", path, err)
	}

	if err := k.Load(env.Provider("PGPULSE_", ".", transformEnvKey), nil); err != nil {
		return Config{}, fmt.Errorf("load env config: %w", err)
	}

	var cfg Config
	if err := k.Unmarshal("", &cfg); err != nil {
		return Config{}, fmt.Errorf("unmarshal config: %w", err)
	}

	// Authentication fails closed: a config that does not say auth.enabled
	// gets authentication whenever there is a storage database to hold users.
	// Without storage (live mode) there is no user store, so auth stays off
	// and the listener is restricted to loopback instead (see ResolveListen).
	if !k.Exists("auth.enabled") {
		cfg.Auth.Enabled = cfg.Storage.DSN != ""
	}
	if opts.DisableAuth {
		cfg.Auth.Enabled = false
	}

	if err := validate(&cfg); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// transformEnvKey maps PGPULSE_SERVER_LISTEN → server.listen.
// koanf passes the full env key name; we strip the prefix, lowercase, and
// replace underscores with dots to match the YAML key hierarchy.
func transformEnvKey(s string) string {
	s = strings.TrimPrefix(s, "PGPULSE_")
	return strings.ReplaceAll(strings.ToLower(s), "_", ".")
}

var validLogLevels = map[string]bool{
	"debug": true,
	"info":  true,
	"warn":  true,
	"error": true,
}

// validate applies defaults and enforces required fields.
func validate(cfg *Config) error {
	if cfg.Server.Listen == "" {
		if cfg.Server.Port > 0 {
			cfg.Server.Listen = fmt.Sprintf(":%d", cfg.Server.Port)
		} else {
			cfg.Server.Listen = ":8080"
		}
	}
	if cfg.Server.LogLevel == "" {
		cfg.Server.LogLevel = "info"
	}
	if !validLogLevels[cfg.Server.LogLevel] {
		return fmt.Errorf("server.log_level %q must be one of: debug, info, warn, error", cfg.Server.LogLevel)
	}

	if err := validateServerLimits(&cfg.Server); err != nil {
		return err
	}
	if cfg.Server.CORSOrigin == "" {
		cfg.Server.CORSOrigin = "http://localhost:5173"
	}

	if cfg.Storage.RetentionDays == 0 {
		cfg.Storage.RetentionDays = 30
	}

	if err := validateTrustedProxies(cfg.Server.TrustedProxies); err != nil {
		return err
	}

	if err := cfg.ValidateOSMetrics(); err != nil {
		return err
	}

	if err := validateAuth(cfg); err != nil {
		return err
	}

	if err := validateAlerting(cfg); err != nil {
		return err
	}

	// ML metric keys follow the naming standard (docs/metric-naming.md). Keys
	// written with a retired name, or without a tier as older examples had
	// them ("cache.hit_ratio"), are translated so they match stored data.
	for i := range cfg.ML.Metrics {
		cfg.ML.Metrics[i].Key = metrickey.Qualify(cfg.ML.Metrics[i].Key)
	}

	// ML forecast defaults.
	if cfg.ML.Forecast.AlertMinConsecutive == 0 {
		cfg.ML.Forecast.AlertMinConsecutive = 3
	}

	// Remediation defaults.
	if cfg.Remediation.BackgroundInterval == 0 {
		cfg.Remediation.BackgroundInterval = 5 * time.Minute
	}
	if cfg.Remediation.RetentionDays == 0 {
		cfg.Remediation.RetentionDays = 30
	}
	if cfg.Remediation.RCAUrgencyDelta == 0 {
		cfg.Remediation.RCAUrgencyDelta = 1.0
	}
	if cfg.Remediation.ForecastUrgencyDelta == 0 {
		cfg.Remediation.ForecastUrgencyDelta = 0.5
	}

	// Settings snapshot defaults.
	if cfg.SettingsSnapshot.RetentionDays == 0 {
		cfg.SettingsSnapshot.RetentionDays = 90
	}

	// Statement snapshots defaults.
	if cfg.StatementSnapshots.Interval == 0 {
		cfg.StatementSnapshots.Interval = 30 * time.Minute
	}
	if cfg.StatementSnapshots.RetentionDays == 0 {
		cfg.StatementSnapshots.RetentionDays = 30
	}
	if cfg.StatementSnapshots.TopN == 0 {
		cfg.StatementSnapshots.TopN = 50
	}

	// RCA defaults.
	if cfg.RCA.LookbackWindow == 0 {
		cfg.RCA.LookbackWindow = 30 * time.Minute
	}
	if cfg.RCA.AutoTriggerSeverity == "" {
		cfg.RCA.AutoTriggerSeverity = "critical"
	}
	if cfg.RCA.MaxIncidentsPerHour == 0 {
		cfg.RCA.MaxIncidentsPerHour = 10
	}
	if cfg.RCA.RetentionDays == 0 {
		cfg.RCA.RetentionDays = 90
	}
	if cfg.RCA.MaxTraversalDepth == 0 {
		cfg.RCA.MaxTraversalDepth = 5
	}
	if cfg.RCA.MaxCandidateChains == 0 {
		cfg.RCA.MaxCandidateChains = 5
	}
	if cfg.RCA.MaxMetricsPerRun == 0 {
		cfg.RCA.MaxMetricsPerRun = 50
	}
	if cfg.RCA.MinEdgeScore == 0 {
		cfg.RCA.MinEdgeScore = 0.25
	}
	if cfg.RCA.MinChainScore == 0 {
		cfg.RCA.MinChainScore = 0.40
	}
	if cfg.RCA.DeferredForwardTail == 0 {
		cfg.RCA.DeferredForwardTail = 5 * time.Minute
	}
	if cfg.RCA.ThresholdBaselineWindow == 0 {
		cfg.RCA.ThresholdBaselineWindow = 4 * time.Hour
	}
	if cfg.RCA.ThresholdCalmPeriod == 0 {
		cfg.RCA.ThresholdCalmPeriod = 15 * time.Minute
	}
	if cfg.RCA.ThresholdCalmSigma == 0 {
		cfg.RCA.ThresholdCalmSigma = 1.5
	}

	// Playbook defaults.
	if cfg.Playbooks.DefaultStatementTimeout == 0 {
		cfg.Playbooks.DefaultStatementTimeout = 5
	}
	if cfg.Playbooks.DefaultLockTimeout == 0 {
		cfg.Playbooks.DefaultLockTimeout = 5
	}
	if cfg.Playbooks.ResultRowLimit == 0 {
		cfg.Playbooks.ResultRowLimit = 100
	}
	if cfg.Playbooks.RunRetentionDays == 0 {
		cfg.Playbooks.RunRetentionDays = 90
	}
	if cfg.Playbooks.ImplicitFeedbackWindow == 0 {
		cfg.Playbooks.ImplicitFeedbackWindow = 5 * time.Minute
	}

	// Maintenance forecast defaults (M15_01).
	cfg.MaintenanceForecast.ApplyDefaults()

	if len(cfg.Instances) == 0 {
		return fmt.Errorf("at least one instance must be configured")
	}

	if err := validateConnections(cfg); err != nil {
		return err
	}

	for i := range cfg.Instances {
		inst := &cfg.Instances[i]

		if inst.ID == "" {
			return fmt.Errorf("instance[%d]: id is required", i)
		}
		if inst.DSN == "" {
			return fmt.Errorf("instance[%d]: dsn is required", i)
		}
		if inst.Enabled == nil {
			v := true
			inst.Enabled = &v
		}
		if inst.MaxConns == 0 {
			inst.MaxConns = 5
		}
		if inst.Intervals.High == 0 {
			inst.Intervals.High = 10 * time.Second
		}
		if inst.Intervals.Medium == 0 {
			inst.Intervals.Medium = 60 * time.Second
		}
		if inst.Intervals.Low == 0 {
			inst.Intervals.Low = 300 * time.Second
		}
	}

	return nil
}

// validateAlerting applies alerting defaults and validates alerting config when enabled.
func validateAlerting(cfg *Config) error {
	alertingDefaults(&cfg.Alerting)
	if cfg.Alerting.Enabled && cfg.Storage.DSN == "" {
		return fmt.Errorf("alerting.enabled=true requires storage.dsn to be configured")
	}
	for _, ch := range cfg.Alerting.DefaultChannels {
		if ch == "email" {
			if cfg.Alerting.Email == nil {
				return fmt.Errorf("alerting.email config required when 'email' is in default_channels")
			}
			if cfg.Alerting.Email.Host == "" {
				return fmt.Errorf("alerting.email.host is required")
			}
			if cfg.Alerting.Email.From == "" {
				return fmt.Errorf("alerting.email.from is required")
			}
			if len(cfg.Alerting.Email.Recipients) == 0 {
				return fmt.Errorf("alerting.email.recipients must not be empty")
			}
		}
	}
	return nil
}

func alertingDefaults(c *AlertingConfig) {
	if c.DefaultConsecutiveCount == 0 {
		c.DefaultConsecutiveCount = 3
	}
	if c.DefaultCooldownMinutes == 0 {
		c.DefaultCooldownMinutes = 15
	}
	if c.EvaluationTimeoutSec == 0 {
		c.EvaluationTimeoutSec = 5
	}
	if c.HistoryRetentionDays == 0 {
		c.HistoryRetentionDays = 30
	}
	if c.Email != nil {
		if c.Email.Port == 0 {
			c.Email.Port = 587
		}
		if c.Email.SendTimeoutSeconds == 0 {
			c.Email.SendTimeoutSeconds = 10
		}
	}
}

// validateServerLimits applies the HTTP server defaults and rejects negative
// limits and a half-configured TLS pair.
func validateServerLimits(c *ServerConfig) error {
	durations := map[string]time.Duration{
		"read_timeout":        c.ReadTimeout,
		"write_timeout":       c.WriteTimeout,
		"shutdown_timeout":    c.ShutdownTimeout,
		"read_header_timeout": c.ReadHeaderTimeout,
		"idle_timeout":        c.IdleTimeout,
	}
	for name, d := range durations {
		if d < 0 {
			return fmt.Errorf("server.%s must not be negative", name)
		}
	}
	sizes := map[string]int64{
		"max_header_bytes":           int64(c.MaxHeaderBytes),
		"max_body_bytes":             c.MaxBodyBytes,
		"bulk_import_max_body_bytes": c.BulkImportMaxBodyBytes,
		"bulk_import_max_rows":       int64(c.BulkImportMaxRows),
	}
	for name, n := range sizes {
		if n < 0 {
			return fmt.Errorf("server.%s must not be negative", name)
		}
	}
	if (c.TLSCert == "") != (c.TLSKey == "") {
		return fmt.Errorf("server.tls_cert and server.tls_key must be set together")
	}
	c.ApplyDefaults()
	return nil
}

// validateAuth applies auth defaults and validates auth config when enabled.
// It refuses the example JWT secrets and the example initial admin passwords.
func validateAuth(cfg *Config) error {
	if !cfg.Auth.Enabled {
		return nil
	}
	if cfg.Storage.DSN == "" {
		return fmt.Errorf("auth.enabled=true requires storage.dsn to be configured")
	}
	if cfg.Auth.JWTSecret == "" {
		return fmt.Errorf("auth.jwt_secret is not set: authentication is on by default when storage.dsn is configured; " +
			"set auth.jwt_secret to at least 32 random characters (for example: openssl rand -base64 32), " +
			"or set auth.enabled: false to run without authentication on a loopback address only")
	}
	if len(cfg.Auth.JWTSecret) < 32 {
		return fmt.Errorf("auth.jwt_secret must be at least 32 characters")
	}
	if IsPlaceholderJWTSecret(cfg.Auth.JWTSecret) {
		return fmt.Errorf("auth.jwt_secret is the published example value, so anyone could forge tokens; " +
			"replace it with at least 32 random characters (for example: openssl rand -base64 32)")
	}
	if cfg.Auth.RefreshSecret != "" && IsPlaceholderJWTSecret(cfg.Auth.RefreshSecret) {
		return fmt.Errorf("auth.refresh_secret is the published example value; replace it or leave it empty")
	}
	if cfg.Auth.RefreshSecret != "" {
		if len(cfg.Auth.RefreshSecret) < 32 {
			return fmt.Errorf("auth.refresh_secret must be at least 32 characters, or empty to derive it from auth.jwt_secret")
		}
		if cfg.Auth.RefreshSecret == cfg.Auth.JWTSecret {
			return fmt.Errorf("auth.refresh_secret must differ from auth.jwt_secret; " +
				"leave it empty to derive a separate refresh key from auth.jwt_secret")
		}
	}
	if cfg.Auth.InitialAdmin != nil && IsPlaceholderPassword(cfg.Auth.InitialAdmin.Password) {
		return fmt.Errorf("auth.initial_admin.password is the published example value %q; set a real password, "+
			"or remove auth.initial_admin once the first admin exists", cfg.Auth.InitialAdmin.Password)
	}
	if cfg.Auth.AccessTokenTTL == 0 {
		cfg.Auth.AccessTokenTTL = 24 * time.Hour
	}
	if cfg.Auth.RefreshTokenTTL == 0 {
		cfg.Auth.RefreshTokenTTL = 7 * 24 * time.Hour
	}
	rl := cfg.Auth.LoginRateLimit
	if rl.PerIP < 0 {
		return fmt.Errorf("auth.login_rate_limit.per_ip must be at least 1 (got %d)", rl.PerIP)
	}
	if rl.PerUsername < -1 {
		return fmt.Errorf("auth.login_rate_limit.per_username must be at least 1, or -1 to turn it off (got %d)", rl.PerUsername)
	}
	if rl.Window < 0 {
		return fmt.Errorf("auth.login_rate_limit.window must not be negative (got %s)", rl.Window)
	}
	cfg.Auth.LoginRateLimit = rl.WithDefaults()
	if cfg.Auth.BcryptCost == 0 {
		cfg.Auth.BcryptCost = 12
	}
	return nil
}
