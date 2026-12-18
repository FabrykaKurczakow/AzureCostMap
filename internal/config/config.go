// Package config loads azurecostmap's configuration via Viper. It layers an
// optional YAML file under AZURECOSTMAP_* env overrides, binds the standard
// AZURE_* service-principal variables (so azidentity-style credentials resolve
// natively), and validates required fields before any work begins.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"github.com/spf13/viper"
)

// Config is the full azurecostmap runtime configuration.
type Config struct {
	Neo4j           Neo4jConfig           `mapstructure:"neo4j"`
	Azure           AzureConfig           `mapstructure:"azure"`
	Extract         ExtractConfig         `mapstructure:"extract"`
	Classification  ClassificationConfig  `mapstructure:"classification"`
	Recommendations RecommendationsConfig `mapstructure:"recommendations"`
	Metrics         MetricsConfig         `mapstructure:"metrics"`
	Budget          BudgetConfig          `mapstructure:"budget"`
	Notify          NotifyConfig          `mapstructure:"notify"`
	Serve           ServeConfig           `mapstructure:"serve"`
	Log             LogConfig             `mapstructure:"log"`
}

// ServeConfig configures the serve subcommand. AllowedHosts lists extra Host header
// names (no port) that serve answers besides localhost, 127.0.0.1 and [::1], e.g. the
// name of a reverse proxy in front of it. Env AZURECOSTMAP_ALLOWED_HOSTS,
// comma-separated.
type ServeConfig struct {
	AllowedHosts []string `mapstructure:"allowed_hosts"`
}

// NotifyConfig configures the optional outbound webhook that sync
// posts its "since last sync" summary to. An empty WebhookURL turns it off; when set it
// must be https with a host. WebhookFormat picks the body: "slack" (default) or "teams".
// Env AZURECOSTMAP_NOTIFY_WEBHOOK_URL and AZURECOSTMAP_NOTIFY_WEBHOOK_FORMAT. The URL is a
// secret (it carries the post token): it is never logged or echoed in an error.
type NotifyConfig struct {
	WebhookURL    string `mapstructure:"webhook_url"`
	WebhookFormat string `mapstructure:"webhook_format"`
}

// Webhook formats accepted in notify.webhook_format.
const (
	WebhookFormatSlack = "slack"
	WebhookFormatTeams = "teams"
)

// BudgetConfig tunes the suggested monthly budget served by /api/budget.
// HeadroomPct is added on top of the forecast (suggested = forecast × (1 +
// HeadroomPct/100)); default 10, must be ≥ 0. Env AZURECOSTMAP_BUDGET_HEADROOM_PCT.
type BudgetConfig struct {
	HeadroomPct float64 `mapstructure:"headroom_pct"`
}

// MetricsConfig configures the metrics sources. GuestEnabled and the Prometheus block
// are DORMANT: parsed but unused — no Prometheus client is
// constructed. They exist so a GuestMetrics adapter can be wired by flipping the flag
// (AZURECOSTMAP_METRICS_GUEST_ENABLED) with no schema change.
type MetricsConfig struct {
	GuestEnabled bool             `mapstructure:"guest_enabled"`
	Prometheus   PrometheusConfig `mapstructure:"prometheus"`
}

// PrometheusConfig is the (dormant) guest-metrics Prometheus endpoint. URL
// gates no disk finding: disk-retier is evaluated from Azure Monitor with a cache-aware
// rule. Env AZURECOSTMAP_METRICS_PROMETHEUS_URL.
type PrometheusConfig struct {
	URL string `mapstructure:"url"`
}

// RecommendationsConfig tunes the FinOps recommendation passes.
// OrphanMinUnattachedDays is the minimum number of days a managed disk must have
// been unattached before it is flagged as an orphan; default 7.
// OrphanMinSnapshotDays is the minimum number of days a snapshot must have existed
// before age alone flags it as an orphan (a Premium-tier snapshot is flagged
// regardless of age); default 30.
// SettleHorizonDays is the T-N settle horizon in days: cost/usage windows newer
// than this are too recent to have settled and are excluded from findings;
// default 3.
// MetricsLookbackDays is the length in days of the disk-metrics lookback window:
// the settled window right-sizing reduces percentiles over ends at
// T-SettleHorizonDays and spans MetricsLookbackDays back from there; default 14.
// RightsizeCacheIOPSThresholdPct is the stricter IOPS-consumed-P99 ceiling a
// ReadOnly-cached disk must clear before a Premium SSD v2 target is priced (v2 has no
// host caching); default 5.
type RecommendationsConfig struct {
	OrphanMinUnattachedDays        float64 `mapstructure:"orphan_min_unattached_days"`
	OrphanMinSnapshotDays          float64 `mapstructure:"orphan_min_snapshot_days"`
	SettleHorizonDays              float64 `mapstructure:"settle_horizon_days"`
	RightsizeIOPSThresholdPct      float64 `mapstructure:"rightsize_iops_threshold_pct"`
	RightsizeCacheIOPSThresholdPct float64 `mapstructure:"rightsize_cache_iops_threshold_pct"`
	MetricsLookbackDays            float64 `mapstructure:"metrics_lookback_days"`
	// ReservationLowUsePct is the utilisation percentage below which a reservation-waste
	// finding is flagged low use (equal is not low use); default 95, must be in 0..100.
	// Env AZURECOSTMAP_RECOMMENDATIONS_RESERVATION_LOW_USE_PCT.
	ReservationLowUsePct float64 `mapstructure:"reservation_low_use_pct"`
}

// ClassificationConfig points at the component-map.yaml that drives FinOps
// component classification. When ComponentMapPath is empty, sync uses
// config/component-map.yaml in the working directory if present, else the copy
// embedded in the binary. Env AZURECOSTMAP_CLASSIFICATION_COMPONENT_MAP_PATH.
type ClassificationConfig struct {
	ComponentMapPath string `mapstructure:"component_map_path"`
}

// LogConfig controls structured logging. Level is a zerolog level name (trace,
// debug, info, warn, error, fatal, panic); default info.
type LogConfig struct {
	Level string `mapstructure:"level"`
}

// Neo4jConfig holds Bolt connection parameters.
type Neo4jConfig struct {
	URI      string `mapstructure:"uri"`
	Username string `mapstructure:"username"`
	Password string `mapstructure:"password"`
}

// AzureConfig holds the service-principal identity and the inventory scope.
//
// TenantID/ClientID/CertificatePath/ClientSecret carry the SP credential; the
// certificate path is preferred (no long-lived shared secret). MgmtGroup is the
// management group the ARG inventory query is scoped to. ExpectedSubscriptions,
// when set, lists the subscription IDs the SP is expected to see; combined with
// DenySubscriptions it drives the scope-coverage check. When
// ExpectedSubscriptions is empty the check warns on nothing and only fails on a
// fully empty visible set.
type AzureConfig struct {
	TenantID              string   `mapstructure:"tenant_id"`
	ClientID              string   `mapstructure:"client_id"`
	CertificatePath       string   `mapstructure:"client_certificate_path"`
	ClientSecret          string   `mapstructure:"client_secret"`
	MgmtGroup             string   `mapstructure:"mgmt_group"`
	ExpectedSubscriptions []string `mapstructure:"expected_subscriptions"`
	DenySubscriptions     []string `mapstructure:"deny_subscriptions"`
}

// ExtractConfig controls the ARG crawl.
//
// PageSize is the ARG $top per page (capped at the ARG hard limit of 1000).
// HTTPTimeout bounds each ARM request.
type ExtractConfig struct {
	PageSize    int           `mapstructure:"page_size"`
	HTTPTimeout time.Duration `mapstructure:"http_timeout"`
}

// argMaxPageSize is the hard per-page record cap ARG enforces. Requesting more
// is silently clamped server-side, so we clamp explicitly and validate against
// it.
const argMaxPageSize = 1000

// DefaultLogLevel is the log level used when none is configured.
const DefaultLogLevel = "info"

// Load reads configuration from path (optional) and applies AZURECOSTMAP_* env
// overrides plus the standard AZURE_* / NEO4J_PASSWORD bindings. A missing
// config file is not an error — env vars alone are a valid configuration, which
// is how the binary runs from a populated .env.
func Load(path string) (*Config, error) {
	v := viper.New()
	v.SetConfigType("yaml")

	v.SetEnvPrefix("AZURECOSTMAP")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.AutomaticEnv()

	// The SP credential and Neo4j password arrive under their conventional,
	// unprefixed names (so azidentity tooling and operators share one set of
	// vars). Bind them explicitly — AutomaticEnv with the AZURECOSTMAP_ prefix
	// would otherwise miss them.
	if err := bindEnv(v, map[string]string{ // #nosec G101 -- these are env-var names to bind, not hardcoded credential values.
		"azure.tenant_id":               "AZURE_TENANT_ID",
		"azure.client_id":               "AZURE_CLIENT_ID",
		"azure.client_certificate_path": "AZURE_CLIENT_CERTIFICATE_PATH",
		"azure.client_secret":           "AZURE_CLIENT_SECRET",
		"neo4j.password":                "NEO4J_PASSWORD",
		// These ride under the AZURECOSTMAP_ prefix but with a shorter name than
		// AutomaticEnv would derive (which would expect AZURECOSTMAP_AZURE_MGMT_GROUP
		// and AZURECOSTMAP_NEO4J_URI). Bind the actual .env names explicitly.
		"azure.mgmt_group": "AZURECOSTMAP_MGMT_GROUP",
		"neo4j.uri":        "AZURECOSTMAP_NEO4J_URI",
		// Guest-metrics Prometheus endpoint (dormant; gates no finding). Bound explicitly
		// (not via a default) so the key is registered for Unmarshal — AutomaticEnv alone
		// does not bind an unregistered nested key.
		"metrics.prometheus.url": "AZURECOSTMAP_METRICS_PROMETHEUS_URL",
		// Optional sync webhook; bound explicitly for the same reason.
		"notify.webhook_url":    "AZURECOSTMAP_NOTIFY_WEBHOOK_URL",
		"notify.webhook_format": "AZURECOSTMAP_NOTIFY_WEBHOOK_FORMAT",
		// No default (unset means "working directory, then embedded"), so the key
		// must be registered here for the env override to reach Unmarshal.
		"classification.component_map_path": "AZURECOSTMAP_CLASSIFICATION_COMPONENT_MAP_PATH",
		// Shorter than the derived AZURECOSTMAP_SERVE_ALLOWED_HOSTS.
		"serve.allowed_hosts": "AZURECOSTMAP_ALLOWED_HOSTS",
		// No defaults, so registered here for the env override to reach Unmarshal.
		// List values split on commas; model.ComputeScopeCoverage trims and drops empties.
		"azure.expected_subscriptions":                       "AZURECOSTMAP_AZURE_EXPECTED_SUBSCRIPTIONS",
		"azure.deny_subscriptions":                           "AZURECOSTMAP_AZURE_DENY_SUBSCRIPTIONS",
		"recommendations.rightsize_iops_threshold_pct":       "AZURECOSTMAP_RECOMMENDATIONS_RIGHTSIZE_IOPS_THRESHOLD_PCT",
		"recommendations.rightsize_cache_iops_threshold_pct": "AZURECOSTMAP_RECOMMENDATIONS_RIGHTSIZE_CACHE_IOPS_THRESHOLD_PCT",
		"metrics.guest_enabled":                              "AZURECOSTMAP_METRICS_GUEST_ENABLED",
	}); err != nil {
		return nil, fmt.Errorf("binding environment variables: %w", err)
	}

	v.SetDefault("neo4j.uri", "bolt://localhost:7687")
	v.SetDefault("neo4j.username", "neo4j")
	v.SetDefault("extract.page_size", argMaxPageSize)
	v.SetDefault("extract.http_timeout", "60s")
	v.SetDefault("recommendations.orphan_min_unattached_days", 7)
	v.SetDefault("recommendations.orphan_min_snapshot_days", 30)
	v.SetDefault("recommendations.settle_horizon_days", 3)
	v.SetDefault("recommendations.metrics_lookback_days", 14)
	v.SetDefault("recommendations.reservation_low_use_pct", 95)
	v.SetDefault("budget.headroom_pct", 10)
	v.SetDefault("notify.webhook_format", WebhookFormatSlack)
	v.SetDefault("log.level", DefaultLogLevel)

	if path != "" {
		v.SetConfigFile(path)
		if err := v.ReadInConfig(); err != nil {
			// A missing file is tolerated (env-only config is valid); any
			// other read failure — a malformed YAML, a permissions error — is
			// fatal so the operator isn't silently running on defaults.
			if !isFileNotExist(err) {
				return nil, fmt.Errorf("reading config %s: %w", path, err)
			}
		}
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	if cfg.Extract.PageSize > argMaxPageSize {
		cfg.Extract.PageSize = argMaxPageSize
	}

	// A trailing newline from an env file would otherwise fail validation with no visible reason.
	cfg.Notify.WebhookURL = strings.TrimSpace(cfg.Notify.WebhookURL)

	// "a, b," from an env var must not yield " b" or an empty host that matches nothing.
	hosts := cfg.Serve.AllowedHosts[:0]
	for _, h := range cfg.Serve.AllowedHosts {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			hosts = append(hosts, h)
		}
	}
	cfg.Serve.AllowedHosts = hosts

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}
	return &cfg, nil
}

// bindEnv wires each viper key to a specific env var. BindEnv only errors when
// given no arguments; key and env are always non-empty here, so an error means
// a programming mistake in the static map and is surfaced as a panic during
// startup rather than silently swallowed.
func bindEnv(v *viper.Viper, m map[string]string) error {
	for key, env := range m {
		if err := v.BindEnv(key, env); err != nil {
			return fmt.Errorf("binding %s to %s: %w", key, env, err)
		}
	}
	return nil
}

// isFileNotExist reports whether err signals a missing config file. Viper
// surfaces this either as its own ConfigFileNotFoundError (search-path mode) or
// as an *os.PathError wrapping fs.ErrNotExist (explicit SetConfigFile mode);
// both are tolerated as "no file, use env + defaults".
func isFileNotExist(err error) bool {
	var notFound viper.ConfigFileNotFoundError
	if errors.As(err, &notFound) {
		return true
	}
	return errors.Is(err, fs.ErrNotExist)
}

// Validate checks every required field. Credential validation requires an
// explicit credential: a cert path or a client secret must be present (no silent
// fallback to a human's CLI login).
func (c *Config) Validate() error {
	if c.Neo4j.URI == "" {
		return errors.New("neo4j.uri is required")
	}
	if c.Neo4j.Username == "" {
		return errors.New("neo4j.username is required")
	}
	if c.Neo4j.Password == "" {
		return errors.New("neo4j.password is required (NEO4J_PASSWORD)")
	}
	if c.Azure.TenantID == "" {
		return errors.New("azure.tenant_id is required (AZURE_TENANT_ID)")
	}
	if c.Azure.ClientID == "" {
		return errors.New("azure.client_id is required (AZURE_CLIENT_ID)")
	}
	if c.Azure.CertificatePath == "" && c.Azure.ClientSecret == "" {
		return errors.New("a service-principal credential is required: set AZURE_CLIENT_CERTIFICATE_PATH (preferred) or AZURE_CLIENT_SECRET")
	}
	if c.Azure.MgmtGroup == "" {
		return errors.New("azure.mgmt_group is required (AZURECOSTMAP_MGMT_GROUP)")
	}
	if c.Extract.PageSize <= 0 {
		return errors.New("extract.page_size must be > 0")
	}
	if c.Extract.HTTPTimeout <= 0 {
		return errors.New("extract.http_timeout must be > 0")
	}
	if c.Recommendations.SettleHorizonDays <= 0 {
		return errors.New("recommendations.settle_horizon_days must be > 0")
	}
	if c.Recommendations.MetricsLookbackDays <= 0 {
		return errors.New("recommendations.metrics_lookback_days must be > 0")
	}
	// NaN < 0 is false, so non-finite values are rejected explicitly: they would make
	// every /api/budget response unencodable.
	if h := c.Budget.HeadroomPct; math.IsNaN(h) || math.IsInf(h, 0) || h < 0 {
		return errors.New("budget.headroom_pct must be a finite number >= 0")
	}
	// !(p >= 0 && p <= 100) is true for NaN; ±Inf fails the range.
	if p := c.Recommendations.ReservationLowUsePct; !(p >= 0 && p <= 100) {
		return errors.New("recommendations.reservation_low_use_pct must be a number in 0..100")
	}
	if _, err := zerolog.ParseLevel(strings.ToLower(c.Log.Level)); err != nil {
		return fmt.Errorf("log.level %q is invalid (want trace|debug|info|warn|error|fatal|panic): %w", c.Log.Level, err)
	}
	// The Host check drops the request's port, so an entry with one would never match.
	// SplitHostPort succeeds when a port is present; a bare or bracketed IPv6 literal
	// fails it and is accepted. A "/" means a scheme or path was pasted in.
	for _, h := range c.Serve.AllowedHosts {
		if _, _, err := net.SplitHostPort(h); err == nil || strings.Contains(h, "/") {
			return fmt.Errorf("serve.allowed_hosts entry %q must be a host name without port or scheme", h)
		}
	}
	return c.Notify.validate()
}

// validate checks the webhook settings. The URL is a secret, so neither it nor a
// url.Parse error (which quotes it) is put in the returned error.
func (n NotifyConfig) validate() error {
	if f := n.WebhookFormat; f != WebhookFormatSlack && f != WebhookFormatTeams {
		return fmt.Errorf("notify.webhook_format %q is invalid (want slack|teams)", f)
	}
	if n.WebhookURL == "" {
		return nil
	}
	u, err := url.Parse(n.WebhookURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return errors.New("notify.webhook_url must be an https URL with a host (value not shown: it is a secret)")
	}
	if u.User != nil {
		return errors.New("notify.webhook_url must not carry credentials (user:password@)")
	}
	return nil
}

// Level returns the parsed zerolog level. Validate guarantees Log.Level parses,
// so callers can treat a parse failure here as a fallback to the default rather
// than a fatal error.
func (c *Config) Level() zerolog.Level {
	level, err := zerolog.ParseLevel(strings.ToLower(c.Log.Level))
	if err != nil {
		return zerolog.InfoLevel
	}
	return level
}
