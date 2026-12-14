package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/ThreadifyDev/cli/otel/internal/policy"
	"gopkg.in/yaml.v3"
)

const (
	DefaultConfigFile = "threadify-otel.yaml"
	DefaultGRPCAddr   = ":4317"
	DefaultHTTPAddr   = ":4318"
	DefaultAdminAddr  = "127.0.0.1:4319"
)

// ListenConfig configures the local receiver and loopback admin endpoints.
type ListenConfig struct {
	GRPC  string `yaml:"grpc,omitempty" json:"grpc,omitempty"`
	HTTP  string `yaml:"http,omitempty" json:"http,omitempty"`
	Admin string `yaml:"admin,omitempty" json:"admin,omitempty"`
}

// Config is the YAML configuration loaded by threadify-otel.
type Config struct {
	EngineURL       string                  `yaml:"engine_url,omitempty" json:"engine_url,omitempty"`
	APIKey          string                  `yaml:"api_key,omitempty" json:"-"`
	Listen          ListenConfig            `yaml:"listen,omitempty" json:"listen,omitempty"`
	UseWorkflowRun  *bool                   `yaml:"use_workflow_run_id,omitempty" json:"use_workflow_run_id,omitempty"`
	StripAttributes []string                `yaml:"strip_attributes,omitempty" json:"strip_attributes,omitempty"`
	Refs            map[string]string       `yaml:"refs,omitempty" json:"refs,omitempty"`
	Rows            []policy.OperationRule  `yaml:"rows,omitempty" json:"rows,omitempty"`
	Advanced        policy.AdvancedPatterns `yaml:"advanced,omitempty" json:"advanced,omitempty"`
}

type cliConfigFile struct {
	EngineURL string `yaml:"engine_url"`
	APIKey    string `yaml:"api_key"`
}

// StarterYAML is written by `threadify-otel init` and `threadify otel init`.
const StarterYAML = `# Threadify OpenTelemetry Bridge configuration.
# Nothing is forwarded until an operation is ticked below, matched by
# advanced.include, or explicitly marked on the span (threadify.step_name /
# threadify.thread_key).
#
# Credentials default to ~/.config/threadify/cli.yaml (set by "threadify login")
# or THREADIFY_API_URL + THREADIFY_API_KEY environment variables.

# engine_url: https://threadify.example.com

listen:
  grpc: ":4317"
  http: ":4318"
  admin: "127.0.0.1:4319"

# Span attribute keys to strip locally before forwarding to Threadify Engine.
strip_attributes:
  - http.request.header.authorization
  - http.request.header.cookie
  - db.statement

# Optional global span attribute -> Threadify ref mappings (span_attr: ref_key).
# refs:
#   customer.id: customer_id

# Tip: start the bridge, send traces, then run "threadify otel operations"
# to see observed (service, operation) names and available attribute keys.
rows: []
#  - service: payments
#    operation: POST /refunds
#    ticked: true
#    step_name: issue_refund
#    thread_key_attribute: order.id
#    rulebook: refund_review

advanced:
  include: []
  exclude:
    - "GET /health*"
`

// Load reads and validates a threadify-otel YAML config file.
func Load(path string) (Config, *policy.CompiledTeamPolicy, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, nil, fmt.Errorf("read config %s: %w", path, err)
	}
	return Parse(data)
}

// Parse unmarshals and validates YAML config bytes.
func Parse(data []byte) (Config, *policy.CompiledTeamPolicy, error) {
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return Config{}, nil, fmt.Errorf("parse YAML config: %w", err)
	}
	cfg.ApplyDefaults()
	compiled, err := cfg.Validate()
	if err != nil {
		return Config{}, nil, err
	}
	return cfg, compiled, nil
}

// ApplyDefaults fills empty listen addresses with standard OTLP defaults.
func (c *Config) ApplyDefaults() {
	if c.Listen.GRPC == "" && c.Listen.HTTP == "" {
		c.Listen.GRPC = DefaultGRPCAddr
		c.Listen.HTTP = DefaultHTTPAddr
	}
	if c.Listen.Admin == "" {
		c.Listen.Admin = DefaultAdminAddr
	}
}

// UseWorkflowRunID returns true unless explicitly disabled in YAML.
func (c Config) UseWorkflowRunID() bool {
	if c.UseWorkflowRun == nil {
		return true
	}
	return *c.UseWorkflowRun
}

// Validate normalizes rows, advanced patterns, and optional Engine URL.
func (c *Config) Validate() (*policy.CompiledTeamPolicy, error) {
	if strings.TrimSpace(c.EngineURL) != "" {
		normURL, err := NormalizeEngineURL(c.EngineURL)
		if err != nil {
			return nil, err
		}
		c.EngineURL = normURL
	}
	rows, err := policy.NormalizeRows(c.Rows)
	if err != nil {
		return nil, err
	}
	adv, err := policy.NormalizeAdvanced(c.Advanced)
	if err != nil {
		return nil, err
	}
	c.Rows = rows
	c.Advanced = adv
	compiled, err := policy.CompileTeamPolicy(policy.TeamConfig{
		Rows:     c.Rows,
		Advanced: c.Advanced,
	})
	if err != nil {
		return nil, err
	}
	return compiled, nil
}

// NormalizeEngineURL validates and strips trailing slashes from an Engine HTTP(S) base URL.
func NormalizeEngineURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("engine_url must be an HTTP(S) base URL without credentials, query, or fragment")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// ResolveCredentials resolves the Engine URL and API key using precedence:
// CLI flags > environment variables > threadify-otel.yaml > ~/.config/threadify/cli.yaml.
func ResolveCredentials(cfg Config, flagURL, flagKey string) (engineURL, apiKey string, err error) {
	cliCfg := readCLIConfig()

	base := cliCfg.EngineURL
	if cfg.EngineURL != "" {
		base = cfg.EngineURL
	}
	if env := os.Getenv("THREADIFY_ENGINE_URL"); env != "" {
		base = env
	}
	if env := os.Getenv("THREADIFY_API_URL"); env != "" {
		base = env
	}
	if flagURL != "" {
		base = flagURL
	}
	if strings.TrimSpace(base) == "" {
		return "", "", fmt.Errorf("engine URL not set: pass --api-url, set THREADIFY_API_URL, set engine_url in YAML, or run `threadify login`")
	}
	engineURL, err = NormalizeEngineURL(base)
	if err != nil {
		return "", "", err
	}

	key := flagKey
	if key == "" {
		key = os.Getenv("THREADIFY_API_KEY")
	}
	if key == "" {
		key = strings.TrimSpace(cfg.APIKey)
	}
	if key == "" && cliCfg.EngineURL != "" {
		if normCLI, nErr := NormalizeEngineURL(cliCfg.EngineURL); nErr == nil && normCLI == engineURL {
			key = strings.TrimSpace(cliCfg.APIKey)
		}
	}
	if key == "" {
		return "", "", fmt.Errorf("API key not set: pass --key, set THREADIFY_API_KEY, or run `threadify login` for %s", engineURL)
	}
	return engineURL, key, nil
}

func readCLIConfig() cliConfigFile {
	path := os.Getenv("THREADIFY_CLI_CONFIG")
	if path == "" {
		dir := os.Getenv("XDG_CONFIG_HOME")
		if dir == "" {
			home, _ := os.UserHomeDir()
			dir = filepath.Join(home, ".config")
		}
		path = filepath.Join(dir, "threadify", "cli.yaml")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cliConfigFile{}
	}
	var cfg cliConfigFile
	_ = yaml.Unmarshal(data, &cfg)
	return cfg
}
