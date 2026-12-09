package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const otelHelp = `Threadify OpenTelemetry bridge add-on (threadify-otel)

  threadify otel install [--version VERSION] [--bin-dir DIR]
  threadify otel init [--file threadify-otel.yaml] [--force]
  threadify otel validate [--config threadify-otel.yaml] [--json]
  threadify otel start [--config threadify-otel.yaml] [--grpc-addr :4317] [--http-addr :4318] [--admin-addr 127.0.0.1:4319] [--api-url URL] [--key KEY]
  threadify otel operations [--admin-url http://127.0.0.1:4319] [--json]
  threadify otel status [--admin-url http://127.0.0.1:4319] [--json]

threadify-otel runs locally in your infrastructure, drops unticked spans before
they leave your network, and forwards matched spans to your Threadify Engine
using ~/.config/threadify/cli.yaml or THREADIFY_API_URL + THREADIFY_API_KEY.
`

const otelStarterYAML = `# Threadify OpenTelemetry Bridge configuration.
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
#    contract: refund_review

advanced:
  include: []
  exclude:
    - "GET /health*"
`

const (
	defaultOtelReleaseRoot = "https://github.com/ThreadifyDev/cli/releases"
	defaultOtelAdminURL    = "http://127.0.0.1:4319"
	defaultOtelConfigFile  = "threadify-otel.yaml"
)

var semverRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func runOtelCommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	switch action {
	case "", "help", "-h", "--help":
		err := writeWrappedHelp(out, otelHelp)
		return err
	case "install":
		return runOtelInstall(ctx, args, out)
	case "init":
		return runOtelInit(args, out)
	case "validate":
		return runOtelValidate(args, out)
	case "start":
		return runOtelStart(ctx, args, in, out, stderr)
	case "operations":
		return runOtelAdminQuery(ctx, args, "/operations", out)
	case "status":
		return runOtelAdminQuery(ctx, args, "/status", out)
	default:
		return fmt.Errorf("unknown otel command %q; run `threadify otel help`", action)
	}
}

func runOtelInit(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("otel init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var file string
	var force bool
	fs.StringVar(&file, "file", defaultOtelConfigFile, "output YAML path")
	fs.BoolVar(&force, "force", false, "overwrite existing file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !force {
		if _, err := os.Stat(file); err == nil {
			return fmt.Errorf("%s already exists (pass --force to overwrite)", file)
		}
	}
	if err := os.WriteFile(file, []byte(otelStarterYAML), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", file, err)
	}
	_, err := fmt.Fprintf(out, "Created %s\n", file)
	return err
}

type otelYAMLConfig struct {
	EngineURL       string            `yaml:"engine_url"`
	StripAttributes []string          `yaml:"strip_attributes"`
	Rows            []otelYAMLRow     `yaml:"rows"`
	Advanced        otelYAMLAdvanced  `yaml:"advanced"`
	Refs            map[string]string `yaml:"refs"`
}

type otelYAMLRow struct {
	Service            string `yaml:"service"`
	Operation          string `yaml:"operation"`
	Ticked             bool   `yaml:"ticked"`
	StepName           string `yaml:"step_name"`
	ThreadKeyAttribute string `yaml:"thread_key_attribute"`
	Contract           string `yaml:"contract"`
}

type otelYAMLAdvanced struct {
	Include []string `yaml:"include"`
	Exclude []string `yaml:"exclude"`
}

func runOtelValidate(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("otel validate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var cfgFile string
	var asJSON bool
	fs.StringVar(&cfgFile, "config", defaultOtelConfigFile, "YAML config file")
	fs.BoolVar(&asJSON, "json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	data, err := os.ReadFile(cfgFile)
	if err != nil {
		return fmt.Errorf("read %s: %w", cfgFile, err)
	}
	var cfg otelYAMLConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("parse YAML %s: %w", cfgFile, err)
	}
	if strings.TrimSpace(cfg.EngineURL) != "" {
		if _, err := engineURL(cfg.EngineURL); err != nil {
			return err
		}
	}
	seen := make(map[string]struct{}, len(cfg.Rows))
	ticked := 0
	for i, r := range cfg.Rows {
		svc := strings.TrimSpace(r.Service)
		op := strings.TrimSpace(r.Operation)
		if svc == "" || op == "" {
			return fmt.Errorf("row %d: service and operation are required", i+1)
		}
		key := svc + "\x00" + op
		if _, dup := seen[key]; dup {
			return fmt.Errorf("row %d: duplicate operation (%s, %s)", i+1, svc, op)
		}
		seen[key] = struct{}{}
		if r.Ticked {
			ticked++
		}
	}
	for label, list := range map[string][]string{"advanced.include": cfg.Advanced.Include, "advanced.exclude": cfg.Advanced.Exclude} {
		for i, raw := range list {
			p := strings.TrimSpace(raw)
			if p == "" {
				return fmt.Errorf("%s[%d]: pattern must not be blank", label, i)
			}
			if expr, ok := strings.CutPrefix(p, "regex:"); ok {
				if expr == "" {
					return fmt.Errorf("%s[%d]: regex expression is empty", label, i)
				}
				if _, err := regexp.Compile(expr); err != nil {
					return fmt.Errorf("%s[%d]: invalid regex: %w", label, i, err)
				}
			} else if strings.Contains(strings.TrimSuffix(p, "*"), "*") {
				return fmt.Errorf("%s[%d]: only one trailing * wildcard is supported; use regex: for regular expressions", label, i)
			}
		}
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"valid":            true,
			"config":           cfgFile,
			"rows":             len(cfg.Rows),
			"ticked_rows":      ticked,
			"advanced_include": len(cfg.Advanced.Include),
			"advanced_exclude": len(cfg.Advanced.Exclude),
			"strip_attributes": len(cfg.StripAttributes),
		})
	}
	_, err = fmt.Fprintf(out, "%s is valid: %s listed, %d captured, %s stripped\n", relPath(cfgFile), countOf(len(cfg.Rows), "operation"), ticked, countOf(len(cfg.StripAttributes), "attribute"))
	return err
}

func runOtelStart(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	binPath, err := findOtelBinary()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, binPath, append([]string{"start"}, args...)...)
	cmd.Stdin = in
	cmd.Stdout = out
	cmd.Stderr = stderr
	return cmd.Run()
}

func findOtelBinary() (string, error) {
	name := "threadify-otel"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	// 1. Sibling binary next to the current threadify executable.
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), name)
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			return cand, nil
		}
	}
	// 2. Standard user bin directory ($HOME/.local/bin).
	if home, err := os.UserHomeDir(); err == nil {
		cand := filepath.Join(home, ".local", "bin", name)
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			return cand, nil
		}
	}
	// 3. PATH lookup.
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("threadify-otel binary not found; install it with `threadify otel install`")
}

func runOtelAdminQuery(ctx context.Context, args []string, path string, out io.Writer) error {
	fs := flag.NewFlagSet("otel "+strings.TrimPrefix(path, "/"), flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var adminURL string
	var asJSON bool
	fs.StringVar(&adminURL, "admin-url", defaultOtelAdminURL, "threadify-otel loopback admin URL")
	fs.BoolVar(&asJSON, "json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	endpoint := strings.TrimRight(adminURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	httpClient := &http.Client{Timeout: 5 * time.Second}
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("failed to reach %s (start the bridge with `threadify otel start`): %w", endpoint, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("threadify-otel admin HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if !asJSON && path == "/status" {
		var m map[string]any
		if json.Unmarshal(body, &m) == nil {
			return renderFallback(out, m)
		}
	}
	if asJSON || path == "/status" {
		_, err = out.Write(body)
		if err == nil && len(body) > 0 && body[len(body)-1] != '\n' {
			_, err = io.WriteString(out, "\n")
		}
		return err
	}

	var view struct {
		Operations []struct {
			Service    string `json:"service"`
			Operation  string `json:"operation"`
			Ticked     bool   `json:"ticked"`
			SpanCount  int64  `json:"span_count"`
			Attributes []struct {
				Name string `json:"name"`
			} `json:"attributes"`
		} `json:"operations"`
	}
	if err := json.Unmarshal(body, &view); err != nil {
		_, err = out.Write(body)
		return err
	}
	if len(view.Operations) == 0 {
		_, err = io.WriteString(out, "No OpenTelemetry operations observed yet.\n")
		return err
	}
	rows := [][]string{}
	for _, op := range view.Operations {
		attrs := make([]string, 0, len(op.Attributes))
		for i, a := range op.Attributes {
			if i >= 5 {
				attrs = append(attrs, fmt.Sprintf("+%d more", len(op.Attributes)-5))
				break
			}
			attrs = append(attrs, a.Name)
		}
		ticked := "no"
		if op.Ticked {
			ticked = "yes"
		}
		rows = append(rows, []string{op.Service, op.Operation, ticked, fmt.Sprint(op.SpanCount), strings.Join(attrs, ", ")})
	}
	writeTable(out, []string{"SERVICE", "OPERATION", "CAPTURED", "SPANS", "ATTRIBUTES"}, rows)
	return nil
}

func runOtelInstall(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("otel install", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var version, binDir, releaseRoot string
	fs.StringVar(&version, "version", "latest", "release version (e.g. v0.2.0 or latest)")
	fs.StringVar(&binDir, "bin-dir", "", "installation directory (defaults to ~/.local/bin)")
	fs.StringVar(&releaseRoot, "release-root", defaultOtelReleaseRoot, "GitHub releases base URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	target, ext, binaryName, err := otelReleaseTarget(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	releaseRoot = strings.TrimRight(releaseRoot, "/")

	httpClient := &http.Client{Timeout: 60 * time.Second}
	if version == "latest" {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, releaseRoot+"/latest", nil)
		if reqErr != nil {
			return reqErr
		}
		resp, doErr := httpClient.Do(req)
		if doErr != nil {
			return fmt.Errorf("resolve latest release: %w", doErr)
		}
		resp.Body.Close()
		finalURL := resp.Request.URL.String()
		idx := strings.LastIndex(finalURL, "/tag/v")
		if idx < 0 {
			return fmt.Errorf("latest release URL %q did not resolve to a version tag; pass --version", finalURL)
		}
		version = finalURL[idx+len("/tag/v"):]
	}
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if !semverRE.MatchString(version) {
		return fmt.Errorf("version must be a stable semver release (e.g. v0.2.0), got %q", version)
	}

	archiveName := fmt.Sprintf("threadify-otel_%s_%s.%s", version, target, ext)
	downloadBase := fmt.Sprintf("%s/download/v%s", releaseRoot, version)

	checksumBytes, err := httpDownloadBytes(ctx, httpClient, downloadBase+"/checksums.txt", 1<<20)
	if err != nil {
		return fmt.Errorf("download checksums.txt: %w", err)
	}
	expectedHash, err := lookupChecksum(checksumBytes, archiveName)
	if err != nil {
		return err
	}

	archiveBytes, err := httpDownloadBytes(ctx, httpClient, downloadBase+"/"+archiveName, 128<<20)
	if err != nil {
		return fmt.Errorf("download %s: %w", archiveName, err)
	}
	actualSum := sha256.Sum256(archiveBytes)
	actualHash := hex.EncodeToString(actualSum[:])
	if !strings.EqualFold(actualHash, expectedHash) {
		return fmt.Errorf("checksum mismatch for %s (expected %s, got %s)", archiveName, expectedHash, actualHash)
	}

	binBytes, err := extractBinaryFromArchive(archiveBytes, ext, binaryName)
	if err != nil {
		return err
	}

	if binDir == "" {
		home, hErr := os.UserHomeDir()
		if hErr != nil {
			return fmt.Errorf("resolve home directory: %w", hErr)
		}
		binDir = filepath.Join(home, ".local", "bin")
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", binDir, err)
	}
	dest := filepath.Join(binDir, binaryName)
	tmp, err := os.CreateTemp(binDir, ".threadify-otel-install-*")
	if err != nil {
		return fmt.Errorf("stage binary in %s: %w", binDir, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(binBytes); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return fmt.Errorf("install %s: %w", dest, err)
	}
	_, err = fmt.Fprintf(out, "Installed threadify-otel v%s at %s\n", version, dest)
	return err
}

func otelReleaseTarget(goos, goarch string) (target, ext, binary string, err error) {
	switch goos + ":" + goarch {
	case "darwin:arm64":
		return "darwin_arm64", "tar.gz", "threadify-otel", nil
	case "linux:amd64":
		return "linux_amd64", "tar.gz", "threadify-otel", nil
	case "windows:amd64":
		return "windows_amd64", "zip", "threadify-otel.exe", nil
	default:
		return "", "", "", fmt.Errorf("no prebuilt threadify-otel binary for %s/%s (supported: darwin/arm64, linux/amd64, windows/amd64)", goos, goarch)
	}
}

func httpDownloadBytes(ctx context.Context, client *http.Client, rawURL string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("download exceeds %d bytes", maxBytes)
	}
	return data, nil
}

func lookupChecksum(checksums []byte, filename string) (string, error) {
	var found string
	for _, line := range strings.Split(string(checksums), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == filename {
			if found != "" {
				return "", fmt.Errorf("duplicate checksum entry for %s", filename)
			}
			found = fields[0]
		}
	}
	if len(found) != 64 {
		return "", fmt.Errorf("checksum for %s not found in checksums.txt", filename)
	}
	return found, nil
}

func extractBinaryFromArchive(data []byte, ext, binaryName string) ([]byte, error) {
	if ext == "zip" {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, fmt.Errorf("open zip archive: %w", err)
		}
		for _, f := range zr.File {
			if f.Name == binaryName {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(io.LimitReader(rc, 128<<20))
			}
		}
		return nil, fmt.Errorf("%s not found in zip archive", binaryName)
	}

	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("open tar.gz archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar archive: %w", err)
		}
		if hdr.Name == binaryName && hdr.Typeflag == tar.TypeReg {
			return io.ReadAll(io.LimitReader(tr, 128<<20))
		}
	}
	return nil, fmt.Errorf("%s not found in tar.gz archive", binaryName)
}
