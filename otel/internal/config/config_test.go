package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseStarterTOMLAndValidate(t *testing.T) {
	cfg, compiled, err := Parse([]byte(StarterTOML))
	if err != nil {
		t.Fatalf("Parse(StarterTOML) failed: %v", err)
	}
	if cfg.Listen.GRPC != DefaultGRPCAddr || cfg.Listen.HTTP != DefaultHTTPAddr || cfg.Listen.Admin != DefaultAdminAddr {
		t.Fatalf("unexpected listen defaults: %+v", cfg.Listen)
	}
	if len(cfg.Include) != 1 || cfg.Include[0] != "threadify/otel/*.toml" {
		t.Fatalf("unexpected starter include: %+v", cfg.Include)
	}
	if dec := compiled.Evaluate("payments", "GET /health", false); dec.Capture {
		t.Fatalf("expected unmarked span to be dropped under starter TOML")
	}
	if dec := compiled.Evaluate("payments", "issue_refund", true); !dec.Capture {
		t.Fatalf("expected marked span to be captured under starter TOML")
	}
}

func TestServiceStarterTOMLValidates(t *testing.T) {
	src := ServiceStarterTOML("payments-api")
	cfg, _, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse(ServiceStarterTOML) failed: %v", err)
	}
	if len(cfg.Rows) != 0 {
		t.Fatalf("expected 0 rows in starter service template, got %d", len(cfg.Rows))
	}
}

func TestSidecarServiceAndTopLevelExclude(t *testing.T) {
	tomlDoc := `
service = "sample-customer-agent"
exclude = ["regex:^internal\\.", "execute_tool payment_status"]

[[rows]]
operation = "execute_tool *"
ticked = true
step_name = "tool_call"
thread_key_attribute = "gen_ai.conversation.id"
rulebook = "sample-customer-agent"

[[rows]]
operation = "internal.force_keep"
ticked = true
step_name = "forced_step"
`
	cfg, compiled, err := Parse([]byte(tomlDoc))
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if len(cfg.Rows) != 2 || cfg.Rows[0].Service != "sample-customer-agent" || cfg.Rows[1].Service != "sample-customer-agent" {
		t.Fatalf("expected rows to inherit top-level service, got %+v", cfg.Rows)
	}
	if dec := compiled.Evaluate("sample-customer-agent", "execute_tool claim_lookup", false); !dec.Capture || dec.StepName != "tool_call" {
		t.Fatalf("expected claim_lookup to be captured via wildcard row, got %+v", dec)
	}
	if dec := compiled.Evaluate("sample-customer-agent", "execute_tool payment_status", false); dec.Capture {
		t.Fatalf("expected top-level exclude to drop payment_status from execute_tool *, got %+v", dec)
	}
	if dec := compiled.Evaluate("sample-customer-agent", "internal.ping", true); dec.Capture {
		t.Fatalf("expected top-level exclude regex to drop marked internal span, got %+v", dec)
	}
	if dec := compiled.Evaluate("sample-customer-agent", "internal.force_keep", false); !dec.Capture || dec.StepName != "forced_step" {
		t.Fatalf("expected exact [[rows]] entry to win over exclude, got %+v", dec)
	}
}

func TestLoadIncludesAndServiceScopedFiles(t *testing.T) {
	tmp := t.TempDir()
	otelDir := filepath.Join(tmp, "threadify", "otel")
	if err := os.MkdirAll(otelDir, 0o755); err != nil {
		t.Fatal(err)
	}

	rootTOML := `
engine_url = "https://engine.example.com/"
include = ["threadify/otel/*.toml"]
strip_attributes = ["http.request.header.authorization", "db.statement"]

[listen]
grpc = ":4317"
http = ":4318"
admin = "127.0.0.1:4319"

[refs]
"customer.id" = "customer_id"

[advanced]
exclude = ["GET /health*"]
`
	paymentsTOML := `
service = "payments"
strip_attributes = ["card.last4"]

[refs]
"payment.id" = "payment_id"

[[rows]]
operation = "POST /refunds"
ticked = true
step_name = "issue_refund"
thread_key_attribute = "order.id"
rulebook = "refund_review"

[advanced]
include = ["POST /v1/*"]
exclude = ["POST /v1/debug*"]
`
	// Service file with rows only (optional strip_attributes / refs / advanced omitted).
	billingTOML := `
service = "billing"

[[rows]]
operation = "POST /invoices"
ticked = true
step_name = "invoice_created"
`
	// Optional multi-service file (no top-level service).
	sharedTOML := `
strip_attributes = ["user.ssn"]

[[rows]]
service = "notifications"
operation = "send_email"
ticked = true
step_name = "email_sent"
`

	rootPath := filepath.Join(tmp, DefaultConfigFile)
	if err := os.WriteFile(rootPath, []byte(rootTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otelDir, "payments.toml"), []byte(paymentsTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otelDir, "billing.toml"), []byte(billingTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otelDir, "shared.toml"), []byte(sharedTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, compiled, err := Load(rootPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.EngineURL != "https://engine.example.com" {
		t.Fatalf("EngineURL = %q, want trimmed URL", cfg.EngineURL)
	}
	if len(cfg.LoadedFiles) != 4 {
		t.Fatalf("LoadedFiles = %v, want 4 files", cfg.LoadedFiles)
	}
	if len(cfg.Rows) != 3 {
		t.Fatalf("Rows = %d, want 3", len(cfg.Rows))
	}
	if len(cfg.StripAttributes) != 3 {
		t.Fatalf("global StripAttributes = %v, want 3 (2 root + 1 shared)", cfg.StripAttributes)
	}
	payCfg, ok := cfg.Services["payments"]
	if !ok {
		t.Fatalf("expected payments service config")
	}
	if len(payCfg.StripAttributes) != 1 || payCfg.StripAttributes[0] != "card.last4" {
		t.Fatalf("unexpected payments strip_attributes: %v", payCfg.StripAttributes)
	}
	if payCfg.Refs["payment.id"] != "payment_id" {
		t.Fatalf("unexpected payments refs: %v", payCfg.Refs)
	}

	// Verify compiled policy respects rows + service-scoped advanced + global exclude.
	if dec := compiled.Evaluate("payments", "POST /refunds", false); !dec.Capture || dec.StepName != "issue_refund" {
		t.Fatalf("unexpected payments row decision: %+v", dec)
	}
	if dec := compiled.Evaluate("payments", "POST /v1/charges", false); !dec.Capture {
		t.Fatalf("expected payments service-scoped advanced include to capture")
	}
	if dec := compiled.Evaluate("payments", "POST /v1/debug/info", false); dec.Capture {
		t.Fatalf("expected payments service-scoped advanced exclude to drop")
	}
	if dec := compiled.Evaluate("billing", "POST /v1/charges", false); dec.Capture {
		t.Fatalf("expected payments advanced include NOT to leak into billing")
	}
	if dec := compiled.Evaluate("billing", "POST /invoices", false); !dec.Capture || dec.StepName != "invoice_created" {
		t.Fatalf("unexpected billing row decision: %+v", dec)
	}
	if dec := compiled.Evaluate("notifications", "send_email", false); !dec.Capture || dec.StepName != "email_sent" {
		t.Fatalf("unexpected notifications row decision: %+v", dec)
	}
}

func TestLoadDirectoryAndDefaultResolution(t *testing.T) {
	tmp := t.TempDir()
	otelDir := filepath.Join(tmp, "threadify", "otel")
	if err := os.MkdirAll(otelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otelDir, "payments.toml"), []byte(`
service = "payments"
[[rows]]
operation = "POST /refunds"
ticked = true
`), 0o600); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}

	// Without threadify-otel.toml, ResolveDefaultPath finds threadify/otel.
	path, found, err := ResolveDefaultPath()
	if err != nil || !found || path != DefaultConfigDir {
		t.Fatalf("ResolveDefaultPath = (%q, %v, %v), want (%q, true, nil)", path, found, err, DefaultConfigDir)
	}

	cfg, _, err := Load(path)
	if err != nil {
		t.Fatalf("Load(%q) failed: %v", path, err)
	}
	if len(cfg.Rows) != 1 || cfg.Rows[0].Service != "payments" {
		t.Fatalf("unexpected rows from directory load: %+v", cfg.Rows)
	}
	if cfg.Listen.GRPC != DefaultGRPCAddr {
		t.Fatalf("expected default listen ports when directory has no root file, got %+v", cfg.Listen)
	}

	// Adding threadify-otel.toml makes ResolveDefaultPath prefer the root file.
	if err := os.WriteFile(filepath.Join(tmp, DefaultConfigFile), []byte(StarterTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	path, found, err = ResolveDefaultPath()
	if err != nil || !found || path != DefaultConfigFile {
		t.Fatalf("ResolveDefaultPath = (%q, %v, %v), want (%q, true, nil)", path, found, err, DefaultConfigFile)
	}
}

func TestLoadValidationErrors(t *testing.T) {
	t.Run("rejects yaml extension", func(t *testing.T) {
		tmp := t.TempDir()
		p := filepath.Join(tmp, "threadify-otel.yaml")
		_ = os.WriteFile(p, []byte("rows: []\n"), 0o600)
		_, _, err := Load(p)
		if err == nil || !strings.Contains(err.Error(), "YAML config files are not supported") {
			t.Fatalf("expected YAML rejection error, got %v", err)
		}
	})

	t.Run("rejects unknown keys", func(t *testing.T) {
		_, _, err := Parse([]byte(`bogus_key = "nope"`))
		if err == nil || !strings.Contains(err.Error(), "unknown config key") {
			t.Fatalf("expected unknown key error, got %v", err)
		}
	})

	t.Run("hints on unquoted dotted ref keys", func(t *testing.T) {
		_, _, err := Parse([]byte("[refs]\ncustomer.id = \"customer_id\"\n"))
		if err == nil || !strings.Contains(err.Error(), "quote dotted keys") {
			t.Fatalf("expected dotted key quote hint, got %v", err)
		}
	})

	t.Run("rejects duplicate operation across files with both filenames", func(t *testing.T) {
		tmp := t.TempDir()
		a := filepath.Join(tmp, "root.toml")
		b := filepath.Join(tmp, "payments.toml")
		_ = os.WriteFile(a, []byte(`
include = ["payments.toml"]
[[rows]]
service = "payments"
operation = "POST /refunds"
ticked = true
`), 0o600)
		_ = os.WriteFile(b, []byte(`
service = "payments"
[[rows]]
operation = "POST /refunds"
ticked = true
`), 0o600)
		_, _, err := Load(a)
		if err == nil || !strings.Contains(err.Error(), "duplicate operation") || !strings.Contains(err.Error(), "already defined in") {
			t.Fatalf("expected cross-file duplicate error, got %v", err)
		}
	})

	t.Run("rejects conflicting row service in service-scoped file", func(t *testing.T) {
		_, _, err := Parse([]byte(`
service = "payments"
[[rows]]
service = "billing"
operation = "POST /invoices"
ticked = true
`))
		if err == nil || !strings.Contains(err.Error(), "conflicts with file-level service") {
			t.Fatalf("expected service conflict error, got %v", err)
		}
	})

	t.Run("rejects bridge-level settings in included file", func(t *testing.T) {
		tmp := t.TempDir()
		root := filepath.Join(tmp, "threadify-otel.toml")
		inc := filepath.Join(tmp, "payments.toml")
		_ = os.WriteFile(root, []byte(`include = ["payments.toml"]`), 0o600)
		_ = os.WriteFile(inc, []byte(`
service = "payments"
[listen]
grpc = ":9999"
`), 0o600)
		_, _, err := Load(root)
		if err == nil || !strings.Contains(err.Error(), "[listen] can only be set in the root config file") {
			t.Fatalf("expected root-only listen error, got %v", err)
		}
	})

	t.Run("rejects missing explicit include path", func(t *testing.T) {
		tmp := t.TempDir()
		root := filepath.Join(tmp, "threadify-otel.toml")
		_ = os.WriteFile(root, []byte(`include = ["does-not-exist.toml"]`), 0o600)
		_, _, err := Load(root)
		if err == nil || !strings.Contains(err.Error(), "does-not-exist.toml") {
			t.Fatalf("expected missing include error, got %v", err)
		}
	})

	t.Run("rejects use_thread_key_header in included file", func(t *testing.T) {
		tmp := t.TempDir()
		root := filepath.Join(tmp, "threadify-otel.toml")
		inc := filepath.Join(tmp, "payments.toml")
		_ = os.WriteFile(root, []byte(`include = ["payments.toml"]`), 0o600)
		_ = os.WriteFile(inc, []byte(`
service = "payments"
use_thread_key_header = true
`), 0o600)
		_, _, err := Load(root)
		if err == nil || !strings.Contains(err.Error(), "use_thread_key_header can only be set in the root config file") {
			t.Fatalf("expected root-only use_thread_key_header error, got %v", err)
		}
	})

	t.Run("rejects blank entry in thread_key_attributes", func(t *testing.T) {
		_, _, err := Parse([]byte(`thread_key_attributes = ["order.id", "  "]`))
		if err == nil || !strings.Contains(err.Error(), "must not be blank") {
			t.Fatalf("expected blank thread_key_attributes error, got %v", err)
		}
	})

	t.Run("rejects conflicting thread_key_name across files in same scope", func(t *testing.T) {
		tmp := t.TempDir()
		root := filepath.Join(tmp, "threadify-otel.toml")
		inc := filepath.Join(tmp, "extra.toml")
		_ = os.WriteFile(root, []byte(`
include = ["extra.toml"]
thread_key_name = "order"
`), 0o600)
		_ = os.WriteFile(inc, []byte(`thread_key_name = "session"`), 0o600)
		_, _, err := Load(root)
		if err == nil || !strings.Contains(err.Error(), "thread_key_name") || !strings.Contains(err.Error(), "conflicts with") {
			t.Fatalf("expected thread_key_name conflict error, got %v", err)
		}
	})
}

func TestLoadThreadKeyConfigGlobalServiceAndHeader(t *testing.T) {
	tmp := t.TempDir()
	otelDir := filepath.Join(tmp, "threadify", "otel")
	if err := os.MkdirAll(otelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(tmp, DefaultConfigFile)
	if err := os.WriteFile(root, []byte(`
include = ["threadify/otel/*.toml"]
thread_key_attributes = ["order.id", "app.order_id", "order.id"]
thread_key_name = "order"
use_thread_key_header = true
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otelDir, "payments.toml"), []byte(`
service = "payments"
thread_key_attributes = ["payment.order_id"]
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otelDir, "support.toml"), []byte(`
service = "support"
thread_key_attributes = ["ticket.id", "conversation.id"]
thread_key_name = "ticket"
`), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, _, err := Load(root)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if len(cfg.ThreadKeyAttributes) != 2 || cfg.ThreadKeyAttributes[0] != "order.id" || cfg.ThreadKeyAttributes[1] != "app.order_id" {
		t.Fatalf("unexpected global ThreadKeyAttributes: %v", cfg.ThreadKeyAttributes)
	}
	if cfg.ThreadKeyName != "order" || !cfg.UseThreadKeyHeader {
		t.Fatalf("unexpected global key name/header: (%q, %v)", cfg.ThreadKeyName, cfg.UseThreadKeyHeader)
	}
	pay := cfg.Services["payments"]
	if len(pay.ThreadKeyAttributes) != 1 || pay.ThreadKeyAttributes[0] != "payment.order_id" || pay.ThreadKeyName != "" {
		t.Fatalf("unexpected payments thread key config: %+v", pay)
	}
	sup := cfg.Services["support"]
	if len(sup.ThreadKeyAttributes) != 2 || sup.ThreadKeyAttributes[0] != "ticket.id" || sup.ThreadKeyName != "ticket" {
		t.Fatalf("unexpected support thread key config: %+v", sup)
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
	url, key, err = ResolveCredentials(Config{EngineURL: "https://toml.example.com", APIKey: "toml_key"}, "https://flag.example.com/", "flag_key")
	if err != nil {
		t.Fatalf("ResolveCredentials with flags failed: %v", err)
	}
	if url != "https://flag.example.com" || key != "flag_key" {
		t.Fatalf("got (%q, %q), want (https://flag.example.com, flag_key)", url, key)
	}
}
