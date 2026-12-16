package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"github.com/ThreadifyDev/cli/otel/internal/policy"
	"gopkg.in/yaml.v3"
)

const (
	DefaultConfigFile = "threadify-otel.toml"
	DefaultConfigDir  = "threadify/otel"
	DefaultGRPCAddr   = ":4317"
	DefaultHTTPAddr   = ":4318"
	DefaultAdminAddr  = "127.0.0.1:4319"
)

// ListenConfig configures the local receiver and loopback admin endpoints.
type ListenConfig struct {
	GRPC  string `toml:"grpc" json:"grpc,omitempty"`
	HTTP  string `toml:"http" json:"http,omitempty"`
	Admin string `toml:"admin" json:"admin,omitempty"`
}

// ServiceConfig holds optional service-scoped stripping, ref, and advanced rules.
type ServiceConfig struct {
	StripAttributes []string                `json:"strip_attributes,omitempty"`
	Refs            map[string]string       `json:"refs,omitempty"`
	Advanced        policy.AdvancedPatterns `json:"advanced,omitempty"`
}

// Config is the merged TOML configuration loaded by threadify-otel.
type Config struct {
	EngineURL       string                   `toml:"engine_url" json:"engine_url,omitempty"`
	APIKey          string                   `toml:"api_key" json:"-"`
	Include         []string                 `toml:"include" json:"include,omitempty"`
	Listen          ListenConfig             `toml:"listen" json:"listen,omitempty"`
	UseWorkflowRun  *bool                    `toml:"use_workflow_run_id" json:"use_workflow_run_id,omitempty"`
	StripAttributes []string                 `toml:"strip_attributes" json:"strip_attributes,omitempty"`
	Refs            map[string]string        `toml:"refs" json:"refs,omitempty"`
	Rows            []policy.OperationRule   `toml:"rows" json:"rows,omitempty"`
	Advanced        policy.AdvancedPatterns  `toml:"advanced" json:"advanced,omitempty"`
	Services        map[string]ServiceConfig `toml:"-" json:"services,omitempty"`
	LoadedFiles     []string                 `toml:"-" json:"loaded_files,omitempty"`
}

type rawFile struct {
	Service         string                  `toml:"service"`
	EngineURL       string                  `toml:"engine_url"`
	APIKey          string                  `toml:"api_key"`
	Include         []string                `toml:"include"`
	Listen          ListenConfig            `toml:"listen"`
	UseWorkflowRun  *bool                   `toml:"use_workflow_run_id"`
	StripAttributes []string                `toml:"strip_attributes"`
	Refs            map[string]string       `toml:"refs"`
	Rows            []policy.OperationRule  `toml:"rows"`
	Advanced        policy.AdvancedPatterns `toml:"advanced"`
}

type cliConfigFile struct {
	EngineURL string `yaml:"engine_url"`
	APIKey    string `yaml:"api_key"`
}

// StarterTOML is written by `threadify-otel init`.
const StarterTOML = `# Threadify OpenTelemetry Bridge configuration.
# Nothing is forwarded until an operation is ticked below, matched by
# [advanced] include, or explicitly marked on the span (threadify.step_name /
# threadify.thread_key).
#
# Credentials default to ~/.config/threadify/cli.yaml (set by "threadify login")
# or THREADIFY_API_URL + THREADIFY_API_KEY environment variables.

# engine_url = "https://threadify.example.com"

# Optional per-service TOML files (paths or globs relative to this file).
# Run "threadify-otel init --service payments" to scaffold a file in threadify/otel/.
include = ["threadify/otel/*.toml"]

# Span attribute keys to strip locally before forwarding to Threadify Engine.
strip_attributes = [
  "http.request.header.authorization",
  "http.request.header.cookie",
  "db.statement",
]

[listen]
grpc = ":4317"
http = ":4318"
admin = "127.0.0.1:4319"

# Optional global span attribute -> Threadify ref mappings (quote dotted keys).
# [refs]
# "customer.id" = "customer_id"

# Tip: start the bridge, send traces, then run "threadify-otel operations"
# to see observed (service, operation) names and available attribute keys.
#
# [[rows]]
# service = "payments"
# operation = "POST /refunds"
# ticked = true
# step_name = "issue_refund"
# thread_key_attribute = "order.id"
# rulebook = "refund_review"

[advanced]
include = []
exclude = ["GET /health*"]
`

// ServiceStarterTOML returns a starter per-service TOML config for service.
func ServiceStarterTOML(service string) string {
	quoted := strconv.Quote(strings.TrimSpace(service))
	return fmt.Sprintf(`# Threadify OpenTelemetry service policy for %s.
# Every [[rows]] entry in this file automatically inherits the service above.
# Optional strip_attributes, [refs], and [advanced] entries in this file apply
# only to spans from this service (merged with global bridge settings).

service = %s

# Optional service-scoped span attributes to strip locally before forwarding.
# strip_attributes = ["card.last4"]

# Optional service-scoped span attribute -> Threadify ref mappings (quote dotted keys).
# [refs]
# "order.id" = "order_id"

# [[rows]]
# operation = "POST /example"
# ticked = true
# step_name = "example_step"
# thread_key_attribute = "order.id"
# rulebook = "my_rulebook"

# [advanced]
# include = []
# exclude = ["GET /health*"]
`, quoted, quoted)
}

// ServiceFilename converts a service name into a safe <name>.toml filename.
func ServiceFilename(service string) (string, error) {
	s := strings.TrimSpace(service)
	if err := validateServiceName(s); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), ".-")
	if name == "" || name == "." || name == ".." {
		return "", fmt.Errorf("service name %q cannot be converted to a valid filename", service)
	}
	return name + ".toml", nil
}

// ResolveDefaultPath checks for threadify-otel.toml first, then threadify/otel/.
func ResolveDefaultPath() (string, bool, error) {
	if info, err := os.Stat(DefaultConfigFile); err == nil && !info.IsDir() {
		return DefaultConfigFile, true, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", false, fmt.Errorf("stat %s: %w", DefaultConfigFile, err)
	}
	if info, err := os.Stat(DefaultConfigDir); err == nil && info.IsDir() {
		return DefaultConfigDir, true, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", false, fmt.Errorf("stat %s: %w", DefaultConfigDir, err)
	}
	return "", false, nil
}

// Load reads, merges, and validates a TOML config file (plus its includes) or a directory of *.toml files.
func Load(path string) (Config, *policy.CompiledTeamPolicy, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		return Config{}, nil, fmt.Errorf("config path is required")
	}
	info, err := os.Stat(p)
	if err != nil {
		return Config{}, nil, fmt.Errorf("read config %s: %w", p, err)
	}

	m := newMerger()
	seen := make(map[string]struct{})
	loadFile := func(filePath string, isRoot bool) ([]string, error) {
		if isYAMLPath(filePath) {
			return nil, fmt.Errorf("%s: YAML config files are not supported; convert to TOML (%s)", filePath, DefaultConfigFile)
		}
		key := canonicalPath(filePath)
		if _, dup := seen[key]; dup {
			return nil, nil
		}
		seen[key] = struct{}{}

		data, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read config %s: %w", filePath, err)
		}
		raw, err := decodeTOML(data, filePath)
		if err != nil {
			return nil, err
		}
		if err := m.merge(raw, filePath, isRoot); err != nil {
			return nil, err
		}
		if !isRoot || len(raw.Include) == 0 {
			return nil, nil
		}
		return expandIncludes(filepath.Dir(filePath), raw.Include)
	}

	if info.IsDir() {
		files, err := listTOMLFiles(p)
		if err != nil {
			return Config{}, nil, fmt.Errorf("scan config directory %s: %w", p, err)
		}
		for _, f := range files {
			if _, err := loadFile(f, false); err != nil {
				return Config{}, nil, err
			}
		}
	} else {
		includes, err := loadFile(p, true)
		if err != nil {
			return Config{}, nil, err
		}
		for _, inc := range includes {
			if _, err := loadFile(inc, false); err != nil {
				return Config{}, nil, err
			}
		}
	}

	cfg := m.build()
	cfg.ApplyDefaults()
	compiled, err := cfg.Validate()
	if err != nil {
		return Config{}, nil, err
	}
	return cfg, compiled, nil
}

// Parse unmarshals and validates standalone TOML config bytes (without resolving includes).
func Parse(data []byte) (Config, *policy.CompiledTeamPolicy, error) {
	raw, err := decodeTOML(data, "<memory>")
	if err != nil {
		return Config{}, nil, err
	}
	m := newMerger()
	if err := m.merge(raw, "<memory>", true); err != nil {
		return Config{}, nil, err
	}
	cfg := m.build()
	cfg.LoadedFiles = nil
	cfg.ApplyDefaults()
	compiled, err := cfg.Validate()
	if err != nil {
		return Config{}, nil, err
	}
	return cfg, compiled, nil
}

func decodeTOML(data []byte, source string) (rawFile, error) {
	var raw rawFile
	md, err := toml.Decode(string(data), &raw)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "string") && (strings.Contains(msg, "refs") || strings.Contains(msg, "map[string]interface {}") || strings.Contains(msg, "table")) {
			return rawFile{}, fmt.Errorf("parse TOML %s: %w (hint: quote dotted keys under [refs], e.g. \"customer.id\" = \"customer_id\")", source, err)
		}
		return rawFile{}, fmt.Errorf("parse TOML %s: %w", source, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		names := make([]string, 0, len(undecoded))
		for _, k := range undecoded {
			names = append(names, k.String())
		}
		sort.Strings(names)
		return rawFile{}, fmt.Errorf("parse TOML %s: unknown config key(s): %s", source, strings.Join(names, ", "))
	}
	return raw, nil
}

type scopeState struct {
	strip    []string
	stripSet map[string]struct{}
	refs     map[string]string
	refSrc   map[string]string
	advanced policy.AdvancedPatterns
}

type merger struct {
	cfg        Config
	rowSources map[policy.OperationKey]string
	scopes     map[string]*scopeState // "" = global, non-empty = service name
}

func newMerger() *merger {
	return &merger{
		rowSources: make(map[policy.OperationKey]string),
		scopes:     make(map[string]*scopeState),
	}
}

func (m *merger) merge(raw rawFile, source string, isRoot bool) error {
	if !isRoot {
		switch {
		case strings.TrimSpace(raw.EngineURL) != "":
			return fmt.Errorf("%s: engine_url can only be set in the root config file", source)
		case strings.TrimSpace(raw.APIKey) != "":
			return fmt.Errorf("%s: api_key can only be set in the root config file", source)
		case raw.Listen.GRPC != "" || raw.Listen.HTTP != "" || raw.Listen.Admin != "":
			return fmt.Errorf("%s: [listen] can only be set in the root config file", source)
		case raw.UseWorkflowRun != nil:
			return fmt.Errorf("%s: use_workflow_run_id can only be set in the root config file", source)
		case len(raw.Include) > 0:
			return fmt.Errorf("%s: include can only be set in the root config file", source)
		}
	} else {
		m.cfg.EngineURL = raw.EngineURL
		m.cfg.APIKey = raw.APIKey
		m.cfg.Include = append([]string(nil), raw.Include...)
		m.cfg.Listen = raw.Listen
		m.cfg.UseWorkflowRun = raw.UseWorkflowRun
	}

	fileService := strings.TrimSpace(raw.Service)
	if fileService != "" {
		if err := validateServiceName(fileService); err != nil {
			return fmt.Errorf("%s: %w", source, err)
		}
	}

	for i, row := range raw.Rows {
		rowSvc := strings.TrimSpace(row.Service)
		if fileService != "" {
			if rowSvc == "" {
				row.Service = fileService
				rowSvc = fileService
			} else if rowSvc != fileService {
				return fmt.Errorf("%s: row %d sets service %q, which conflicts with file-level service %q", source, i+1, rowSvc, fileService)
			}
		} else if rowSvc == "" {
			return fmt.Errorf("%s: row %d: service is required (or set top-level service = \"...\" in this file)", source, i+1)
		}
		op := strings.TrimSpace(row.Operation)
		if op == "" {
			return fmt.Errorf("%s: row %d: operation is required", source, i+1)
		}
		key := policy.OperationKey{Service: rowSvc, Operation: op}
		if prev, dup := m.rowSources[key]; dup {
			if prev == source {
				return fmt.Errorf("%s: row %d: duplicate operation (%s, %s)", source, i+1, rowSvc, op)
			}
			return fmt.Errorf("%s: row %d: duplicate operation (%s, %s) (already defined in %s)", source, i+1, rowSvc, op, prev)
		}
		m.rowSources[key] = source
		m.cfg.Rows = append(m.cfg.Rows, row)
	}

	if err := m.mergeScope(fileService, raw.StripAttributes, raw.Refs, raw.Advanced, source); err != nil {
		return err
	}
	m.cfg.LoadedFiles = append(m.cfg.LoadedFiles, source)
	return nil
}

func (m *merger) mergeScope(service string, strip []string, refs map[string]string, adv policy.AdvancedPatterns, source string) error {
	if len(strip) == 0 && len(refs) == 0 && len(adv.Include) == 0 && len(adv.Exclude) == 0 {
		return nil
	}
	st := m.scopes[service]
	if st == nil {
		st = &scopeState{
			stripSet: make(map[string]struct{}),
			refs:     make(map[string]string),
			refSrc:   make(map[string]string),
		}
		m.scopes[service] = st
	}
	for _, raw := range strip {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if _, dup := st.stripSet[lower]; dup {
			continue
		}
		st.stripSet[lower] = struct{}{}
		st.strip = append(st.strip, trimmed)
	}
	scopeLabel := ""
	if service != "" {
		scopeLabel = fmt.Sprintf("service %q ", service)
	}
	for k, v := range refs {
		attr := strings.TrimSpace(k)
		refKey := strings.TrimSpace(v)
		if attr == "" || refKey == "" {
			return fmt.Errorf("%s: %s[refs] entries must have non-empty attribute and ref keys", source, scopeLabel)
		}
		if existing, exists := st.refs[attr]; exists && existing != refKey {
			return fmt.Errorf("%s: %s[refs] key %q mapped to %q conflicts with %q in %s", source, scopeLabel, attr, refKey, existing, st.refSrc[attr])
		}
		st.refs[attr] = refKey
		st.refSrc[attr] = source
	}
	st.advanced.Include = append(st.advanced.Include, adv.Include...)
	st.advanced.Exclude = append(st.advanced.Exclude, adv.Exclude...)
	return nil
}

func (m *merger) build() Config {
	cfg := m.cfg
	for svc, st := range m.scopes {
		var refs map[string]string
		if len(st.refs) > 0 {
			refs = st.refs
		}
		if svc == "" {
			cfg.StripAttributes = st.strip
			cfg.Refs = refs
			cfg.Advanced = st.advanced
			continue
		}
		if cfg.Services == nil {
			cfg.Services = make(map[string]ServiceConfig)
		}
		cfg.Services[svc] = ServiceConfig{
			StripAttributes: st.strip,
			Refs:            refs,
			Advanced:        st.advanced,
		}
	}
	return cfg
}

func expandIncludes(baseDir string, patterns []string) ([]string, error) {
	var out []string
	for _, raw := range patterns {
		p := strings.TrimSpace(raw)
		if p == "" {
			return nil, fmt.Errorf("include pattern must not be blank")
		}
		full := p
		if !filepath.IsAbs(full) {
			full = filepath.Join(baseDir, full)
		}
		if strings.ContainsAny(full, "*?[") {
			matches, err := filepath.Glob(full)
			if err != nil {
				return nil, fmt.Errorf("invalid include pattern %q: %w", p, err)
			}
			sort.Strings(matches)
			for _, match := range matches {
				if info, err := os.Stat(match); err != nil {
					return nil, fmt.Errorf("stat included path %s: %w", match, err)
				} else if info.IsDir() {
					dirFiles, err := listTOMLFiles(match)
					if err != nil {
						return nil, err
					}
					out = append(out, dirFiles...)
				} else {
					out = append(out, match)
				}
			}
			continue
		}
		info, err := os.Stat(full)
		if err != nil {
			return nil, fmt.Errorf("include %q: %w", p, err)
		}
		if info.IsDir() {
			dirFiles, err := listTOMLFiles(full)
			if err != nil {
				return nil, err
			}
			out = append(out, dirFiles...)
		} else {
			out = append(out, full)
		}
	}
	return out, nil
}

func listTOMLFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".toml") {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(files)
	return files, nil
}

func isYAMLPath(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".yaml" || ext == ".yml"
}

func canonicalPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return filepath.Clean(abs)
}

func validateServiceName(svc string) error {
	if svc == "" {
		return fmt.Errorf("service name is required")
	}
	if !utf8.ValidString(svc) || len(svc) > policy.MaxServiceBytes || strings.IndexFunc(svc, unicode.IsControl) >= 0 {
		return fmt.Errorf("service %q must be valid UTF-8 and at most %d bytes without control characters", svc, policy.MaxServiceBytes)
	}
	return nil
}

// ServiceAdvancedMap returns the per-service advanced patterns map for policy compilation.
func (c Config) ServiceAdvancedMap() map[string]policy.AdvancedPatterns {
	if len(c.Services) == 0 {
		return nil
	}
	out := make(map[string]policy.AdvancedPatterns, len(c.Services))
	for svc, sc := range c.Services {
		if len(sc.Advanced.Include) > 0 || len(sc.Advanced.Exclude) > 0 {
			out[svc] = sc.Advanced
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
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

// UseWorkflowRunID returns true unless explicitly disabled in TOML.
func (c Config) UseWorkflowRunID() bool {
	if c.UseWorkflowRun == nil {
		return true
	}
	return *c.UseWorkflowRun
}

// Validate normalizes rows, advanced patterns, service overrides, and optional Engine URL.
func (c *Config) Validate() (*policy.CompiledTeamPolicy, error) {
	if strings.TrimSpace(c.EngineURL) != "" {
		normURL, err := NormalizeEngineURL(c.EngineURL)
		if err != nil {
			return nil, err
		}
		c.EngineURL = normURL
	}
	for k, v := range c.Refs {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("[refs] entries must have non-empty attribute and ref keys")
		}
	}
	rows, err := policy.NormalizeRows(c.Rows)
	if err != nil {
		return nil, err
	}
	adv, err := policy.NormalizeAdvanced(c.Advanced)
	if err != nil {
		return nil, err
	}
	if len(c.Services) > 0 {
		normServices := make(map[string]ServiceConfig, len(c.Services))
		for rawSvc, sc := range c.Services {
			svc := strings.TrimSpace(rawSvc)
			if err := validateServiceName(svc); err != nil {
				return nil, err
			}
			for k, v := range sc.Refs {
				if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
					return nil, fmt.Errorf("service %q [refs] entries must have non-empty attribute and ref keys", svc)
				}
			}
			normSvcAdv, err := policy.NormalizeAdvanced(sc.Advanced)
			if err != nil {
				return nil, fmt.Errorf("service %q %w", svc, err)
			}
			sc.Advanced = normSvcAdv
			normServices[svc] = sc
		}
		c.Services = normServices
	}

	c.Rows = rows
	c.Advanced = adv
	return policy.CompileTeamPolicy(policy.TeamConfig{
		Rows:            c.Rows,
		Advanced:        c.Advanced,
		ServiceAdvanced: c.ServiceAdvancedMap(),
	})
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
// CLI flags > environment variables > threadify-otel.toml > ~/.config/threadify/cli.yaml.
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
		return "", "", fmt.Errorf("engine URL not set: pass --api-url, set THREADIFY_API_URL, set engine_url in TOML, or run `threadify login`")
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
