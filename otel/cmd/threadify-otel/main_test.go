package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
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
