package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
)

type Config struct {
	Server        ServerConfig        `koanf:"server"`
	Redis         RedisConfig         `koanf:"redis"`
	SQLite        SQLiteConfig        `koanf:"sqlite"`
	Workers       WorkersConfig       `koanf:"workers"`
	Sessions      SessionsConfig      `koanf:"sessions"`
	CLI           CLIConfig           `koanf:"cli"`
	Git           GitConfig           `koanf:"git"`
	Encryption    EncryptionConfig    `koanf:"encryption"`
	Webhooks      WebhookConfig       `koanf:"webhooks"`
	RateLimit     RateLimitConfig     `koanf:"rate_limit"`
	CodeReview    CodeReviewConfig    `koanf:"code_review"`
	Tracing       TracingConfig       `koanf:"tracing"`
	Logging       LoggingConfig       `koanf:"logging"`
	Subscription  SubscriptionConfig  `koanf:"subscription"`
	Notifications NotificationsConfig `koanf:"notifications"`
}

// NotificationsConfig controls outbound chat notifications for terminal session
// events. Disabled unless at least one webhook URL is set.
type NotificationsConfig struct {
	SlackWebhookURL   string   `koanf:"slack_webhook_url"`
	DiscordWebhookURL string   `koanf:"discord_webhook_url"`
	TeamsWebhookURL   string   `koanf:"teams_webhook_url"`
	UIBaseURL         string   `koanf:"ui_base_url"` // e.g. https://cf.example.com — appended as a session link
	Events            []string `koanf:"events"`      // subset of session_completed, session_failed, pr_created, review_completed; empty = all
}

// SubscriptionConfig controls the optional tenant subscription model.
// When disabled (default), only the static operator Bearer token is accepted and
// the existing per-session API-key (BYOK) flow is unchanged. When enabled, tenant
// API tokens ("cfk_...") are also accepted and resolve to managed keys from the pool.
type SubscriptionConfig struct {
	Enabled bool `koanf:"enabled"`
}

type SQLiteConfig struct {
	Path string `koanf:"path"`
}

type ServerConfig struct {
	Port      int    `koanf:"port"`
	AuthToken string `koanf:"auth_token"`
}

type RedisConfig struct {
	URL    string `koanf:"url"`
	Prefix string `koanf:"prefix"`
}

type WorkersConfig struct {
	Concurrency int             `koanf:"concurrency"`
	QueueName   string          `koanf:"queue_name"`
	Capacity    int             `koanf:"capacity"`
	Weights     WeightsConfig   `koanf:"weights"`
	Admission   AdmissionConfig `koanf:"admission"`
}

// EffectiveCapacity is the weighted capacity budget: Capacity when set,
// otherwise one unit per worker.
func (w WorkersConfig) EffectiveCapacity() int {
	if w.Capacity > 0 {
		return w.Capacity
	}
	return w.Concurrency
}

// WeightsConfig assigns capacity units to sessions. A session costs the
// highest weight among its session type and its tools; anything unlisted
// costs 1.
type WeightsConfig struct {
	SessionTypes map[string]int `koanf:"session_types"`
	Tools        map[string]int `koanf:"tools"`
}

// AdmissionConfig holds the host-pressure thresholds checked before a worker
// takes the next session. A zero threshold is not checked.
type AdmissionConfig struct {
	Enabled              bool    `koanf:"enabled"`
	MaxLoadPerCPU        float64 `koanf:"max_load_per_cpu"`
	MinMemAvailableMB    int     `koanf:"min_mem_available_mb"`
	CheckIntervalSeconds int     `koanf:"check_interval_seconds"`
}

// TransientRetryConfig controls how sessions whose CLI gave up on a provider
// rate limit, overload or usage limit are retried. MaxAttempts 0 disables it.
type TransientRetryConfig struct {
	MaxAttempts      int  `koanf:"max_attempts"`
	BaseDelaySeconds int  `koanf:"base_delay_seconds"`
	MaxDelaySeconds  int  `koanf:"max_delay_seconds"`
	PauseSameKey     bool `koanf:"pause_same_key"`
}

type SessionsConfig struct {
	DefaultTimeout          int                  `koanf:"default_timeout"`
	MaxTimeout              int                  `koanf:"max_timeout"`
	WorkspaceTTL            int                  `koanf:"workspace_ttl"`
	WorkspaceBase           string               `koanf:"workspace_base"`
	StateTTL                int                  `koanf:"state_ttl"`
	ResultTTL               int                  `koanf:"result_ttl"`
	DiskWarningThresholdGB  int                  `koanf:"disk_warning_threshold_gb"`
	DiskCriticalThresholdGB int                  `koanf:"disk_critical_threshold_gb"`
	TransientRetry          TransientRetryConfig `koanf:"transient_retry"`
}

type CLIConfig struct {
	Default    string           `koanf:"default"`
	ClaudeCode ClaudeCodeConfig `koanf:"claude_code"`
	Codex      CodexConfig      `koanf:"codex"`
	Cursor     CursorConfig     `koanf:"cursor"`
}

type CursorConfig struct {
	Path         string   `koanf:"path"`
	DefaultModel string   `koanf:"default_model"`
	Models       []string `koanf:"models"`
}

type CodexConfig struct {
	Path         string   `koanf:"path"`
	DefaultModel string   `koanf:"default_model"`
	Models       []string `koanf:"models"`
}

type ClaudeCodeConfig struct {
	Path         string   `koanf:"path"`
	DefaultModel string   `koanf:"default_model"`
	Models       []string `koanf:"models"`
}

type GitConfig struct {
	BranchPrefix    string            `koanf:"branch_prefix"`
	CommitAuthor    string            `koanf:"commit_author"`
	CommitEmail     string            `koanf:"commit_email"`
	ProviderDomains map[string]string `koanf:"provider_domains"`
}

type EncryptionConfig struct {
	Key string `koanf:"key"`
}

type WebhookConfig struct {
	HMACSecret string        `koanf:"hmac_secret"`
	RetryCount int           `koanf:"retry_count"`
	RetryDelay time.Duration `koanf:"retry_delay"`
}

type CodeReviewConfig struct {
	ReviewDrafts    bool                 `koanf:"review_drafts"`
	DefaultCLI      string               `koanf:"default_cli"`
	DefaultKeyName  string               `koanf:"default_key_name"` // fallback key for webhook-triggered reviews
	WebhookSecrets  WebhookSecretsConfig `koanf:"webhook_secrets"`
	WebhookDedupTTL int                  `koanf:"webhook_dedup_ttl"` // dedup TTL in seconds (default: 3600)

	// AllowUntrustedAuthors lets webhook-triggered reviews run for contributors
	// outside the repository (fork PRs, and commands from non-members).
	//
	// Reviewing a PR means checking out its branch and running an AI CLI over it
	// with approvals disabled, so an untrusted author effectively chooses code
	// that executes on this server. Off by default; only enable where the
	// workspace is genuinely isolated per session.
	AllowUntrustedAuthors bool `koanf:"allow_untrusted_authors"`
}

type WebhookSecretsConfig struct {
	GitHub string `koanf:"github"`
	GitLab string `koanf:"gitlab"`
}

type RateLimitConfig struct {
	Enabled           bool `koanf:"enabled"`
	SessionsPerMinute int  `koanf:"sessions_per_minute"`
}

type TracingConfig struct {
	Enabled      bool    `koanf:"enabled"`
	Endpoint     string  `koanf:"endpoint"`
	SamplingRate float64 `koanf:"sampling_rate"`
}

type LoggingConfig struct {
	Level  string `koanf:"level"`
	Format string `koanf:"format"`
}

// Defaults returns a Config with sensible default values.
func Defaults() *Config {
	return &Config{
		Server: ServerConfig{
			Port: 8080,
		},
		Redis: RedisConfig{
			Prefix: "codeforge:",
		},
		SQLite: SQLiteConfig{
			Path: "/data/codeforge.db",
		},
		Workers: WorkersConfig{
			Concurrency: 3,
			QueueName:   "queue:sessions",
			Admission: AdmissionConfig{
				CheckIntervalSeconds: 5,
			},
		},
		Sessions: SessionsConfig{
			DefaultTimeout:          300,
			MaxTimeout:              1800,
			WorkspaceTTL:            86400,
			WorkspaceBase:           "/data/workspaces",
			StateTTL:                604800,
			ResultTTL:               604800,
			DiskWarningThresholdGB:  10,
			DiskCriticalThresholdGB: 20,
			TransientRetry: TransientRetryConfig{
				BaseDelaySeconds: 60,
				MaxDelaySeconds:  3600,
				PauseSameKey:     true,
			},
		},
		CLI: CLIConfig{
			Default: "claude-code",
			ClaudeCode: ClaudeCodeConfig{
				Path:         "claude",
				DefaultModel: "",
				Models: []string{
					"claude-sonnet-4-6-20250627",
					"claude-opus-4-6-20250625",
					"claude-sonnet-4-20250514",
					"claude-opus-4-20250514",
				},
			},
			Codex: CodexConfig{
				Path:         "codex",
				DefaultModel: "",
				Models: []string{
					"gpt-5.2", "gpt-5.1", "gpt-5", "gpt-4.1", "o3", "o4-mini",
				},
			},
			Cursor: CursorConfig{
				Path:         "cursor-agent",
				DefaultModel: "",
				Models: []string{
					"composer-2",
				},
			},
		},
		Git: GitConfig{
			BranchPrefix:    "codeforge/",
			CommitAuthor:    "CodeForge Bot",
			CommitEmail:     "codeforge@noreply",
			ProviderDomains: map[string]string{},
		},
		Webhooks: WebhookConfig{
			RetryCount: 3,
			RetryDelay: 5 * time.Second,
		},
		RateLimit: RateLimitConfig{
			Enabled:           true,
			SessionsPerMinute: 10,
		},
		CodeReview: CodeReviewConfig{
			ReviewDrafts:    false,
			DefaultCLI:      "claude-code",
			WebhookDedupTTL: 3600,
		},
		Tracing: TracingConfig{
			SamplingRate: 0.1,
		},
		Logging: LoggingConfig{
			Level:  "info",
			Format: "json",
		},
	}
}

// Load reads configuration from YAML file + environment variables.
// Loading order: defaults → YAML file → env vars (later overrides earlier).
func Load(configPath string) (*Config, error) {
	k := koanf.New(".")

	cfg := Defaults()

	// Load YAML file (optional — may not exist)
	if configPath != "" {
		if err := k.Load(file.Provider(configPath), yaml.Parser()); err != nil {
			// Only fail if the file was explicitly specified and can't be read
			return nil, fmt.Errorf("loading config file %s: %w", configPath, err)
		}
	} else {
		// Try default path, ignore if not found
		_ = k.Load(file.Provider("codeforge.yaml"), yaml.Parser())
	}

	// Load environment variables.
	// CODEFORGE_SERVER__AUTH_TOKEN → server.auth_token
	// Double underscore (__) separates nesting levels.
	// Single underscore within a level is preserved (e.g., auth_token).
	err := k.Load(env.Provider("CODEFORGE_", ".", func(s string) string {
		s = strings.TrimPrefix(s, "CODEFORGE_")
		s = strings.ToLower(s)
		// Replace __ with a placeholder, then _ within words stays,
		// then restore placeholder as "." for nesting.
		s = strings.ReplaceAll(s, "__", ".")
		return s
	}), nil)
	if err != nil {
		return nil, fmt.Errorf("loading env vars: %w", err)
	}

	if err := k.Unmarshal("", cfg); err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	if err := validate(cfg); err != nil {
		return nil, err
	}

	return cfg, nil
}

func validate(cfg *Config) error {
	if cfg.Redis.URL == "" {
		return fmt.Errorf("config: redis.url is required (set CODEFORGE_REDIS__URL)")
	}
	if cfg.Server.AuthToken == "" {
		return fmt.Errorf("config: server.auth_token is required (set CODEFORGE_SERVER__AUTH_TOKEN)")
	}
	if cfg.Encryption.Key == "" {
		return fmt.Errorf("config: encryption.key is required (set CODEFORGE_ENCRYPTION__KEY)")
	}
	return nil
}
