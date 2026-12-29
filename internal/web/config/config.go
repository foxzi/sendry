package config

import (
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server   ServerConfig   `yaml:"server"`
	Database DatabaseConfig `yaml:"database"`
	Auth     AuthConfig     `yaml:"auth"`
	Sendry   SendryConfig   `yaml:"sendry"`
	Logging  LoggingConfig  `yaml:"logging"`
	// DNSProviders are API credentials of DNS hosting accounts. The panel
	// uses them to find out whether a domain's zone is hosted there.
	DNSProviders DNSProvidersConfig `yaml:"dns_providers"`
}

type DNSProvidersConfig struct {
	Cloudflare CloudflareDNSConfig `yaml:"cloudflare"`
	Namedot    NamedotDNSConfig    `yaml:"namedot"`
}

// CloudflareDNSConfig takes either a scoped API token (recommended; needs
// Zone:Read, plus DNS:Edit to publish records) or the legacy email + Global
// API Key pair.
type CloudflareDNSConfig struct {
	APIToken string `yaml:"api_token"`
	Email    string `yaml:"email"`
	APIKey   string `yaml:"api_key"`
}

type NamedotDNSConfig struct {
	URL   string `yaml:"url"` // REST API base URL, e.g. https://dns.example.com
	Token string `yaml:"token"`
}

type ServerConfig struct {
	ListenAddr      string    `yaml:"listen_addr"`
	PublicURL       string    `yaml:"public_url"`
	PublicUploadURL string    `yaml:"public_upload_url"`
	UploadPath      string    `yaml:"upload_path"`
	TLS             TLSConfig `yaml:"tls"`
	AllowedIPs      []string  `yaml:"allowed_ips"` // Empty = allow all
	// TrustedProxies are reverse proxy IPs/CIDRs whose X-Real-IP and
	// X-Forwarded-For headers are believed. Unset = DefaultTrustedProxies; [] = none.
	TrustedProxies []string `yaml:"trusted_proxies"`
}

// DefaultTrustedProxies is server.trusted_proxies when it is not set: a
// reverse proxy on the same host or in a private network (e.g. a docker
// bridge in front of the container).
var DefaultTrustedProxies = []string{
	"127.0.0.0/8", "::1/128",
	"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7",
}

type TLSConfig struct {
	Enabled  bool   `yaml:"enabled"`
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
}

type DatabaseConfig struct {
	Path string `yaml:"path"`
	// SendsMaxAgeDays is how long the send history (API and test emails) is
	// kept. Unset = DefaultSendsMaxAgeDays; 0 = forever.
	SendsMaxAgeDays *int `yaml:"sends_max_age_days"`
}

// DefaultSendsMaxAgeDays is database.sends_max_age_days when it is not set
const DefaultSendsMaxAgeDays = 365

type AuthConfig struct {
	LocalEnabled  bool          `yaml:"local_enabled"`
	SessionSecret string        `yaml:"session_secret"`
	SessionTTL    time.Duration `yaml:"session_ttl"`
	OIDC          OIDCConfig    `yaml:"oidc"`

	EncryptionKey string `yaml:"encryption_key"`
}

type OIDCConfig struct {
	Enabled       bool     `yaml:"enabled"`
	Provider      string   `yaml:"provider"`
	ClientID      string   `yaml:"client_id"`
	ClientSecret  string   `yaml:"client_secret"`
	IssuerURL     string   `yaml:"issuer_url"`
	RedirectURL   string   `yaml:"redirect_url"`
	Scopes        []string `yaml:"scopes"`
	AllowedGroups []string `yaml:"allowed_groups"`
}

type SendryConfig struct {
	Servers   []SendryServer  `yaml:"servers"`
	MultiSend MultiSendConfig `yaml:"multi_send"`
}

type SendryServer struct {
	Name    string `yaml:"name"`
	BaseURL string `yaml:"base_url"`
	APIKey  string `yaml:"api_key"`
	Env     string `yaml:"env"`
}

// Multi-send strategies (sendry.multi_send.strategy)
const (
	StrategyRoundRobin   = "round_robin"
	StrategyWeighted     = "weighted"
	StrategyFirstHealthy = "first_healthy"
	// StrategyWeightedRoundRobin is a deprecated alias of StrategyWeighted
	// (the name older docs used).
	StrategyWeightedRoundRobin = "weighted_round_robin"
	// StrategyDomainAffinity is accepted but not implemented yet: it falls
	// back to round_robin.
	StrategyDomainAffinity = "domain_affinity"
)

type MultiSendConfig struct {
	Strategy       string            `yaml:"strategy"`
	Weights        map[string]int    `yaml:"weights"`
	DomainAffinity map[string]string `yaml:"domain_affinity"`
	Failover       FailoverConfig    `yaml:"failover"`
}

type FailoverConfig struct {
	Enabled    bool `yaml:"enabled"`
	MaxRetries int  `yaml:"max_retries"`
}

type LoggingConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	cfg := &Config{}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}

	setDefaults(cfg)
	applyDNSProviderEnv(&cfg.DNSProviders)

	if err := validate(cfg); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}

	return cfg, nil
}

func setDefaults(cfg *Config) {
	if cfg.Server.ListenAddr == "" {
		cfg.Server.ListenAddr = ":8088"
	}
	if cfg.Database.Path == "" {
		cfg.Database.Path = "/var/lib/sendry-web/app.db"
	}
	if cfg.Database.SendsMaxAgeDays == nil {
		days := DefaultSendsMaxAgeDays
		cfg.Database.SendsMaxAgeDays = &days
	}
	if cfg.Server.UploadPath == "" {
		cfg.Server.UploadPath = "/var/lib/sendry-web/uploads"
	}
	if cfg.Auth.SessionTTL == 0 {
		cfg.Auth.SessionTTL = 24 * time.Hour
	}
	if cfg.Logging.Level == "" {
		cfg.Logging.Level = "info"
	}
	if cfg.Logging.Format == "" {
		cfg.Logging.Format = "json"
	}
	if len(cfg.Auth.OIDC.Scopes) == 0 {
		cfg.Auth.OIDC.Scopes = []string{"openid", "profile", "email"}
	}
	if cfg.Sendry.MultiSend.Strategy == "" {
		cfg.Sendry.MultiSend.Strategy = StrategyRoundRobin
	}
	if cfg.Server.TrustedProxies == nil {
		cfg.Server.TrustedProxies = DefaultTrustedProxies
	}
}

// applyDNSProviderEnv fills DNS provider credentials missing from the file
// from the same environment variables the dns-sync command reads.
func applyDNSProviderEnv(c *DNSProvidersConfig) {
	fill := func(dst *string, env string) {
		if strings.TrimSpace(*dst) == "" {
			*dst = strings.TrimSpace(os.Getenv(env))
		}
	}
	cf := &c.Cloudflare
	if cf.APIToken == "" && cf.APIKey == "" {
		fill(&cf.APIToken, "CLOUDFLARE_API_TOKEN")
		fill(&cf.Email, "CLOUDFLARE_API_EMAIL")
		fill(&cf.APIKey, "CLOUDFLARE_API_KEY")
	}
	fill(&c.Namedot.URL, "NAMEDOT_API_URL")
	fill(&c.Namedot.Token, "NAMEDOT_API_TOKEN")
}

func validate(cfg *Config) error {
	if cfg.Auth.SessionSecret == "" {
		return fmt.Errorf("auth.session_secret is required")
	}
	if len(cfg.Auth.SessionSecret) < 32 {
		return fmt.Errorf("auth.session_secret must be at least 32 characters")
	}
	for _, p := range cfg.Server.TrustedProxies {
		if net.ParseIP(p) == nil {
			if _, _, err := net.ParseCIDR(p); err != nil {
				return fmt.Errorf("server.trusted_proxies: invalid IP or CIDR %q", p)
			}
		}
	}
	if d := cfg.Database.SendsMaxAgeDays; d != nil && *d < 0 {
		return fmt.Errorf("database.sends_max_age_days must not be negative")
	}
	switch cfg.Sendry.MultiSend.Strategy {
	case StrategyRoundRobin, StrategyWeighted, StrategyFirstHealthy, StrategyWeightedRoundRobin, StrategyDomainAffinity:
	default:
		return fmt.Errorf("sendry.multi_send.strategy: unknown strategy %q (allowed: round_robin, weighted, first_healthy)", cfg.Sendry.MultiSend.Strategy)
	}
	if !cfg.Auth.LocalEnabled && !cfg.Auth.OIDC.Enabled {
		return fmt.Errorf("at least one auth method must be enabled (local or OIDC)")
	}
	if cfg.Auth.OIDC.Enabled {
		if cfg.Auth.OIDC.ClientID == "" {
			return fmt.Errorf("auth.oidc.client_id is required when OIDC is enabled")
		}
		if cfg.Auth.OIDC.ClientSecret == "" {
			return fmt.Errorf("auth.oidc.client_secret is required when OIDC is enabled")
		}
		if cfg.Auth.OIDC.IssuerURL == "" {
			return fmt.Errorf("auth.oidc.issuer_url is required when OIDC is enabled")
		}
	}
	return nil
}
