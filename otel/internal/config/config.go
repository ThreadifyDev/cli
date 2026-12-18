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

// ServiceConfig holds optional service-scoped stripping, ref, correlation, exclude, and advanced rules.
type ServiceConfig struct {
	StripAttributes     []string                `json:"strip_attributes,omitempty"`
	Refs                map[string]string       `json:"refs,omitempty"`
	ThreadKeyAttributes []string                `json:"thread_key_attributes,omitempty"`
	ThreadKeyName       string                  `json:"thread_key_name,omitempty"`
	Exclude             []string                `json:"exclude,omitempty"`
	Advanced            policy.AdvancedPatterns `json:"advanced,omitempty"`
}

// Config is the merged TOML configuration loaded by threadify-otel.
type Config struct {
	EngineURL           string                   `toml:"engine_url" json:"engine_url,omitempty"`
	APIKey              string                   `toml:"api_key" json:"-"`
	Include             []string                 `toml:"include" json:"include,omitempty"`
	Listen              ListenConfig             `toml:"listen" json:"listen,omitempty"`
	UseWorkflowRun      *bool                    `toml:"use_workflow_run_id" json:"use_workflow_run_id,omitempty"`
	ThreadKeyAttributes []string                 `toml:"thread_key_attributes" json:"thread_key_attributes,omitempty"`
	ThreadKeyName       string                   `toml:"thread_key_name" json:"thread_key_name,omitempty"`
	UseThreadKeyHeader  bool                     `toml:"use_thread_key_header" json:"use_thread_key_header,omitempty"`
	StripAttributes     []string                 `toml:"strip_attributes" json:"strip_attributes,omitempty"`
	Exclude             []string                 `toml:"exclude" json:"exclude,omitempty"`
	Refs                map[string]string        `toml:"refs" json:"refs,omitempty"`
	Rows                []policy.OperationRule   `toml:"rows" json:"rows,omitempty"`
	Advanced            policy.AdvancedPatterns  `toml:"advanced" json:"advanced,omitempty"`
	Services            map[string]ServiceConfig `toml:"-" json:"services,omitempty"`
	LoadedFiles         []string                 `toml:"-" json:"loaded_files,omitempty"`
}

type rawFile struct {
	Service             string                  `toml:"service"`
	EngineURL           string                  `toml:"engine_url"`
	APIKey              string                  `toml:"api_key"`
	Include             []string                `toml:"include"`
	Listen              ListenConfig            `toml:"listen"`
	UseWorkflowRun      *bool                   `toml:"use_workflow_run_id"`
	ThreadKeyAttributes []string                `toml:"thread_key_attributes"`
	ThreadKeyName       string                  `toml:"thread_key_name"`
	UseThreadKeyHeader  bool                    `toml:"use_thread_key_header"`
	StripAttributes     []string                `toml:"strip_attributes"`
	Exclude             []string                `toml:"exclude"`
	Refs                map[string]string       `toml:"refs"`
	Rows                []policy.OperationRule  `toml:"rows"`
	Advanced            policy.AdvancedPatterns `toml:"advanced"`
}

type cliConfigFile struct {
	EngineURL string `yaml:"engine_url"`
	APIKey    string `yaml:"api_key"`
}

// StarterTOML is written by `threadify-otel init`.
const StarterTOML = `# Threadify OpenTelemetry Bridge configuration.
# Nothing is forwarded until an operation matches a ticked [[rows]] entry or is
# explicitly marked on the span (threadify.step_name / threadify.thread_key).
#
# Credentials default to ~/.config/threadify/cli.yaml (set by "threadify login")
# or THREADIFY_API_URL + THREADIFY_API_KEY environment variables.

# engine_url = "https://threadify.example.com"

# Sidecar default: set service once here so every [[rows]] entry below inherits it
# automatically without repeating service on each row. Omit when sharing one bridge
# across multiple services via include = ["threadify/otel/*.toml"].
# service = "payments"

# Optional per-service TOML files (paths or globs relative to this file).
# Run "threadify-otel init --service payments" to scaffold a file in threadify/otel/.
include = ["threadify/otel/*.toml"]

# Optional thread correlation across all captured and unticked spans.
# First non-empty attribute wins; thread_key_name normalizes the key prefix (e.g. "order:<val>").
# thread_key_attributes = ["order.id", "app.order_id"]
# thread_key_name = "order"

# Optional opt-in correlation via the X-Threadify-Thread-Key HTTP header / gRPC metadata.
# Off by default: only enable when each OTLP export request belongs to a single run/session
# (batched exporters can mix unrelated traces in one request).
# use_thread_key_header = true

# Span attribute keys to strip locally before forwarding to Threadify Engine.
strip_attributes = [
  "http.request.header.authorization",
  "http.request.header.cookie",
  "db.statement",
]

# Operation patterns to drop locally (exact, single trailing *, or regex:<expr>).
# Overrides wildcard/regex [[rows]] and marked spans; an exact [[rows]] entry still wins.
exclude = ["GET /health*"]

[listen]
grpc = ":4317"
http = ":4318"
admin = "127.0.0.1:4319"

# Optional span attribute -> Threadify ref mappings (quote dotted keys).
# [refs]
# "customer.id" = "customer_id"

# Tip: start the bridge, send traces, then run "threadify-otel operations"
# to see observed (service, operation) names and available attribute keys.
#
# [[rows]]
# operation = "POST /refunds"
# ticked = true
# step_name = "issue_refund"
# thread_key_attribute = "order.id"
# rulebook = "refund_review"
`

// ServiceStarterTOML returns a starter per-service TOML config for service.
func ServiceStarterTOML(service string) string {
	quoted := strconv.Quote(strings.TrimSpace(service))
	return fmt.Sprintf(`# Threadify OpenTelemetry service policy for %s.
# Every [[rows]] entry in this file automatically inherits the service above.
# Optional strip_attributes, exclude, and [refs] entries in this file apply
# only to spans from this service (merged with global bridge settings).

service = %s

# Optional service-scoped thread correlation attributes (first non-empty wins).
# thread_key_attributes = ["order.id"]
# thread_key_name = "order"

# Optional service-scoped span attributes to strip locally before forwarding.
# strip_attributes = ["card.last4"]

# Optional service-scoped operation patterns to drop (exact, trailing *, or regex:<expr>).
# Overrides wildcard/regex [[rows]] for this service; an exact [[rows]] entry still wins.
# exclude = ["GET /health*"]

# Optional service-scoped span attribute -> Threadify ref mappings (quote dotted keys).
# [refs]
# "order.id" = "order_id"

# [[rows]]
# operation = "POST /example"
# ticked = true
# step_name = "example_step"
# thread_key_attribute = "order.id"
# rulebook = "my_rulebook"
`, quoted, quoted)
}

func isSafeFilenameRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("-_.", r)
}

// ServiceFilename converts a service name into a safe <name>.toml filename.
func ServiceFilename(service string) (string, error) {
	s := strings.TrimSpace(service)
	if err := validateServiceName(s); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, r := range s {
		if isSafeFilenameRune(r) {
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
	if err := m.loadPath(p, info.IsDir()); err != nil {
		return Config{}, nil, err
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
	strip          []string
	stripSet       map[string]struct{}
	refs           map[string]string
	refSrc         map[string]string
	threadKeyAttrs []string
	threadKeySet   map[string]struct{}
	threadKeyName  string
	threadKeySrc   string
	advanced       policy.AdvancedPatterns
}

type merger struct {
	cfg        Config
	rowSources map[policy.OperationKey]string
	scopes     map[string]*scopeState // "" = global, non-empty = service name
	seen       map[string]struct{}
}

func newMerger() *merger {
	return &merger{
		rowSources: make(map[policy.OperationKey]string),
		scopes:     make(map[string]*scopeState),
		seen:       make(map[string]struct{}),
	}
}

func (m *merger) loadPath(p string, isDir bool) error {
	if isDir {
		files, err := listTOMLFiles(p)
		if err != nil {
			return fmt.Errorf("scan config directory %s: %w", p, err)
		}
		for _, f := range files {
			if _, err := m.loadFile(f, false); err != nil {
				return err
			}
		}
		return nil
	}
	includes, err := m.loadFile(p, true)
	if err != nil {
		return err
	}
	for _, inc := range includes {
		if _, err := m.loadFile(inc, false); err != nil {
			return err
		}
	}
	return nil
}

func (m *merger) loadFile(filePath string, isRoot bool) ([]string, error) {
	if isYAMLPath(filePath) {
		return nil, fmt.Errorf("%s: YAML config files are not supported; convert to TOML (%s)", filePath, DefaultConfigFile)
	}
	key := canonicalPath(filePath)
	if _, dup := m.seen[key]; dup {
		return nil, nil
	}
	m.seen[key] = struct{}{}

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

func (m *merger) applyRootFields(raw rawFile, source string, isRoot bool) error {
	if isRoot {
		m.cfg.EngineURL = raw.EngineURL
		m.cfg.APIKey = raw.APIKey
		m.cfg.Include = append([]string(nil), raw.Include...)
		m.cfg.Listen = raw.Listen
		m.cfg.UseWorkflowRun = raw.UseWorkflowRun
		m.cfg.UseThreadKeyHeader = raw.UseThreadKeyHeader
		return nil
	}
	switch {
	case strings.TrimSpace(raw.EngineURL) != "":
		return fmt.Errorf("%s: engine_url can only be set in the root config file", source)
	case strings.TrimSpace(raw.APIKey) != "":
		return fmt.Errorf("%s: api_key can only be set in the root config file", source)
	case raw.Listen != (ListenConfig{}):
		return fmt.Errorf("%s: [listen] can only be set in the root config file", source)
	case raw.UseWorkflowRun != nil:
		return fmt.Errorf("%s: use_workflow_run_id can only be set in the root config file", source)
	case raw.UseThreadKeyHeader:
		return fmt.Errorf("%s: use_thread_key_header can only be set in the root config file", source)
	case len(raw.Include) > 0:
		return fmt.Errorf("%s: include can only be set in the root config file", source)
	}
	return nil
}

func resolveRowService(row *policy.OperationRule, rowNum int, fileService, source string) (string, error) {
	rowSvc := strings.TrimSpace(row.Service)
	if fileService == "" {
		if rowSvc == "" {
			return "", fmt.Errorf("%s: row %d: service is required (or set top-level service = \"...\" in this file)", source, rowNum)
		}
		return rowSvc, nil
	}
	if rowSvc == "" {
		row.Service = fileService
		return fileService, nil
	}
	if rowSvc != fileService {
		return "", fmt.Errorf("%s: row %d sets service %q, which conflicts with file-level service %q", source, rowNum, rowSvc, fileService)
	}
	return rowSvc, nil
}

func (m *merger) mergeRows(rows []policy.OperationRule, fileService, source string) error {
	for i, row := range rows {
		rowNum := i + 1
		rowSvc, err := resolveRowService(&row, rowNum, fileService, source)
		if err != nil {
			return err
		}
		op := strings.TrimSpace(row.Operation)
		if op == "" {
			return fmt.Errorf("%s: row %d: operation is required", source, rowNum)
		}
		key := policy.OperationKey{Service: rowSvc, Operation: op}
		if prev, dup := m.rowSources[key]; dup {
			if prev == source {
				return fmt.Errorf("%s: row %d: duplicate operation (%s, %s)", source, rowNum, rowSvc, op)
			}
			return fmt.Errorf("%s: row %d: duplicate operation (%s, %s) (already defined in %s)", source, rowNum, rowSvc, op, prev)
		}
		m.rowSources[key] = source
		m.cfg.Rows = append(m.cfg.Rows, row)
	}
	return nil
}

func (m *merger) merge(raw rawFile, source string, isRoot bool) error {
	if err := m.applyRootFields(raw, source, isRoot); err != nil {
		return err
	}

	fileService := strings.TrimSpace(raw.Service)
	if fileService != "" {
		if err := validateServiceName(fileService); err != nil {
			return fmt.Errorf("%s: %w", source, err)
		}
	}

	if err := m.mergeRows(raw.Rows, fileService, source); err != nil {
		return err
	}
	if err := m.mergeScope(fileService, raw, source); err != nil {
		return err
	}
	m.cfg.LoadedFiles = append(m.cfg.LoadedFiles, source)
	return nil
}

func (m *merger) ensureScope(service string) *scopeState {
	if st := m.scopes[service]; st != nil {
		return st
	}
	st := &scopeState{
		stripSet:     make(map[string]struct{}),
		refs:         make(map[string]string),
		refSrc:       make(map[string]string),
		threadKeySet: make(map[string]struct{}),
	}
	m.scopes[service] = st
	return st
}

func (st *scopeState) addStripAttributes(strip []string) {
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
}

func (st *scopeState) mergeRefs(refs map[string]string, service, source string) error {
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
	return nil
}

func (st *scopeState) addThreadKeyAttributes(attrs []string, service, source string) error {
	for _, raw := range attrs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			scopeLabel := ""
			if service != "" {
				scopeLabel = fmt.Sprintf("service %q ", service)
			}
			return fmt.Errorf("%s: %sthread_key_attributes entries must not be blank", source, scopeLabel)
		}
		if _, dup := st.threadKeySet[trimmed]; dup {
			continue
		}
		st.threadKeySet[trimmed] = struct{}{}
		st.threadKeyAttrs = append(st.threadKeyAttrs, trimmed)
	}
	return nil
}

func (st *scopeState) mergeThreadKeyName(name, service, source string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return nil
	}
	if st.threadKeyName != "" && st.threadKeyName != trimmed {
		scopeLabel := ""
		if service != "" {
			scopeLabel = fmt.Sprintf("service %q ", service)
		}
		return fmt.Errorf("%s: %sthread_key_name %q conflicts with %q in %s", source, scopeLabel, trimmed, st.threadKeyName, st.threadKeySrc)
	}
	st.threadKeyName = trimmed
	st.threadKeySrc = source
	return nil
}

func hasScopeContent(raw rawFile) bool {
	return len(raw.StripAttributes) > 0 ||
		len(raw.Exclude) > 0 ||
		len(raw.Refs) > 0 ||
		len(raw.ThreadKeyAttributes) > 0 ||
		strings.TrimSpace(raw.ThreadKeyName) != "" ||
		len(raw.Advanced.Include) > 0 ||
		len(raw.Advanced.Exclude) > 0
}

func (m *merger) mergeScope(service string, raw rawFile, source string) error {
	if !hasScopeContent(raw) {
		return nil
	}
	st := m.ensureScope(service)
	st.addStripAttributes(raw.StripAttributes)
	if err := st.mergeRefs(raw.Refs, service, source); err != nil {
		return err
	}
	if err := st.addThreadKeyAttributes(raw.ThreadKeyAttributes, service, source); err != nil {
		return err
	}
	if err := st.mergeThreadKeyName(raw.ThreadKeyName, service, source); err != nil {
		return err
	}
	st.advanced.Include = append(st.advanced.Include, raw.Advanced.Include...)
	st.advanced.Exclude = append(st.advanced.Exclude, raw.Exclude...)
	st.advanced.Exclude = append(st.advanced.Exclude, raw.Advanced.Exclude...)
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
			cfg.ThreadKeyAttributes = st.threadKeyAttrs
			cfg.ThreadKeyName = st.threadKeyName
			cfg.Exclude = st.advanced.Exclude
			cfg.Advanced = st.advanced
			continue
		}
		if cfg.Services == nil {
			cfg.Services = make(map[string]ServiceConfig)
		}
		cfg.Services[svc] = ServiceConfig{
			StripAttributes:     st.strip,
			Refs:                refs,
			ThreadKeyAttributes: st.threadKeyAttrs,
			ThreadKeyName:       st.threadKeyName,
			Exclude:             st.advanced.Exclude,
			Advanced:            st.advanced,
		}
	}
	return cfg
}

func expandIncludes(baseDir string, patterns []string) ([]string, error) {
	var out []string
	for _, raw := range patterns {
		files, err := expandIncludePattern(baseDir, raw)
		if err != nil {
			return nil, err
		}
		out = append(out, files...)
	}
	return out, nil
}

func expandIncludePattern(baseDir, raw string) ([]string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return nil, fmt.Errorf("include pattern must not be blank")
	}
	full := p
	if !filepath.IsAbs(full) {
		full = filepath.Join(baseDir, full)
	}
	if strings.ContainsAny(full, "*?[") {
		return expandGlobInclude(full, p)
	}
	return collectIncludePath(full, fmt.Sprintf("include %q", p))
}

func expandGlobInclude(full, pattern string) ([]string, error) {
	matches, err := filepath.Glob(full)
	if err != nil {
		return nil, fmt.Errorf("invalid include pattern %q: %w", pattern, err)
	}
	sort.Strings(matches)
	var out []string
	for _, match := range matches {
		files, err := collectIncludePath(match, fmt.Sprintf("stat included path %s", match))
		if err != nil {
			return nil, err
		}
		out = append(out, files...)
	}
	return out, nil
}

func collectIncludePath(path, statErrPrefix string) ([]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", statErrPrefix, err)
	}
	if info.IsDir() {
		return listTOMLFiles(path)
	}
	return []string{path}, nil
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

func validateRefs(refs map[string]string, scopePrefix string) error {
	for k, v := range refs {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return fmt.Errorf("%s[refs] entries must have non-empty attribute and ref keys", scopePrefix)
		}
	}
	return nil
}

func validateAttrToken(field, val, scopePrefix string) error {
	if val == "" {
		return nil
	}
	if !utf8.ValidString(val) || len(val) > policy.MaxAttrNameBytes || strings.IndexFunc(val, unicode.IsControl) >= 0 {
		return fmt.Errorf("%s%s %q must be valid UTF-8 and at most %d bytes without control characters", scopePrefix, field, val, policy.MaxAttrNameBytes)
	}
	return nil
}

func normalizeThreadKeyAttrs(list []string, scopePrefix string) ([]string, error) {
	if len(list) == 0 {
		return nil, nil
	}
	if len(list) > policy.MaxAttributesPerOperation {
		return nil, fmt.Errorf("%sat most %d thread_key_attributes are allowed", scopePrefix, policy.MaxAttributesPerOperation)
	}
	out := make([]string, 0, len(list))
	seen := make(map[string]struct{}, len(list))
	for _, raw := range list {
		attr := strings.TrimSpace(raw)
		if attr == "" {
			return nil, fmt.Errorf("%sthread_key_attributes entries must not be blank", scopePrefix)
		}
		if err := validateAttrToken("thread_key_attributes", attr, scopePrefix); err != nil {
			return nil, err
		}
		if _, dup := seen[attr]; dup {
			continue
		}
		seen[attr] = struct{}{}
		out = append(out, attr)
	}
	return out, nil
}

func mergeExcludePatterns(primary, secondary []string) []string {
	if len(primary) == 0 && len(secondary) == 0 {
		return nil
	}
	out := make([]string, 0, len(primary)+len(secondary))
	seen := make(map[string]struct{}, len(primary)+len(secondary))
	for _, list := range [][]string{primary, secondary} {
		for _, item := range list {
			key := strings.TrimSpace(item)
			if key != "" {
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
			}
			out = append(out, item)
		}
	}
	return out
}

func normalizeServiceConfig(svc string, sc ServiceConfig) (ServiceConfig, error) {
	prefix := fmt.Sprintf("service %q ", svc)
	if err := validateRefs(sc.Refs, prefix); err != nil {
		return ServiceConfig{}, err
	}
	tkAttrs, err := normalizeThreadKeyAttrs(sc.ThreadKeyAttributes, prefix)
	if err != nil {
		return ServiceConfig{}, err
	}
	tkName := strings.TrimSpace(sc.ThreadKeyName)
	if err := validateAttrToken("thread_key_name", tkName, prefix); err != nil {
		return ServiceConfig{}, err
	}
	svcAdv := sc.Advanced
	svcAdv.Exclude = mergeExcludePatterns(sc.Exclude, svcAdv.Exclude)
	normSvcAdv, err := policy.NormalizeAdvanced(svcAdv)
	if err != nil {
		return ServiceConfig{}, fmt.Errorf("service %q %w", svc, err)
	}
	sc.ThreadKeyAttributes = tkAttrs
	sc.ThreadKeyName = tkName
	sc.Exclude = normSvcAdv.Exclude
	sc.Advanced = normSvcAdv
	return sc, nil
}

func normalizeServices(services map[string]ServiceConfig) (map[string]ServiceConfig, error) {
	if len(services) == 0 {
		return services, nil
	}
	normServices := make(map[string]ServiceConfig, len(services))
	for rawSvc, sc := range services {
		svc := strings.TrimSpace(rawSvc)
		if err := validateServiceName(svc); err != nil {
			return nil, err
		}
		normSC, err := normalizeServiceConfig(svc, sc)
		if err != nil {
			return nil, err
		}
		normServices[svc] = normSC
	}
	return normServices, nil
}

func (c *Config) normalizeGlobalThreadKeys() error {
	tkAttrs, err := normalizeThreadKeyAttrs(c.ThreadKeyAttributes, "")
	if err != nil {
		return err
	}
	tkName := strings.TrimSpace(c.ThreadKeyName)
	if err := validateAttrToken("thread_key_name", tkName, ""); err != nil {
		return err
	}
	c.ThreadKeyAttributes = tkAttrs
	c.ThreadKeyName = tkName
	return nil
}

// Validate normalizes rows, advanced patterns, thread key settings, service overrides, and optional Engine URL.
func (c *Config) Validate() (*policy.CompiledTeamPolicy, error) {
	if strings.TrimSpace(c.EngineURL) != "" {
		normURL, err := NormalizeEngineURL(c.EngineURL)
		if err != nil {
			return nil, err
		}
		c.EngineURL = normURL
	}
	if err := validateRefs(c.Refs, ""); err != nil {
		return nil, err
	}
	if err := c.normalizeGlobalThreadKeys(); err != nil {
		return nil, err
	}
	rows, err := policy.NormalizeRows(c.Rows)
	if err != nil {
		return nil, err
	}
	mergedAdv := c.Advanced
	mergedAdv.Exclude = mergeExcludePatterns(c.Exclude, mergedAdv.Exclude)
	adv, err := policy.NormalizeAdvanced(mergedAdv)
	if err != nil {
		return nil, err
	}
	normServices, err := normalizeServices(c.Services)
	if err != nil {
		return nil, err
	}

	c.Services = normServices
	c.Rows = rows
	c.Exclude = adv.Exclude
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

// ResolvedCredentials describes the resolved Engine URL, API key, and key source.
type ResolvedCredentials struct {
	EngineURL                string
	APIKey                   string
	KeySource                string // "--key", "THREADIFY_API_KEY", "TOML config", or "cli.yaml"
	CLIConfigHasAlternateKey bool   // true when THREADIFY_API_KEY overrode a different cli.yaml key
}

// Hint returns a remediation hint when an env var shadows a saved cli.yaml login key.
func (c ResolvedCredentials) Hint() string {
	if c.CLIConfigHasAlternateKey {
		return "THREADIFY_API_KEY overrode a different saved key in ~/.config/threadify/cli.yaml; unset THREADIFY_API_KEY or pass --key"
	}
	return ""
}

// ResolveCredentials resolves the Engine URL and API key using precedence:
// CLI flags > environment variables > threadify-otel.toml > ~/.config/threadify/cli.yaml.
func ResolveCredentials(cfg Config, flagURL, flagKey string) (engineURL, apiKey string, err error) {
	res, err := ResolveCredentialsWithSource(cfg, flagURL, flagKey)
	return res.EngineURL, res.APIKey, err
}

// ResolveCredentialsWithSource resolves credentials and reports the source of the API key.
func ResolveCredentialsWithSource(cfg Config, flagURL, flagKey string) (ResolvedCredentials, error) {
	cliCfg := readCLIConfig()
	base, _ := firstNonEmpty(
		[2]string{flagURL, ""},
		[2]string{os.Getenv("THREADIFY_API_URL"), ""},
		[2]string{os.Getenv("THREADIFY_ENGINE_URL"), ""},
		[2]string{cfg.EngineURL, ""},
		[2]string{cliCfg.EngineURL, ""},
	)
	if base == "" {
		return ResolvedCredentials{}, fmt.Errorf("engine URL not set: pass --api-url, set THREADIFY_API_URL, set engine_url in TOML, or run `threadify login`")
	}
	engineURL, err := NormalizeEngineURL(base)
	if err != nil {
		return ResolvedCredentials{}, err
	}
	cliKey := matchingCLIKey(cliCfg, engineURL)
	key, source := firstNonEmpty(
		[2]string{flagKey, "--key"},
		[2]string{os.Getenv("THREADIFY_API_KEY"), "THREADIFY_API_KEY"},
		[2]string{cfg.APIKey, "TOML config"},
		[2]string{cliKey, "cli.yaml"},
	)
	if key == "" {
		return ResolvedCredentials{}, fmt.Errorf("API key not set: pass --key, set THREADIFY_API_KEY, or run `threadify login` for %s", engineURL)
	}
	return ResolvedCredentials{
		EngineURL:                engineURL,
		APIKey:                   key,
		KeySource:                source,
		CLIConfigHasAlternateKey: source == "THREADIFY_API_KEY" && cliKey != "" && cliKey != key,
	}, nil
}

func firstNonEmpty(candidates ...[2]string) (string, string) {
	for _, c := range candidates {
		if v := strings.TrimSpace(c[0]); v != "" {
			return v, c[1]
		}
	}
	return "", ""
}

func matchingCLIKey(cliCfg cliConfigFile, engineURL string) string {
	normCLI, err := NormalizeEngineURL(cliCfg.EngineURL)
	if err != nil || normCLI != engineURL {
		return ""
	}
	return strings.TrimSpace(cliCfg.APIKey)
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
