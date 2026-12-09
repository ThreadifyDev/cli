package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseStarterYAMLAndValidate(t *testing.T) {
	cfg, compiled, err := Parse([]byte(StarterYAML))
	if err != nil {
		t.Fatalf("Parse(StarterYAML) failed: %v", err)
	}
	if cfg.Listen.GRPC != DefaultGRPCAddr || cfg.Listen.HTTP != DefaultHTTPAddr || cfg.Listen.Admin != DefaultAdminAddr {
		t.Fatalf("unexpected listen defaults: %+v", cfg.Listen)
	}
	if dec := compiled.Evaluate("payments", "GET /health", false); dec.Capture {
		t.Fatalf("expected unmarked span to be dropped under starter YAML")
	}
	if dec := compiled.Evaluate("payments", "issue_refund", true); !dec.Capture {
		t.Fatalf("expected marked span to be captured under starter YAML")
	}
}

func TestResolveCredentialsPrecedence(t *testing.T) {
	tmp := t.TempDir()
	cliPath := filepath.Join(tmp, "cli.yaml")
	if err := os.WriteFile(cliPath, []byte("engine_url: https://cli.example.com\napi_key: cli_key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("THREADIFY_CLI_CONFIG", cliPath)
	t.Setenv("THREADIFY_API_URL", "")
	t.Setenv("THREADIFY_ENGINE_URL", "")
	t.Setenv("THREADIFY_API_KEY", "")

	url, key, err := ResolveCredentials(Config{}, "", "")
	if err != nil {
		t.Fatalf("ResolveCredentials from cli.yaml failed: %v", err)
	}
	if url != "https://cli.example.com" || key != "cli_key" {
		t.Fatalf("got (%q, %q), want (https://cli.example.com, cli_key)", url, key)
	}

	// Flag overrides everything.
	url, key, err = ResolveCredentials(Config{EngineURL: "https://yaml.example.com", APIKey: "yaml_key"}, "https://flag.example.com/", "flag_key")
	if err != nil {
		t.Fatalf("ResolveCredentials with flags failed: %v", err)
	}
	if url != "https://flag.example.com" || key != "flag_key" {
		t.Fatalf("got (%q, %q), want (https://flag.example.com, flag_key)", url, key)
	}
}
