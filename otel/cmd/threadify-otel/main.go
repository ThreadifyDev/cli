package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/ThreadifyDev/cli/otel/internal/config"
	"github.com/ThreadifyDev/cli/otel/internal/forwarder"
	"github.com/ThreadifyDev/cli/otel/internal/mapper"
	"github.com/ThreadifyDev/cli/otel/internal/policy"
	"github.com/ThreadifyDev/cli/otel/internal/receiver"
	"github.com/ThreadifyDev/cli/otel/internal/tally"
)

var version = "dev"

const usageText = `threadify-otel — standalone OpenTelemetry bridge for Threadify Engine

Usage:
  threadify-otel start      [--config PATH] [--grpc-addr :4317] [--http-addr :4318] [--admin-addr 127.0.0.1:4319] [--api-url URL] [--key KEY]
  threadify-otel test       [--config PATH] [--api-url URL] [--key KEY] [--json]
  threadify-otel init       [SERVICE] [--service NAME] [--dir threadify/otel] [--file PATH] [--force]
  threadify-otel validate   [--config PATH] [--json]
  threadify-otel operations [--admin-url http://127.0.0.1:4319] [--json]
  threadify-otel status     [--admin-url http://127.0.0.1:4319] [--json]
  threadify-otel version

Config defaults to threadify-otel.toml (with optional include globs) or the
threadify/otel/ directory. --config accepts one TOML file or directory.
Credentials fall back to ~/.config/threadify/cli.yaml (from "threadify login") or
THREADIFY_API_URL + THREADIFY_API_KEY environment variables.
TOML config changes reload automatically on save (SIGHUP also triggers reload).
`

type silentError struct{ err error }

func (e silentError) Error() string { return e.err.Error() }
func (e silentError) Unwrap() error { return e.err }

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if _, silent := err.(silentError); !silent {
			fmt.Fprintf(os.Stderr, "Error: %s\n", err)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		_, _ = io.WriteString(out, usageText)
		return nil
	}

	switch args[0] {
	case "help", "-h", "--help":
		_, _ = io.WriteString(out, usageText)
		return nil
	case "version", "--version", "-v":
		_, _ = fmt.Fprintf(out, "threadify-otel %s\n", version)
		return nil
	case "init":
		return runInit(args[1:], out)
	case "validate":
		return runValidate(args[1:], out)
	case "test":
		return runTest(ctx, args[1:], out)
	case "operations", "status":
		return runAdminGet(args[1:], "/"+args[0], out)
	case "start":
		return runStart(ctx, args[1:], errOut)
	default:
		return fmt.Errorf("unknown command %q (use --help)", args[0])
	}
}

func parseInterspersed(fs *flag.FlagSet, args []string) error {
	var positional []string
	cur := args
	for {
		if err := fs.Parse(cur); err != nil {
			return err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		if len(cur) > len(rest) && cur[len(cur)-len(rest)-1] == "--" {
			positional = append(positional, rest...)
			break
		}
		positional = append(positional, rest[0])
		cur = rest[1:]
	}
	if len(positional) > 0 {
		return fs.Parse(append([]string{"--"}, positional...))
	}
	return nil
}

type initOptions struct {
	file    string
	service string
	dir     string
	force   bool
}

func parseInitOptions(args []string) (initOptions, error) {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var opts initOptions
	fs.StringVar(&opts.file, "file", "", "output TOML file path")
	fs.StringVar(&opts.service, "service", "", "create a service-scoped TOML file (defaults to threadify/otel/<service>.toml)")
	fs.StringVar(&opts.dir, "dir", config.DefaultConfigDir, "output directory for service-scoped TOML files")
	fs.BoolVar(&opts.force, "force", false, "overwrite existing file")
	if err := parseInterspersed(fs, args); err != nil {
		return initOptions{}, err
	}
	if fs.NArg() > 1 {
		return initOptions{}, fmt.Errorf("unexpected extra arguments: %s", strings.Join(fs.Args()[1:], " "))
	}
	if fs.NArg() == 1 {
		if strings.TrimSpace(opts.service) != "" {
			return initOptions{}, fmt.Errorf("specify service either as a positional argument or --service, not both")
		}
		opts.service = fs.Arg(0)
	}
	opts.service = strings.TrimSpace(opts.service)
	return opts, nil
}

func resolveInitTarget(opts initOptions) (string, string, error) {
	file := opts.file
	if opts.service != "" {
		filename, err := config.ServiceFilename(opts.service)
		if err != nil {
			return "", "", err
		}
		if file == "" {
			file = filepath.Join(opts.dir, filename)
		}
		return file, config.ServiceStarterTOML(opts.service), nil
	}
	if file == "" {
		file = config.DefaultConfigFile
	}
	return file, config.StarterTOML, nil
}

func writeInitFile(file, content string, force bool) error {
	if !force {
		if _, err := os.Stat(file); err == nil {
			return fmt.Errorf("%s already exists (pass --force to overwrite)", file)
		}
	}
	if parent := filepath.Dir(file); parent != "" && parent != "." {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return fmt.Errorf("create directory %s: %w", parent, err)
		}
	}
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", file, err)
	}
	return nil
}

func runInit(args []string, out io.Writer) error {
	opts, err := parseInitOptions(args)
	if err != nil {
		return err
	}
	file, content, err := resolveInitTarget(opts)
	if err != nil {
		return err
	}
	if err := writeInitFile(file, content, opts.force); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Created %s\n", file)
	return nil
}

func resolveRequiredConfigPath(cfgPath string) (string, error) {
	if cfgPath != "" {
		return cfgPath, nil
	}
	p, found, err := config.ResolveDefaultPath()
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("no %s or %s/ found (pass --config PATH or run `threadify-otel init`)", config.DefaultConfigFile, config.DefaultConfigDir)
	}
	return p, nil
}

type configSummary struct {
	ticked          int
	services        []string
	excludeCount    int
	advIncludeCount int
	stripCount      int
}

func summarizeConfig(cfg config.Config) configSummary {
	summary := configSummary{
		excludeCount:    len(cfg.Exclude),
		advIncludeCount: len(cfg.Advanced.Include),
		stripCount:      len(cfg.StripAttributes),
	}
	serviceSet := make(map[string]struct{})
	for _, r := range cfg.Rows {
		if r.Ticked {
			summary.ticked++
		}
		serviceSet[r.Service] = struct{}{}
	}
	for svc, sc := range cfg.Services {
		serviceSet[svc] = struct{}{}
		summary.excludeCount += len(sc.Exclude)
		summary.advIncludeCount += len(sc.Advanced.Include)
		summary.stripCount += len(sc.StripAttributes)
	}
	summary.services = make([]string, 0, len(serviceSet))
	for svc := range serviceSet {
		summary.services = append(summary.services, svc)
	}
	sort.Strings(summary.services)
	return summary
}

func runValidate(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var cfgPath string
	var asJSON bool
	fs.StringVar(&cfgPath, "config", "", "TOML config file or directory")
	fs.BoolVar(&asJSON, "json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q (pass --config PATH)", fs.Arg(0))
	}
	cfgPath, err := resolveRequiredConfigPath(cfgPath)
	if err != nil {
		return err
	}

	cfg, _, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	summary := summarizeConfig(cfg)

	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		payload := map[string]any{
			"valid":            true,
			"config":           cfgPath,
			"files":            cfg.LoadedFiles,
			"services":         summary.services,
			"rows":             len(cfg.Rows),
			"ticked_rows":      summary.ticked,
			"exclude":          summary.excludeCount,
			"advanced_include": summary.advIncludeCount,
			"advanced_exclude": summary.excludeCount,
			"strip_attributes": summary.stripCount,
		}
		if len(cfg.ThreadKeyAttributes) > 0 {
			payload["thread_key_attributes"] = cfg.ThreadKeyAttributes
		}
		if cfg.ThreadKeyName != "" {
			payload["thread_key_name"] = cfg.ThreadKeyName
		}
		if cfg.UseThreadKeyHeader {
			payload["use_thread_key_header"] = true
		}
		return enc.Encode(payload)
	}
	_, _ = fmt.Fprintf(out, "Valid (%d file(s), %d rows, %d ticked, %d exclude, %d service(s), %d strip_attributes)\n",
		len(cfg.LoadedFiles), len(cfg.Rows), summary.ticked, summary.excludeCount, len(summary.services), summary.stripCount)
	return nil
}

func fetchAdminEndpoint(adminURL, path string) ([]byte, error) {
	endpoint := strings.TrimRight(adminURL, "/") + path
	httpClient := &http.Client{Timeout: 5 * time.Second}
	resp, err := httpClient.Get(endpoint)
	if err != nil {
		return nil, fmt.Errorf("query %s (is threadify-otel running?): %w", endpoint, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("admin API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func formatAttributeSummary(attrs []policy.AttributeStat) string {
	names := make([]string, 0, len(attrs))
	for i, a := range attrs {
		if i >= 5 {
			names = append(names, fmt.Sprintf("+%d more", len(attrs)-5))
			break
		}
		names = append(names, a.Name)
	}
	return strings.Join(names, ", ")
}

func writeOperationsTable(out io.Writer, body []byte) {
	var view policy.TeamOperationsResponse
	if err := json.Unmarshal(body, &view); err != nil {
		_, _ = out.Write(body)
		return
	}
	if len(view.Operations) == 0 {
		_, _ = io.WriteString(out, "No OpenTelemetry operations observed yet.\n")
		return
	}
	_, _ = fmt.Fprintf(out, "%-20s %-32s %-7s %-8s %s\n", "SERVICE", "OPERATION", "TICKED", "SPANS", "ATTRIBUTES")
	for _, op := range view.Operations {
		mark := "no"
		if op.Ticked {
			mark = "yes"
		}
		_, _ = fmt.Fprintf(out, "%-20s %-32s %-7s %-8d %s\n", op.Service, op.Operation, mark, op.SpanCount, formatAttributeSummary(op.Attributes))
	}
}

func runAdminGet(args []string, path string, out io.Writer) error {
	fs := flag.NewFlagSet(strings.TrimPrefix(path, "/"), flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var adminURL string
	var asJSON bool
	fs.StringVar(&adminURL, "admin-url", "http://"+config.DefaultAdminAddr, "threadify-otel admin URL")
	fs.BoolVar(&asJSON, "json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	body, err := fetchAdminEndpoint(adminURL, path)
	if err != nil {
		return err
	}
	if asJSON || path == "/status" {
		_, _ = out.Write(body)
		if len(body) > 0 && body[len(body)-1] != '\n' {
			_, _ = io.WriteString(out, "\n")
		}
		return nil
	}
	writeOperationsTable(out, body)
	return nil
}

func loadOptionalConfig(cfgPath string) (config.Config, *policy.CompiledTeamPolicy, bool, error) {
	p := cfgPath
	if p == "" {
		resolved, found, err := config.ResolveDefaultPath()
		if err != nil {
			return config.Config{}, nil, false, err
		}
		if !found {
			var empty config.Config
			empty.ApplyDefaults()
			compiled, err := empty.Validate()
			return empty, compiled, false, err
		}
		p = resolved
	}
	cfg, compiled, err := config.Load(p)
	return cfg, compiled, true, err
}

func addEngineFlags(fs *flag.FlagSet, cfgPath, apiURL, apiKey *string) {
	fs.StringVar(cfgPath, "config", "", "TOML config file or directory")
	fs.StringVar(apiURL, "api-url", "", "Threadify Engine base URL override")
	fs.StringVar(apiURL, "engine-url", "", "Threadify Engine base URL override")
	fs.StringVar(apiKey, "key", "", "Threadify API key override")
}

type connectionTestResult struct {
	OK        bool   `json:"ok"`
	EngineURL string `json:"engine_url"`
	KeySource string `json:"key_source"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
	Hint      string `json:"hint,omitempty"`
}

func runTest(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var cfgPath, apiURL, apiKey string
	var asJSON bool
	addEngineFlags(fs, &cfgPath, &apiURL, &apiKey)
	fs.BoolVar(&asJSON, "json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q (pass --config PATH)", fs.Arg(0))
	}
	cfg, _, _, err := loadOptionalConfig(cfgPath)
	if err != nil {
		return err
	}
	creds, err := config.ResolveCredentialsWithSource(cfg, apiURL, apiKey)
	if err != nil {
		return err
	}

	fwd := forwarder.New(creds.EngineURL, creds.APIKey)
	defer fwd.Close()
	start := time.Now()
	connErr := fwd.Connect(ctx)
	res := connectionTestResult{
		OK:        connErr == nil,
		EngineURL: creds.EngineURL,
		KeySource: creds.KeySource,
		LatencyMS: time.Since(start).Milliseconds(),
	}
	if connErr != nil {
		res.Error = connErr.Error()
		res.Hint = creds.Hint()
	}
	return writeTestResult(res, connErr, asJSON, out)
}

func writeTestResult(res connectionTestResult, connErr error, asJSON bool, out io.Writer) error {
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		if connErr != nil {
			return silentError{err: connErr}
		}
		return nil
	}
	if connErr != nil {
		if res.Hint != "" {
			return fmt.Errorf("%w (key from %s; %s)", connErr, res.KeySource, res.Hint)
		}
		return fmt.Errorf("%w (key from %s)", connErr, res.KeySource)
	}
	_, _ = fmt.Fprintf(out, "Connected to %s (gRPC OK, key from %s, %dms)\n", res.EngineURL, res.KeySource, res.LatencyMS)
	return nil
}

const defaultConfigPollInterval = 2 * time.Second

func reloadConfig(cfgPath string, spanMapper *mapper.Mapper, errOut io.Writer) ([]string, bool) {
	newCfg, newCompiled, ok, err := loadOptionalConfig(cfgPath)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "[threadify-otel] Config reload failed (keeping previous policy): %v\n", err)
		return nil, false
	}
	spanMapper.UpdatePolicy(newCfg, newCompiled)
	if ok {
		_, _ = fmt.Fprintf(errOut, "[threadify-otel] Reloaded %d config file(s) (%d rows)\n", len(newCfg.LoadedFiles), len(newCfg.Rows))
	} else {
		_, _ = fmt.Fprintf(errOut, "[threadify-otel] Reloaded default-deny config (no config files found)\n")
	}
	return newCfg.Include, true
}

func watchConfigReload(ctx context.Context, cfgPath string, initialIncludes []string, pollInterval time.Duration, spanMapper *mapper.Mapper, errOut io.Writer) {
	sighup := make(chan os.Signal, 1)
	signal.Notify(sighup, syscall.SIGHUP)
	if pollInterval <= 0 {
		pollInterval = defaultConfigPollInterval
	}
	includes := append([]string(nil), initialIncludes...)
	lastFP := config.Fingerprint(cfgPath, includes)

	go func() {
		defer signal.Stop(sighup)
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-sighup:
				if next, ok := reloadConfig(cfgPath, spanMapper, errOut); ok {
					includes = next
					lastFP = config.Fingerprint(cfgPath, includes)
				}
			case <-ticker.C:
				fp := config.Fingerprint(cfgPath, includes)
				if fp == lastFP {
					continue
				}
				lastFP = fp
				if next, ok := reloadConfig(cfgPath, spanMapper, errOut); ok {
					includes = next
					lastFP = config.Fingerprint(cfgPath, includes)
				}
			}
		}
	}()
}

func logPreflight(ctx context.Context, fwd *forwarder.EngineForwarder, creds config.ResolvedCredentials, logf func(string, ...any)) {
	if err := fwd.Connect(ctx); err != nil {
		logf("WARNING: Engine connection check failed: %v", err)
		if hint := creds.Hint(); hint != "" {
			logf("Hint: %s", hint)
		}
		return
	}
	logf("Connected to %s (gRPC OK)", creds.EngineURL)
}

func applyListenOverrides(l *config.ListenConfig, grpcAddr, httpAddr, adminAddr string) {
	if grpcAddr != "" {
		l.GRPC = grpcAddr
	}
	if httpAddr != "" {
		l.HTTP = httpAddr
	}
	if adminAddr != "" {
		l.Admin = adminAddr
	}
}

func runStart(ctx context.Context, args []string, errOut io.Writer) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var cfgPath, grpcAddr, httpAddr, adminAddr, apiURL, apiKey string
	addEngineFlags(fs, &cfgPath, &apiURL, &apiKey)
	fs.StringVar(&grpcAddr, "grpc-addr", "", "OTLP/gRPC listen address override")
	fs.StringVar(&httpAddr, "http-addr", "", "OTLP/HTTP listen address override")
	fs.StringVar(&adminAddr, "admin-addr", "", "loopback admin API listen address override")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q (pass --config PATH)", fs.Arg(0))
	}

	cfg, compiled, loadedFromDisk, err := loadOptionalConfig(cfgPath)
	if err != nil {
		return err
	}
	if !loadedFromDisk {
		_, _ = fmt.Fprintf(errOut, "No %s or %s/ found; starting with default-deny (only explicitly marked spans forwarded). Run `threadify-otel init` to create one.\n", config.DefaultConfigFile, config.DefaultConfigDir)
	}
	creds, err := config.ResolveCredentialsWithSource(cfg, apiURL, apiKey)
	if err != nil {
		return err
	}
	applyListenOverrides(&cfg.Listen, grpcAddr, httpAddr, adminAddr)

	tallyStore := tally.NewStore(policy.DefaultWindowHours)
	spanMapper := mapper.New(cfg, compiled, tallyStore)
	fwd := forwarder.New(creds.EngineURL, creds.APIKey)
	defer fwd.Close()

	runCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	watchConfigReload(runCtx, cfgPath, cfg.Include, defaultConfigPollInterval, spanMapper, errOut)

	logf := func(format string, a ...any) {
		_, _ = fmt.Fprintf(errOut, "[threadify-otel] "+format+"\n", a...)
	}
	if len(cfg.LoadedFiles) > 0 {
		logf("Loaded %d TOML config file(s) (%d rows)", len(cfg.LoadedFiles), len(cfg.Rows))
	}
	logf("Forwarding matched OTel spans to %s (key from %s)", creds.EngineURL, creds.KeySource)
	logPreflight(runCtx, fwd, creds, logf)
	return receiver.NewServer(spanMapper, tallyStore, fwd, version).ListenAndServe(runCtx, cfg.Listen.GRPC, cfg.Listen.HTTP, cfg.Listen.Admin, logf)
}
