package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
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
  threadify-otel start      [--config threadify-otel.yaml] [--grpc-addr :4317] [--http-addr :4318] [--admin-addr 127.0.0.1:4319] [--api-url URL] [--key KEY]
  threadify-otel init       [--file threadify-otel.yaml] [--force]
  threadify-otel validate   [--config threadify-otel.yaml] [--json]
  threadify-otel operations [--admin-url http://127.0.0.1:4319] [--json]
  threadify-otel status     [--admin-url http://127.0.0.1:4319] [--json]
  threadify-otel version

Credentials fall back to ~/.config/threadify/cli.yaml (from "threadify login") or
THREADIFY_API_URL + THREADIFY_API_KEY environment variables.
Send SIGHUP while running to hot-reload the YAML config.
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

func runInit(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var file string
	var force bool
	fs.StringVar(&file, "file", config.DefaultConfigFile, "output YAML file path")
	fs.BoolVar(&force, "force", false, "overwrite existing file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !force {
		if _, err := os.Stat(file); err == nil {
			return fmt.Errorf("%s already exists (pass --force to overwrite)", file)
		}
	}
	if err := os.WriteFile(file, []byte(config.StarterYAML), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", file, err)
	}
	_, _ = fmt.Fprintf(out, "Created %s\n", file)
	return nil
}

func runValidate(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var cfgFile string
	var asJSON bool
	fs.StringVar(&cfgFile, "config", config.DefaultConfigFile, "YAML config path")
	fs.BoolVar(&asJSON, "json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, _, err := config.Load(cfgFile)
	if err != nil {
		return err
	}
	ticked := 0
	for _, r := range cfg.Rows {
		if r.Ticked {
			ticked++
		}
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"valid":             true,
			"config":            cfgFile,
			"rows":              len(cfg.Rows),
			"ticked_rows":       ticked,
			"advanced_include":  len(cfg.Advanced.Include),
			"advanced_exclude":  len(cfg.Advanced.Exclude),
			"strip_attributes":  len(cfg.StripAttributes),
		})
	}
	_, _ = fmt.Fprintf(out, "Valid %s (%d rows, %d ticked, %d strip_attributes)\n", cfgFile, len(cfg.Rows), ticked, len(cfg.StripAttributes))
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
	var cfgFile, grpcAddr, httpAddr, adminAddr, apiURL, apiKey string
	fs.StringVar(&cfgFile, "config", config.DefaultConfigFile, "YAML config file")
	fs.StringVar(&grpcAddr, "grpc-addr", "", "OTLP/gRPC listen address override")
	fs.StringVar(&httpAddr, "http-addr", "", "OTLP/HTTP listen address override")
	fs.StringVar(&adminAddr, "admin-addr", "", "loopback admin API listen address override")
	fs.StringVar(&apiURL, "api-url", "", "Threadify Engine base URL override")
	fs.StringVar(&apiURL, "engine-url", "", "Threadify Engine base URL override")
	fs.StringVar(&apiKey, "key", "", "Threadify API key override")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var (
		cfg      config.Config
		compiled *policy.CompiledTeamPolicy
		err      error
	)
	if _, statErr := os.Stat(cfgFile); errors.Is(statErr, os.ErrNotExist) && cfgFile == config.DefaultConfigFile {
		cfg.ApplyDefaults()
		compiled, err = cfg.Validate()
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(errOut, "No %s found; starting with default-deny (only explicitly marked spans forwarded). Run `threadify otel init` to create one.\n", cfgFile)
	} else {
		cfg, compiled, err = config.Load(cfgFile)
		if err != nil {
			return err
		}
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

	// Support SIGHUP hot-reload of threadify-otel.yaml without dropping listeners.
	sighup := make(chan os.Signal, 1)
	signal.Notify(sighup, syscall.SIGHUP)
	defer signal.Stop(sighup)
	go func() {
		for {
			select {
			case <-runCtx.Done():
				return
			case <-sighup:
				newCfg, newCompiled, reloadErr := config.Load(cfgFile)
				if reloadErr != nil {
					_, _ = fmt.Fprintf(errOut, "Config reload failed (%s): %v\n", cfgFile, reloadErr)
					continue
				}
				spanMapper.UpdatePolicy(newCfg, newCompiled)
				_, _ = fmt.Fprintf(errOut, "Reloaded %s (%d rows)\n", cfgFile, len(newCfg.Rows))
			}
		}
	}()

	logf := func(format string, a ...any) {
		_, _ = fmt.Fprintf(errOut, "[threadify-otel] "+format+"\n", a...)
	}
	logf("Forwarding matched OTel spans to %s", engineURL)
	return srv.ListenAndServe(runCtx, cfg.Listen.GRPC, cfg.Listen.HTTP, cfg.Listen.Admin, logf)
}
