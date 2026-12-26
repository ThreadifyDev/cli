package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestAICommandsSetTestAndResetWithMTLSFiles(t *testing.T) {
	dir := t.TempDir()
	caPath := filepath.Join(dir, "ca.pem")
	certPath := filepath.Join(dir, "client.pem")
	keyPath := filepath.Join(dir, "client-key.pem")
	if err := os.WriteFile(caPath, []byte("CA-PEM"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, []byte("CLIENT-CERT-PEM"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("CLIENT-KEY-PEM"), 0600); err != nil {
		t.Fatal(err)
	}

	var lastMethod, lastPath string
	var lastBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastMethod = r.Method
		lastPath = r.URL.Path
		lastBody = nil
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&lastBody)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/engine/settings/ai/test" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":          true,
				"status_code": 200,
				"latency_ms":  18,
				"mtls":        true,
				"message":     "Connected to AI gateway over mTLS.",
			})
			return
		}
		settings := map[string]any{
			"enabled":        true,
			"source":         "ui",
			"agent_mode":     "local",
			"auth":           "custom",
			"base_url":       "https://gw.internal.test/v1",
			"model":          "org/model",
			"decision_model": "org/decision",
			"has_api_key":    true,
			"tls": map[string]any{
				"has_ca_cert":     true,
				"mtls_configured": true,
			},
		}
		if r.URL.Path == "/graphql" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"aiSettings": settings}})
			return
		}
		_ = json.NewEncoder(w).Encode(settings)
	}))
	defer server.Close()

	var out, errOut bytes.Buffer
	err := Run(context.Background(), []string{
		"ai", "set",
		"--api-url", server.URL,
		"--key", "engine-admin-key",
		"--base-url", "https://gw.internal.test/v1",
		"--model", "org/model",
		"--decision-model", "org/decision",
		"--api-key-stdin",
		"--ca-file", caPath,
		"--cert-file", certPath,
		"--key-file", keyPath,
	}, strings.NewReader("gateway-secret\n"), &out, &errOut)
	if err != nil {
		t.Fatalf("ai set failed: %v (%s)", err, errOut.String())
	}
	if lastMethod != http.MethodPut || lastPath != "/v1/engine/settings/ai" {
		t.Fatalf("unexpected request %s %s", lastMethod, lastPath)
	}
	if lastBody["auth"] != "custom" || lastBody["decision_model"] != "org/decision" || lastBody["api_key"] != "gateway-secret" || lastBody["ca_cert_pem"] != "CA-PEM" || lastBody["client_cert_pem"] != "CLIENT-CERT-PEM" || lastBody["client_key_pem"] != "CLIENT-KEY-PEM" {
		t.Fatalf("unexpected payload: %+v", lastBody)
	}
	if !regexp.MustCompile(`Decision model\s+org/decision`).MatchString(out.String()) {
		t.Fatalf("expected Decision model row in output: %s", out.String())
	}
	if !regexp.MustCompile(`TLS\s+custom CA, mTLS`).MatchString(out.String()) {
		t.Fatalf("unexpected output: %s", out.String())
	}

	out.Reset()
	err = Run(context.Background(), []string{
		"ai", "set", "--api-url", server.URL, "--key", "engine-admin-key", "--clear-decision-model",
	}, strings.NewReader(""), &out, &errOut)
	if err != nil {
		t.Fatalf("ai set --clear-decision-model failed: %v", err)
	}
	if val, ok := lastBody["decision_model"]; !ok || val != "" {
		t.Fatalf("expected explicit empty decision_model on clear, got %+v", lastBody)
	}

	out.Reset()
	err = Run(context.Background(), []string{
		"ai", "set", "--api-url", server.URL, "--key", "engine-admin-key",
		"--decision-model", "org/decision", "--clear-decision-model",
	}, strings.NewReader(""), &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--clear-decision-model") {
		t.Fatalf("expected mutual-exclusion error, got %v", err)
	}

	out.Reset()
	err = Run(context.Background(), []string{
		"ai", "test", "--api-url", server.URL, "--key", "engine-admin-key",
	}, strings.NewReader(""), &out, &errOut)
	if err != nil {
		t.Fatalf("ai test failed: %v", err)
	}
	if lastMethod != http.MethodPost || lastPath != "/v1/engine/settings/ai/test" {
		t.Fatalf("unexpected test request %s %s", lastMethod, lastPath)
	}
	if !strings.Contains(out.String(), "AI gateway answered") || !strings.Contains(out.String(), "mTLS") {
		t.Fatalf("unexpected test output: %s", out.String())
	}

	out.Reset()
	err = Run(context.Background(), []string{
		"ai", "reset", "--api-url", server.URL, "--key", "engine-admin-key",
	}, strings.NewReader(""), &out, &errOut)
	if err != nil {
		t.Fatalf("ai reset failed: %v", err)
	}
	if lastMethod != http.MethodDelete || lastPath != "/v1/engine/settings/ai" {
		t.Fatalf("unexpected reset request %s %s", lastMethod, lastPath)
	}

	// Reads are GraphQL, the same query the dashboard's AI tab uses.
	out.Reset()
	err = Run(context.Background(), []string{
		"ai", "status", "--api-url", server.URL, "--key", "engine-admin-key", "--json",
	}, strings.NewReader(""), &out, &errOut)
	if err != nil {
		t.Fatalf("ai status failed: %v", err)
	}
	if lastMethod != http.MethodPost || lastPath != "/graphql" || !strings.Contains(fmt.Sprint(lastBody["query"]), "aiSettings") {
		t.Fatalf("unexpected status request %s %s %v", lastMethod, lastPath, lastBody)
	}
	if !strings.Contains(out.String(), `"org/model"`) || strings.Contains(out.String(), "aiSettings") {
		t.Fatalf("unexpected status output: %s", out.String())
	}
}
