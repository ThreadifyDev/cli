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
  threadify-otel init       [SERVICE] [--service NAME] [--dir threadify/otel] [--file PATH] [--force]
  threadify-otel validate   [--config PATH] [--json]
  threadify-otel operations [--admin-url http://127.0.0.1:4319] [--json]
  threadify-otel status     [--admin-url http://127.0.0.1:4319] [--json]
  threadify-otel version

Config defaults to threadify-otel.toml (with optional include globs) or the
threadify/otel/ directory. --config accepts one TOML file or directory.
Credentials fall back to ~/.config/threadify/cli.yaml (from "threadify login") or
THREADIFY_API_URL + THREADIFY_API_KEY environment variables.
Send SIGHUP while running to hot-reload the TOML config(s).
`

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %s\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, _ = io.WriteString(out, usageText)
		return nil
	}

	switch args[0] {
	case "version", "--version", "-v":
		_, _ = fmt.Fprintf(out, "threadify-otel %s\n", version)
		return nil
	case "init":
		return runInit(args[1:], out)
	case "validate":
		return runValidate(args[1:], out)
	case "operations":
		return runAdminGet(args[1:], "/operations", out)
	case "status":
		return runAdminGet(args[1:], "/status", out)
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

func runInit(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var file, service, dir string
	var force bool
	fs.StringVar(&file, "file", "", "output TOML file path")
	fs.StringVar(&service, "service", "", "create a service-scoped TOML file (defaults to threadify/otel/<service>.toml)")
	fs.StringVar(&dir, "dir", config.DefaultConfigDir, "output directory for service-scoped TOML files")
	fs.BoolVar(&force, "force", false, "overwrite existing file")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("unexpected extra arguments: %s", strings.Join(fs.Args()[1:], " "))
	}
	if fs.NArg() == 1 {
		if strings.TrimSpace(service) != "" {
			return fmt.Errorf("specify service either as a positional argument or --service, not both")
		}
		service = fs.Arg(0)
	}

	service = strings.TrimSpace(service)
	var content string
	if service != "" {
		filename, err := config.ServiceFilename(service)
		if err != nil {
			return err
		}
		if file == "" {
			file = filepath.Join(dir, filename)
		}
		content = config.ServiceStarterTOML(service)
	} else {
		if file == "" {
			file = config.DefaultConfigFile
		}
		content = config.StarterTOML
	}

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
	_, _ = fmt.Fprintf(out, "Created %s\n", file)
	return nil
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
	if cfgPath == "" {
		p, found, err := config.ResolveDefaultPath()
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("no %s or %s/ found (pass --config PATH or run `threadify-otel init`)", config.DefaultConfigFile, config.DefaultConfigDir)
		}
		cfgPath = p
	}

	cfg, _, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	ticked := 0
	serviceSet := make(map[string]struct{})
	for _, r := range cfg.Rows {
		if r.Ticked {
			ticked++
		}
		serviceSet[r.Service] = struct{}{}
	}
	for svc := range cfg.Services {
		serviceSet[svc] = struct{}{}
	}
	services := make([]string, 0, len(serviceSet))
	for svc := range serviceSet {
		services = append(services, svc)
	}
	sort.Strings(services)

	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"valid":            true,
			"config":           cfgPath,
			"files":            cfg.LoadedFiles,
			"services":         services,
			"rows":             len(cfg.Rows),
			"ticked_rows":      ticked,
			"advanced_include": len(cfg.Advanced.Include),
			"advanced_exclude": len(cfg.Advanced.Exclude),
			"strip_attributes": len(cfg.StripAttributes),
		})
	}
	_, _ = fmt.Fprintf(out, "Valid (%d file(s), %d rows, %d ticked, %d service(s), %d strip_attributes)\n",
		len(cfg.LoadedFiles), len(cfg.Rows), ticked, len(services), len(cfg.StripAttributes))
	return nil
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
	endpoint := strings.TrimRight(adminURL, "/") + path
	httpClient := &http.Client{Timeout: 5 * time.Second}
	resp, err := httpClient.Get(endpoint)
	if err != nil {
		return fmt.Errorf("query %s (is threadify-otel running?): %w", endpoint, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("admin API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if asJSON || path == "/status" {
		_, _ = out.Write(body)
		if len(body) > 0 && body[len(body)-1] != '\n' {
			_, _ = io.WriteString(out, "\n")
		}
		return nil
	}

	var view policy.TeamOperationsResponse
	if err := json.Unmarshal(body, &view); err != nil {
		_, _ = out.Write(body)
		return nil
	}
	if len(view.Operations) == 0 {
		_, _ = io.WriteString(out, "No OpenTelemetry operations observed yet.\n")
		return nil
	}
	_, _ = fmt.Fprintf(out, "%-20s %-32s %-7s %-8s %s\n", "SERVICE", "OPERATION", "TICKED", "SPANS", "ATTRIBUTES")
	for _, op := range view.Operations {
		attrs := make([]string, 0, len(op.Attributes))
		for i, a := range op.Attributes {
			if i >= 5 {
				attrs = append(attrs, fmt.Sprintf("+%d more", len(op.Attributes)-5))
				break
			}
			attrs = append(attrs, a.Name)
		}
		mark := "no"
		if op.Ticked {
			mark = "yes"
		}
		_, _ = fmt.Fprintf(out, "%-20s %-32s %-7s %-8d %s\n", op.Service, op.Operation, mark, op.SpanCount, strings.Join(attrs, ", "))
	}
	return nil
}

func runStart(ctx context.Context, args []string, errOut io.Writer) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var cfgPath, grpcAddr, httpAddr, adminAddr, apiURL, apiKey string
	fs.StringVar(&cfgPath, "config", "", "TOML config file or directory")
	fs.StringVar(&grpcAddr, "grpc-addr", "", "OTLP/gRPC listen address override")
	fs.StringVar(&httpAddr, "http-addr", "", "OTLP/HTTP listen address override")
	fs.StringVar(&adminAddr, "admin-addr", "", "loopback admin API listen address override")
	fs.StringVar(&apiURL, "api-url", "", "Threadify Engine base URL override")
	fs.StringVar(&apiURL, "engine-url", "", "Threadify Engine base URL override")
	fs.StringVar(&apiKey, "key", "", "Threadify API key override")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q (pass --config PATH)", fs.Arg(0))
	}

	loadCurrent := func() (config.Config, *policy.CompiledTeamPolicy, bool, error) {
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

	cfg, compiled, loadedFromDisk, err := loadCurrent()
	if err != nil {
		return err
	}
	if !loadedFromDisk {
		_, _ = fmt.Fprintf(errOut, "No %s or %s/ found; starting with default-deny (only explicitly marked spans forwarded). Run `threadify-otel init` to create one.\n", config.DefaultConfigFile, config.DefaultConfigDir)
	}

	engineURL, resolvedKey, err := config.ResolveCredentials(cfg, apiURL, apiKey)
	if err != nil {
		return err
	}

	if grpcAddr != "" {
		cfg.Listen.GRPC = grpcAddr
	}
	if httpAddr != "" {
		cfg.Listen.HTTP = httpAddr
	}
	if adminAddr != "" {
		cfg.Listen.Admin = adminAddr
	}

	tallyStore := tally.NewStore(policy.DefaultWindowHours)
	spanMapper := mapper.New(cfg, compiled, tallyStore)
	fwd := forwarder.New(engineURL, resolvedKey)
	defer fwd.Close()

	srv := receiver.NewServer(spanMapper, tallyStore, fwd, version)

	runCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Support SIGHUP hot-reload of threadify-otel.toml and included/folder TOML files without dropping listeners.
	sighup := make(chan os.Signal, 1)
	signal.Notify(sighup, syscall.SIGHUP)
	defer signal.Stop(sighup)
	go func() {
		for {
			select {
			case <-runCtx.Done():
				return
			case <-sighup:
				newCfg, newCompiled, ok, reloadErr := loadCurrent()
				if reloadErr != nil {
					_, _ = fmt.Fprintf(errOut, "Config reload failed: %v\n", reloadErr)
					continue
				}
				spanMapper.UpdatePolicy(newCfg, newCompiled)
				if ok {
					_, _ = fmt.Fprintf(errOut, "Reloaded %d config file(s) (%d rows)\n", len(newCfg.LoadedFiles), len(newCfg.Rows))
				} else {
					_, _ = fmt.Fprintf(errOut, "Reloaded default-deny config (no config files found)\n")
				}
			}
		}
	}()

	logf := func(format string, a ...any) {
		_, _ = fmt.Fprintf(errOut, "[threadify-otel] "+format+"\n", a...)
	}
	if len(cfg.LoadedFiles) > 0 {
		logf("Loaded %d TOML config file(s) (%d rows)", len(cfg.LoadedFiles), len(cfg.Rows))
	}
	logf("Forwarding matched OTel spans to %s", engineURL)
	return srv.ListenAndServe(runCtx, cfg.Listen.GRPC, cfg.Listen.HTTP, cfg.Listen.Admin, logf)
}
