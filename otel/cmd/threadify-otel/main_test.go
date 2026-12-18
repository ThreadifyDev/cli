package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThreadifyDev/cli/otel/internal/config"
	"github.com/ThreadifyDev/cli/otel/internal/mapper"
	"github.com/ThreadifyDev/cli/otel/internal/sdkpb"
	"github.com/ThreadifyDev/cli/otel/internal/tally"
	"google.golang.org/grpc"
)

func TestStandaloneInitAndValidateMultiService(t *testing.T) {
	tmp := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if err := run(context.Background(), []string{"init"}, &out, &errOut); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "threadify-otel.toml")); err != nil {
		t.Fatalf("expected threadify-otel.toml: %v", err)
	}

	out.Reset()
	if err := run(context.Background(), []string{"init", "payments"}, &out, &errOut); err != nil {
		t.Fatalf("init payments failed: %v", err)
	}
	payFile := filepath.Join(tmp, "threadify", "otel", "payments.toml")
	if err := os.WriteFile(payFile, []byte(`
service = "payments"
[[rows]]
operation = "POST /refunds"
ticked = true
step_name = "issue_refund"
`), 0o600); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := run(context.Background(), []string{"validate", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("validate failed: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatalf("decode validate JSON: %v", err)
	}
	if payload["valid"] != true {
		t.Fatalf("unexpected valid flag: %+v", payload)
	}
	files, _ := payload["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("expected 2 loaded files (root + payments), got %v", files)
	}
	if payload["rows"].(float64) != 1 || payload["ticked_rows"].(float64) != 1 {
		t.Fatalf("unexpected counts: %+v", payload)
	}

	// Folder-only validation via --config threadify/otel also works.
	out.Reset()
	if err := run(context.Background(), []string{"validate", "--config", "threadify/otel", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("validate directory failed: %v", err)
	}
	var dirPayload map[string]any
	if err := json.Unmarshal(out.Bytes(), &dirPayload); err != nil {
		t.Fatalf("decode dir validate JSON: %v", err)
	}
	dirFiles, _ := dirPayload["files"].([]any)
	if len(dirFiles) != 1 {
		t.Fatalf("expected 1 file in threadify/otel, got %v", dirFiles)
	}
}

func TestValidateSidecarSummaryCountsServiceScopedRules(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "threadify-otel.toml")
	content := `service = "sample-customer-agent"
strip_attributes = ["db.statement"]
exclude = ["regex:^internal\\.", "execute_tool payment_status"]

[[rows]]
operation = "execute_tool *"
ticked = true
step_name = "tool_call"
`
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if err := run(context.Background(), []string{"validate", "--config", cfgPath, "--json"}, &out, &errOut); err != nil {
		t.Fatalf("validate failed: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatalf("decode validate JSON: %v", err)
	}
	if payload["exclude"].(float64) != 2 || payload["strip_attributes"].(float64) != 1 {
		t.Fatalf("expected service-scoped exclude=2 and strip_attributes=1, got %+v", payload)
	}
}

func startFakeGRPCConnectServer(t *testing.T, validKey string) string {
	t.Helper()
	srv := grpc.NewServer()
	srv.RegisterService(&grpc.ServiceDesc{
		ServiceName: "threadify.v1.ThreadifyService",
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{
			{
				MethodName: "Connect",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					req := &sdkpb.ConnectRequest{}
					if err := dec(req); err != nil {
						return nil, err
					}
					if req.GetApiKey() != validKey {
						return &sdkpb.OperationResponse{Status: "error", Message: "authentication failed"}, nil
					}
					return &sdkpb.OperationResponse{Status: "success", SessionId: "sess-test-1"}, nil
				},
			},
			{
				MethodName: "CloseConnection",
				Handler: func(_ any, _ context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					req := &sdkpb.EmptyRequest{}
					_ = dec(req)
					return &sdkpb.OperationResponse{Status: "success"}, nil
				},
			},
		},
	}, struct{}{})

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.Stop(); _ = lis.Close() })
	return "http://" + lis.Addr().String()
}

func TestTestCommandSuccessFailureAndEnvOverrideHint(t *testing.T) {
	engineURL := startFakeGRPCConnectServer(t, "tfcli_good_key")

	tmp := t.TempDir()
	cliYAML := filepath.Join(tmp, "cli.yaml")
	if err := os.WriteFile(cliYAML, []byte("engine_url: "+engineURL+"\napi_key: tfcli_good_key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("THREADIFY_CLI_CONFIG", cliYAML)
	t.Setenv("THREADIFY_API_URL", "")
	t.Setenv("THREADIFY_ENGINE_URL", "")
	t.Setenv("THREADIFY_API_KEY", "")

	origWD, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	_ = os.Chdir(tmp)

	// 1. Plain success using cli.yaml.
	var out, errOut bytes.Buffer
	if err := run(context.Background(), []string{"test"}, &out, &errOut); err != nil {
		t.Fatalf("test command failed: %v", err)
	}
	if !strings.Contains(out.String(), "Connected to "+engineURL) || !strings.Contains(out.String(), "key from cli.yaml") {
		t.Fatalf("unexpected output: %q", out.String())
	}

	// 2. JSON success.
	out.Reset()
	if err := run(context.Background(), []string{"test", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("test --json failed: %v", err)
	}
	var okJSON map[string]any
	if err := json.Unmarshal(out.Bytes(), &okJSON); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if okJSON["ok"] != true || okJSON["key_source"] != "cli.yaml" {
		t.Fatalf("unexpected JSON: %+v", okJSON)
	}

	// 3. Stale THREADIFY_API_KEY overriding cli.yaml fails with an explicit hint!
	t.Setenv("THREADIFY_API_KEY", "td_stale_key")
	out.Reset()
	err := run(context.Background(), []string{"test"}, &out, &errOut)
	if err == nil {
		t.Fatal("expected error with stale THREADIFY_API_KEY")
	}
	if !strings.Contains(err.Error(), "THREADIFY_API_KEY") || !strings.Contains(err.Error(), "cli.yaml") {
		t.Fatalf("expected override hint in error, got: %v", err)
	}

	// 4. JSON failure emits structured ok=false + hint.
	out.Reset()
	err = run(context.Background(), []string{"test", "--json"}, &out, &errOut)
	if err == nil {
		t.Fatal("expected error in --json mode with stale key")
	}
	var failJSON map[string]any
	if decErr := json.Unmarshal(out.Bytes(), &failJSON); decErr != nil {
		t.Fatalf("decode failure JSON: %v (raw=%q)", decErr, out.String())
	}
	if failJSON["ok"] != false || failJSON["key_source"] != "THREADIFY_API_KEY" || failJSON["hint"] == "" {
		t.Fatalf("unexpected failure JSON: %+v", failJSON)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.Write(p) }
func (b *syncBuffer) String() string              { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

func TestWatchConfigReloadAutoReloadsOnSaveAndRecoversFromBadTOML(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "threadify-otel.toml")
	payFile := filepath.Join(tmp, "threadify", "otel", "payments.toml")
	write := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(cond func() bool) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(15 * time.Millisecond) {
			if cond() {
				return
			}
		}
		t.Fatal("timed out waiting for config reload")
	}

	write(root, "include = [\"threadify/otel/*.toml\"]\n[[rows]]\nservice = \"checkout\"\noperation = \"POST /orders\"\nticked = true\n")
	cfg, compiled, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	m := mapper.New(cfg, compiled, tally.NewStore(24))
	var logs syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watchConfigReload(ctx, root, cfg.Include, 25*time.Millisecond, m, &logs)

	// Adding an included file reloads automatically.
	write(payFile, "service = \"payments\"\n[[rows]]\noperation = \"POST /refunds\"\nticked = true\nstep_name = \"v1\"\n")
	wait(func() bool { return len(m.SnapshotConfig().Rows) == 2 })

	// Invalid TOML logs once and keeps the prior 2-row policy.
	write(payFile, "not valid [ toml\n")
	wait(func() bool { return strings.Contains(logs.String(), "Config reload failed") })
	time.Sleep(80 * time.Millisecond)
	if strings.Count(logs.String(), "Config reload failed") != 1 || len(m.SnapshotConfig().Rows) != 2 {
		t.Fatalf("unexpected error handling: rows=%d logs=%q", len(m.SnapshotConfig().Rows), logs.String())
	}

	// Fixing the file recovers and applies the new step_name.
	write(payFile, "service = \"payments\"\n[[rows]]\noperation = \"POST /refunds\"\nticked = true\nstep_name = \"v2\"\n")
	wait(func() bool {
		for _, r := range m.SnapshotConfig().Rows {
			if r.StepName == "v2" {
				return true
			}
		}
		return false
	})
}
