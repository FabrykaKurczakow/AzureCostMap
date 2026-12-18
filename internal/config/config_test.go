package config

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func validConfig() *Config {
	return &Config{
		Neo4j: Neo4jConfig{URI: "bolt://localhost:7687", Username: "neo4j", Password: "pw"},
		Azure: AzureConfig{
			TenantID:        "t",
			ClientID:        "c",
			CertificatePath: "/path/cert.pem",
			MgmtGroup:       "mg",
		},
		Extract:         ExtractConfig{PageSize: 1000, HTTPTimeout: 60 * time.Second},
		Recommendations: RecommendationsConfig{SettleHorizonDays: 3, MetricsLookbackDays: 14},
		Notify:          NotifyConfig{WebhookFormat: WebhookFormatSlack},
		Log:             LogConfig{Level: "info"},
	}
}

func TestValidate_AcceptsValid(t *testing.T) {
	t.Parallel()
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestValidate_RequiresCredential(t *testing.T) {
	t.Parallel()
	c := validConfig()
	c.Azure.CertificatePath = ""
	c.Azure.ClientSecret = ""
	if err := c.Validate(); err == nil {
		t.Fatal("expected error when no SP credential is set")
	}
}

func TestValidate_AcceptsClientSecret(t *testing.T) {
	t.Parallel()
	c := validConfig()
	c.Azure.CertificatePath = ""
	c.Azure.ClientSecret = "secret"
	if err := c.Validate(); err != nil {
		t.Fatalf("client-secret credential rejected: %v", err)
	}
}

func TestValidate_RequiredFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{"missing neo4j uri", func(c *Config) { c.Neo4j.URI = "" }},
		{"missing neo4j password", func(c *Config) { c.Neo4j.Password = "" }},
		{"missing tenant id", func(c *Config) { c.Azure.TenantID = "" }},
		{"missing client id", func(c *Config) { c.Azure.ClientID = "" }},
		{"missing mgmt group", func(c *Config) { c.Azure.MgmtGroup = "" }},
		{"zero page size", func(c *Config) { c.Extract.PageSize = 0 }},
		{"zero http timeout", func(c *Config) { c.Extract.HTTPTimeout = 0 }},
		{"zero settle horizon", func(c *Config) { c.Recommendations.SettleHorizonDays = 0 }},
		{"negative settle horizon", func(c *Config) { c.Recommendations.SettleHorizonDays = -1 }},
		{"zero metrics lookback", func(c *Config) { c.Recommendations.MetricsLookbackDays = 0 }},
		{"negative metrics lookback", func(c *Config) { c.Recommendations.MetricsLookbackDays = -1 }},
		{"invalid log level", func(c *Config) { c.Log.Level = "loud" }},
		{"negative budget headroom", func(c *Config) { c.Budget.HeadroomPct = -1 }},
		{"NaN budget headroom", func(c *Config) { c.Budget.HeadroomPct = math.NaN() }},
		{"infinite budget headroom", func(c *Config) { c.Budget.HeadroomPct = math.Inf(1) }},
		{"negative reservation low-use pct", func(c *Config) { c.Recommendations.ReservationLowUsePct = -1 }},
		{"reservation low-use pct over 100", func(c *Config) { c.Recommendations.ReservationLowUsePct = 100.5 }},
		{"NaN reservation low-use pct", func(c *Config) { c.Recommendations.ReservationLowUsePct = math.NaN() }},
		{"infinite reservation low-use pct", func(c *Config) { c.Recommendations.ReservationLowUsePct = math.Inf(1) }},
		{"negative infinite reservation low-use pct", func(c *Config) { c.Recommendations.ReservationLowUsePct = math.Inf(-1) }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := validConfig()
			tt.mutate(c)
			if err := c.Validate(); err == nil {
				t.Fatalf("expected validation error for %q", tt.name)
			}
		})
	}
}

func TestLevel_ParsesConfiguredLevel(t *testing.T) {
	t.Parallel()
	c := validConfig()
	c.Log.Level = "debug"
	if got := c.Level(); got != zerolog.DebugLevel {
		t.Errorf("Level() = %v, want debug", got)
	}
}

func TestLoad_DefaultsLogLevel(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "t")
	t.Setenv("AZURE_CLIENT_ID", "c")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "mg")
	t.Setenv("NEO4J_PASSWORD", "pw")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Log.Level != DefaultLogLevel {
		t.Errorf("log level = %q, want %q", cfg.Log.Level, DefaultLogLevel)
	}
}

func TestLoad_DefaultsSettleHorizon(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "t")
	t.Setenv("AZURE_CLIENT_ID", "c")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "mg")
	t.Setenv("NEO4J_PASSWORD", "pw")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Recommendations.SettleHorizonDays != 3 {
		t.Errorf("settle horizon days = %v, want 3", cfg.Recommendations.SettleHorizonDays)
	}
}

// TestLoad_DefaultsPrometheusURL: with nothing set, the dormant guest-metrics URL is
// empty: no default, no validation error.
func TestLoad_DefaultsPrometheusURL(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "t")
	t.Setenv("AZURE_CLIENT_ID", "c")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "mg")
	t.Setenv("NEO4J_PASSWORD", "pw")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Metrics.Prometheus.URL != "" {
		t.Errorf("Metrics.Prometheus.URL = %q, want empty", cfg.Metrics.Prometheus.URL)
	}
}

// TestLoad_OverridesPrometheusURL proves AZURECOSTMAP_METRICS_PROMETHEUS_URL actually binds to
// the field (AutomaticEnv alone would not — the nested key is registered via BindEnv in Load).
func TestLoad_OverridesPrometheusURL(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "t")
	t.Setenv("AZURE_CLIENT_ID", "c")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "mg")
	t.Setenv("NEO4J_PASSWORD", "pw")
	t.Setenv("AZURECOSTMAP_METRICS_PROMETHEUS_URL", "http://prometheus:9090")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Metrics.Prometheus.URL != "http://prometheus:9090" {
		t.Errorf("Metrics.Prometheus.URL = %q, want the AZURECOSTMAP_METRICS_PROMETHEUS_URL value", cfg.Metrics.Prometheus.URL)
	}
}

// TestLoad_BudgetHeadroom: the default is 10 and AZURECOSTMAP_BUDGET_HEADROOM_PCT overrides it.
func TestLoad_BudgetHeadroom(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "t")
	t.Setenv("AZURE_CLIENT_ID", "c")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "mg")
	t.Setenv("NEO4J_PASSWORD", "pw")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Budget.HeadroomPct != 10 {
		t.Errorf("default budget headroom = %v, want 10", cfg.Budget.HeadroomPct)
	}

	t.Setenv("AZURECOSTMAP_BUDGET_HEADROOM_PCT", "15")
	if cfg, err = Load(""); err != nil {
		t.Fatalf("Load with override: %v", err)
	}
	if cfg.Budget.HeadroomPct != 15 {
		t.Errorf("budget headroom = %v, want the AZURECOSTMAP_BUDGET_HEADROOM_PCT value 15", cfg.Budget.HeadroomPct)
	}

	t.Setenv("AZURECOSTMAP_BUDGET_HEADROOM_PCT", "-1")
	if _, err := Load(""); err == nil {
		t.Error("negative budget headroom: want a validation error")
	}
}

// TestLoad_ReservationLowUsePct: the default is 95 and
// AZURECOSTMAP_RECOMMENDATIONS_RESERVATION_LOW_USE_PCT overrides it; > 100 is rejected.
func TestLoad_ReservationLowUsePct(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "t")
	t.Setenv("AZURE_CLIENT_ID", "c")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "mg")
	t.Setenv("NEO4J_PASSWORD", "pw")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Recommendations.ReservationLowUsePct != 95 {
		t.Errorf("default reservation low-use pct = %v, want 95", cfg.Recommendations.ReservationLowUsePct)
	}

	t.Setenv("AZURECOSTMAP_RECOMMENDATIONS_RESERVATION_LOW_USE_PCT", "80")
	if cfg, err = Load(""); err != nil {
		t.Fatalf("Load with override: %v", err)
	}
	if cfg.Recommendations.ReservationLowUsePct != 80 {
		t.Errorf("reservation low-use pct = %v, want the env value 80", cfg.Recommendations.ReservationLowUsePct)
	}

	t.Setenv("AZURECOSTMAP_RECOMMENDATIONS_RESERVATION_LOW_USE_PCT", "101")
	if _, err := Load(""); err == nil {
		t.Error("reservation low-use pct 101: want a validation error")
	}
}

// TestValidate_ReservationLowUsePctBounds: 0 and 100 are the inclusive bounds.
func TestValidate_ReservationLowUsePctBounds(t *testing.T) {
	t.Parallel()
	for _, p := range []float64{0, 100} {
		c := validConfig()
		c.Recommendations.ReservationLowUsePct = p
		if err := c.Validate(); err != nil {
			t.Errorf("reservation low-use pct %v rejected: %v", p, err)
		}
	}
}

func TestLoad_DefaultsMetricsLookback(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "t")
	t.Setenv("AZURE_CLIENT_ID", "c")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "mg")
	t.Setenv("NEO4J_PASSWORD", "pw")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Recommendations.MetricsLookbackDays != 14 {
		t.Errorf("metrics lookback days = %v, want 14", cfg.Recommendations.MetricsLookbackDays)
	}
}

func TestLoad_OverridesLogLevel(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "t")
	t.Setenv("AZURE_CLIENT_ID", "c")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "mg")
	t.Setenv("NEO4J_PASSWORD", "pw")
	t.Setenv("AZURECOSTMAP_LOG_LEVEL", "warn")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Log.Level != "warn" {
		t.Errorf("log level = %q, want warn", cfg.Log.Level)
	}
}

func TestLoad_EnvOnlyNoFile(t *testing.T) {
	// No t.Parallel: mutates process env.
	t.Setenv("AZURE_TENANT_ID", "tenant-123")
	t.Setenv("AZURE_CLIENT_ID", "client-123")
	t.Setenv("AZURE_CLIENT_CERTIFICATE_PATH", "/certs/azurecostmap.pem")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "root-mg")
	t.Setenv("AZURECOSTMAP_NEO4J_URI", "bolt://localhost:7688")
	t.Setenv("NEO4J_PASSWORD", "pw")

	cfg, err := Load("/nonexistent/config.yaml")
	if err != nil {
		t.Fatalf("Load with env only: %v", err)
	}
	if cfg.Azure.TenantID != "tenant-123" {
		t.Errorf("tenant id = %q", cfg.Azure.TenantID)
	}
	if cfg.Azure.CertificatePath != "/certs/azurecostmap.pem" {
		t.Errorf("cert path = %q", cfg.Azure.CertificatePath)
	}
	if cfg.Neo4j.URI != "bolt://localhost:7688" {
		t.Errorf("neo4j uri = %q", cfg.Neo4j.URI)
	}
	if cfg.Neo4j.Password != "pw" {
		t.Errorf("neo4j password not bound")
	}
	if cfg.Extract.PageSize != 1000 {
		t.Errorf("default page size = %d, want 1000", cfg.Extract.PageSize)
	}
}

// TestValidate_Notify: the webhook URL is optional, https with a host when set, and the
// format is slack or teams. A rejected URL never appears in the error (it is a secret).
func TestValidate_Notify(t *testing.T) {
	t.Parallel()
	const secret = "s3cr3t-token"
	tests := []struct {
		name    string
		url     string
		format  string
		wantErr bool
	}{
		{"off", "", WebhookFormatSlack, false},
		{"slack https", "https://hooks.slack.com/services/" + secret, WebhookFormatSlack, false},
		{"teams https", "https://prod.westeurope.logic.azure.com/workflows/x?sig=" + secret, WebhookFormatTeams, false},
		{"http rejected", "http://hooks.example.com/" + secret, WebhookFormatSlack, true},
		{"no host", "https:///" + secret, WebhookFormatSlack, true},
		{"not a url", "https://%zz/" + secret, WebhookFormatSlack, true},
		{"relative", "/hooks/" + secret, WebhookFormatSlack, true},
		{"userinfo", "https://user:" + secret + "@hooks.example.com/x", WebhookFormatSlack, true},
		{"unknown format", "", "discord", true},
		{"empty format", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := validConfig()
			c.Notify = NotifyConfig{WebhookURL: tt.url, WebhookFormat: tt.format}
			err := c.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Errorf("error %q leaks the webhook URL", err)
			}
		})
	}
}

// TestLoad_Notify: the format defaults to slack, the URL to empty, and both
// AZURECOSTMAP_NOTIFY_WEBHOOK_* variables bind.
func TestLoad_Notify(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "t")
	t.Setenv("AZURE_CLIENT_ID", "c")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "mg")
	t.Setenv("NEO4J_PASSWORD", "pw")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Notify != (NotifyConfig{WebhookFormat: WebhookFormatSlack}) {
		t.Errorf("default notify = %+v, want slack and no URL", cfg.Notify)
	}

	t.Setenv("AZURECOSTMAP_NOTIFY_WEBHOOK_URL", " https://example.com/hook\n") // trimmed on load
	t.Setenv("AZURECOSTMAP_NOTIFY_WEBHOOK_FORMAT", "teams")
	if cfg, err = Load(""); err != nil {
		t.Fatalf("Load with overrides: %v", err)
	}
	if cfg.Notify != (NotifyConfig{WebhookURL: "https://example.com/hook", WebhookFormat: WebhookFormatTeams}) {
		t.Errorf("notify = %+v, want the env values", cfg.Notify)
	}
}

func TestLoad_AllowedHosts(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "t")
	t.Setenv("AZURE_CLIENT_ID", "c")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "mg")
	t.Setenv("NEO4J_PASSWORD", "pw")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Serve.AllowedHosts) != 0 {
		t.Errorf("default allowed hosts = %q, want none", cfg.Serve.AllowedHosts)
	}

	t.Setenv("AZURECOSTMAP_ALLOWED_HOSTS", " CostMap.example ,proxy.internal,, ")
	if cfg, err = Load(""); err != nil {
		t.Fatalf("Load with allowed hosts: %v", err)
	}
	if want := []string{"costmap.example", "proxy.internal"}; !slices.Equal(cfg.Serve.AllowedHosts, want) {
		t.Errorf("allowed hosts = %q, want %q", cfg.Serve.AllowedHosts, want)
	}
}

// TestLoad_EnvOnlyKeys: keys with no default load from env (each is bound explicitly in Load).
func TestLoad_EnvOnlyKeys(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "t")
	t.Setenv("AZURE_CLIENT_ID", "c")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "mg")
	t.Setenv("NEO4J_PASSWORD", "pw")
	t.Setenv("AZURECOSTMAP_AZURE_EXPECTED_SUBSCRIPTIONS", "sub-a,sub-b")
	t.Setenv("AZURECOSTMAP_AZURE_DENY_SUBSCRIPTIONS", "sub-c")
	t.Setenv("AZURECOSTMAP_RECOMMENDATIONS_RIGHTSIZE_IOPS_THRESHOLD_PCT", "20")
	t.Setenv("AZURECOSTMAP_RECOMMENDATIONS_RIGHTSIZE_CACHE_IOPS_THRESHOLD_PCT", "4")
	t.Setenv("AZURECOSTMAP_METRICS_GUEST_ENABLED", "true")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := []string{"sub-a", "sub-b"}; !slices.Equal(cfg.Azure.ExpectedSubscriptions, want) {
		t.Errorf("expected subscriptions = %q, want %q", cfg.Azure.ExpectedSubscriptions, want)
	}
	if want := []string{"sub-c"}; !slices.Equal(cfg.Azure.DenySubscriptions, want) {
		t.Errorf("deny subscriptions = %q, want %q", cfg.Azure.DenySubscriptions, want)
	}
	if got := cfg.Recommendations.RightsizeIOPSThresholdPct; got != 20 {
		t.Errorf("rightsize IOPS threshold = %v, want 20", got)
	}
	if got := cfg.Recommendations.RightsizeCacheIOPSThresholdPct; got != 4 {
		t.Errorf("rightsize cache IOPS threshold = %v, want 4", got)
	}
	if !cfg.Metrics.GuestEnabled {
		t.Error("guest metrics not enabled by AZURECOSTMAP_METRICS_GUEST_ENABLED")
	}
}

func TestValidate_AllowedHosts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		host    string
		wantErr bool
	}{
		{"costmap.example", false},
		{"10.0.0.5", false},
		{"fd00::1", false},
		{"[fd00::1]", false},
		{"costmap.example:8443", true},
		{"10.0.0.5:80", true},
		{"[fd00::1]:8080", true},
		{"https://costmap.example", true},
		{"http://costmap.example:80", true},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			t.Parallel()
			c := validConfig()
			c.Serve.AllowedHosts = []string{tt.host}
			err := c.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate with allowed host %q: err = %v, wantErr %v", tt.host, err, tt.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), tt.host) {
				t.Errorf("error %q does not name the entry %q", err, tt.host)
			}
		})
	}
}

func TestLoad_ClampsPageSize(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "t")
	t.Setenv("AZURE_CLIENT_ID", "c")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "mg")
	t.Setenv("NEO4J_PASSWORD", "pw")
	t.Setenv("AZURECOSTMAP_EXTRACT_PAGE_SIZE", "5000")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Extract.PageSize != 1000 {
		t.Errorf("page size = %d, want clamped to 1000", cfg.Extract.PageSize)
	}
}
