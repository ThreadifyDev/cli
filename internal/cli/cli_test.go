package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

func setup(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("THREADIFY_CLI_CONFIG", filepath.Join(t.TempDir(), "cli.yaml"))
	t.Setenv("THREADIFY_ENGINE_URL", server.URL+"/proxy")
	t.Setenv("THREADIFY_API_KEY", "test-private-key")
	return server.URL
}
func invoke(t *testing.T, input string, args ...string) (string, error) {
	t.Helper()
	var output, stderr bytes.Buffer
	err := Run(context.Background(), args, strings.NewReader(input), &output, &stderr)
	return output.String(), err
}

func TestContractsAndProfileWrites(t *testing.T) {
	var method, path, content string
	var data []byte
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "test-private-key", r.Header.Get("X-API-Key"))
		method, path, content = r.Method, r.URL.Path, r.Header.Get("Content-Type")
		data, _ = io.ReadAll(r.Body)
		fmt.Fprint(w, `{"id":"created"}`)
	})
	for _, action := range []string{"create", "preview", "update"} {
		args := []string{"contracts", action, "--file", "-"}
		if action == "update" {
			args = append(args, "--id", "contract-123")
		}
		_, err := invoke(t, "name: example\n", args...)
		require.NoError(t, err)
		require.Equal(t, "application/yaml", content)
		require.Equal(t, "name: example\n", string(data))
		if action == "update" {
			require.Equal(t, "PUT", method)
			require.Equal(t, "/proxy/v1/contracts/contract-123", path)
		} else {
			require.Equal(t, "POST", method)
		}
	}
	_, err := invoke(t, "name: Customers\ntype: [customer_id]\n", "profile-types", "create", "--file", "-")
	require.NoError(t, err)
	require.Equal(t, "/proxy/v1/entity-profile-types", path)
	require.JSONEq(t, `{"name":"Customers","type":["customer_id"]}`, string(data))
}

func TestGraphQLVariablesAndVerificationExit(t *testing.T) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/proxy/graphql", r.URL.Path)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		fmt.Fprint(w, `{"data":{"verifyThreadIntegrity":{"verified":false,"error":"broken"}}}`)
	})
	_, err := invoke(t, "", "threads", "find", "--ref-key", "order_id", "--ref-value", `quote"value`)
	require.NoError(t, err)
	require.Equal(t, `quote"value`, body.Variables["value"])
	require.NotContains(t, body.Query, `quote"value`)
	output, err := invoke(t, "", "threads", "verify", "--id", "123")
	require.ErrorContains(t, err, "integrity verification failed")
	require.Contains(t, output, `"verified": false`)
}

func TestRequestFailuresAndRedirectProtection(t *testing.T) {
	hits := 0
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer destination.Close()
	response := "redirect"
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch response {
		case "redirect":
			http.Redirect(w, r, destination.URL, 307)
		case "graphql":
			fmt.Fprint(w, `{"errors":[{"message":"test-private-key denied"}]}`)
		case "http":
			http.Error(w, "test-private-key denied", 403)
		default:
			fmt.Fprint(w, "not JSON")
		}
	})
	for _, mode := range []string{"redirect", "graphql", "http", "invalid"} {
		response = mode
		_, err := invoke(t, "", "profile-types", "list")
		require.Error(t, err)
		require.NotContains(t, err.Error(), "test-private-key")
	}
	require.Zero(t, hits)
}

func TestConfigPermissionsAndEndpointCredentialIsolation(t *testing.T) {
	server := setup(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"data":{"entityProfileTypes":[]}}`) })
	t.Setenv("THREADIFY_ENGINE_URL", "")
	t.Setenv("THREADIFY_API_KEY", "")
	output, err := invoke(t, "secret-from-stdin\n", "config", "set", "--engine-url", server+"/proxy/", "--api-key-stdin")
	require.NoError(t, err)
	require.NotContains(t, output, "secret-from-stdin")
	info, err := os.Stat(configPath())
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	_, err = invoke(t, "", "profile-types", "list")
	require.NoError(t, err)
	_, err = invoke(t, "", "profile-types", "list", "--engine-url", "https://another.example")
	require.ErrorContains(t, err, "API_KEY")
	_, err = invoke(t, "", "config", "set", "--engine-url", "https://another.example")
	require.NoError(t, err)
	cfg, err := readConfig()
	require.NoError(t, err)
	require.Empty(t, cfg.APIKey)
}

func TestSkillInstallCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, "custom-codex"))
	t.Setenv("THREADIFY_CLI_CONFIG", filepath.Join(t.TempDir(), "invalid.yaml"))
	require.NoError(t, os.WriteFile(os.Getenv("THREADIFY_CLI_CONFIG"), []byte("not: [valid"), 0600))

	output, err := invoke(t, "", "skills", "install", "--agent", "codex")
	require.NoError(t, err, "local skill installation must not load Engine configuration")
	var result skillInstallResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	require.Equal(t, "user", result.Scope)
	require.Equal(t, "installed", result.Installations[0].Status)
	require.FileExists(t, filepath.Join(home, "custom-codex", "skills", "threadify-cli", "SKILL.md"))
}

func TestInstallBundledSkillForAllAgents(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex-home"))

	result, err := installBundledSkillAt("all", false, false, home, project)
	require.NoError(t, err)
	require.Len(t, result.Installations, 4)
	for _, installation := range result.Installations {
		require.Equal(t, "installed", installation.Status)
		data, readErr := os.ReadFile(filepath.Join(installation.Path, "SKILL.md"))
		require.NoError(t, readErr)
		require.Contains(t, string(data), "name: threadify-cli")
		require.FileExists(t, filepath.Join(installation.Path, "references", "contracts.md"))
		require.FileExists(t, filepath.Join(installation.Path, "references", "entity-profiles.md"))
	}

	result, err = installBundledSkillAt("all", false, false, home, project)
	require.NoError(t, err)
	for _, installation := range result.Installations {
		require.Equal(t, "unchanged", installation.Status)
	}

	claudeSkill := filepath.Join(home, ".claude", "skills", "threadify-cli", "SKILL.md")
	require.NoError(t, os.WriteFile(claudeSkill, []byte("locally edited"), 0644))
	_, err = installBundledSkillAt("claude", false, false, home, project)
	require.ErrorContains(t, err, "--force")
	result, err = installBundledSkillAt("claude", false, true, home, project)
	require.NoError(t, err)
	require.Equal(t, "replaced", result.Installations[0].Status)
}

func TestProjectSkillTargetsAndRootDiscovery(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, ".git"), 0755))
	nested := filepath.Join(root, "packages", "service")
	require.NoError(t, os.MkdirAll(nested, 0755))
	require.Equal(t, root, findProjectRoot(nested))

	expected := map[string]string{
		"claude":  filepath.Join(root, ".claude", "skills", "threadify-cli"),
		"codex":   filepath.Join(root, ".agents", "skills", "threadify-cli"),
		"copilot": filepath.Join(root, ".github", "skills", "threadify-cli"),
		"cursor":  filepath.Join(root, ".cursor", "skills", "threadify-cli"),
	}
	for agent, target := range expected {
		result, err := installBundledSkillAt(agent, true, false, t.TempDir(), root)
		require.NoError(t, err, agent)
		require.Equal(t, target, result.Installations[0].Path)
		require.FileExists(t, filepath.Join(target, "SKILL.md"))
	}
}

func TestBadArgumentsMakeNoRequests(t *testing.T) {
	hits := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) { hits++ })
	for _, args := range [][]string{
		{"contracts", "delete", "--id", "123"}, {"contracts", "create"}, {"contracts", "list", "--refs", "{}"}, {"threads", "find"}, {"threads", "start", "--refs", "null"}, {"threads", "start", "--tags", "null"}, {"profiles", "get"}, {"profiles", "list", "--type", "Customer", "--limit", "0"}, {"contracts", "list", "--engine-url", "https://host/path?key=secret"}, {"threads", "get", "--id", "123", "--timeout", "0s"}, {"skills", "install"}, {"skills", "install", "--agent", "chatgpt"}, {"skills", "install", "--agent", "codex", "--project", "--user"}, {"unknown", "list"},
	} {
		_, err := invoke(t, "", args...)
		require.Error(t, err, args)
	}
	require.Zero(t, hits)
}

func TestWebSocketAuthenticationAndNotificationFiltering(t *testing.T) {
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/proxy/threads", r.URL.Path)
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		require.NoError(t, err)
		defer conn.Close()
		var connect map[string]any
		require.NoError(t, conn.ReadJSON(&connect))
		require.Equal(t, "test-private-key", connect["apiKey"])
		require.NoError(t, conn.WriteJSON(map[string]any{"action": "connect", "status": "success"}))
		var command map[string]any
		require.NoError(t, conn.ReadJSON(&command))
		require.Equal(t, "startThread", command["action"])
		require.Equal(t, "ORD-1001", command["refs"].(map[string]any)["order_id"])
		require.NoError(t, conn.WriteJSON(map[string]any{"action": "notification"}))
		require.NoError(t, conn.WriteJSON(map[string]any{"action": "startThread", "status": "success", "threadId": "123"}))
	})
	output, err := invoke(t, "", "threads", "start", "--refs", `{"order_id":"ORD-1001"}`)
	require.NoError(t, err)
	require.Contains(t, output, `"threadId": "123"`)
}

func TestWebSocketTimeoutAndFailure(t *testing.T) {
	for _, mode := range []string{"error", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			setup(t, func(w http.ResponseWriter, r *http.Request) {
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				require.NoError(t, err)
				defer conn.Close()
				var message any
				_ = conn.ReadJSON(&message)
				if mode == "error" {
					_ = conn.WriteJSON(map[string]any{"action": "connect", "status": "error", "message": "denied"})
				} else {
					time.Sleep(100 * time.Millisecond)
				}
			})
			_, err := invoke(t, "", "threads", "start", "--timeout", "50ms")
			require.Error(t, err)
		})
	}
}

func TestBrowserLoginAndLogout(t *testing.T) {
	pollCount := 0
	revoked := 0
	var hash string
	server := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/proxy/auth/cli/start":
			require.Empty(t, r.Header.Get("X-API-Key"))
			var body map[string]string
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			hash = body["credential_hash"]
			require.Len(t, hash, 64)
			json.NewEncoder(w).Encode(map[string]any{"transaction_id": "transaction", "poll_token": "poll", "verification_url": "https://ui.example/login#browser-token", "expires_at": time.Now().Add(time.Minute)})
		case "/proxy/auth/cli/poll":
			require.Empty(t, r.Header.Get("X-API-Key"))
			pollCount++
			json.NewEncoder(w).Encode(map[string]any{"status": "authenticated", "credential_id": "credential", "expires_at": time.Now().Add(time.Hour)})
		case "/proxy/auth/cli/revoke":
			require.True(t, strings.HasPrefix(r.Header.Get("X-API-Key"), "tfcli_"))
			revoked++
			fmt.Fprint(w, `{"revoked":true}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	output, err := invoke(t, "", "--api-url", server+"/proxy", "login", "--no-browser")
	require.NoError(t, err)
	require.Contains(t, output, "Signed in")
	require.Equal(t, 1, pollCount)
	cfg, err := readConfig()
	require.NoError(t, err)
	require.Equal(t, "credential", cfg.CredentialID)
	require.NotContains(t, output, cfg.APIKey)
	// Logout ignores an unrelated ambient URL/key and revokes the saved login.
	t.Setenv("THREADIFY_API_URL", "https://unrelated.example")
	_, err = invoke(t, "", "logout")
	require.NoError(t, err)
	require.Equal(t, 1, revoked)
	cfg, err = readConfig()
	require.NoError(t, err)
	require.Empty(t, cfg.APIKey)
	require.Equal(t, server+"/proxy", cfg.EngineURL)
}

func TestKeyedThreadCreateAndResume(t *testing.T) {
	calls := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		require.NoError(t, err)
		defer conn.Close()
		var connect, command map[string]any
		require.NoError(t, conn.ReadJSON(&connect))
		require.NoError(t, conn.WriteJSON(map[string]any{"action": "connect", "status": "success"}))
		require.NoError(t, conn.ReadJSON(&command))
		require.Equal(t, "thread", command["action"])
		require.Equal(t, "order:123", command["threadKey"])
		if calls == 0 {
			require.Equal(t, "checkout:1", command["contractName"])
		} else {
			for _, field := range []string{"contractName", "label", "refs", "tags", "role"} {
				require.NotContains(t, command, field)
			}
		}
		calls++
		require.NoError(t, conn.WriteJSON(map[string]any{"action": "thread", "status": "success", "threadId": "internal", "threadKey": "order:123", "contractName": "checkout", "contractVersion": 1}))
	})
	output, err := invoke(t, "", "threads", "resolve", "--thread-key", " order:123 ", "--contract", "checkout:1", "--label", "Order")
	require.NoError(t, err)
	require.Contains(t, output, `"threadId": "internal"`)
	output, err = invoke(t, "", "threads", "resolve", "--thread-key", "order:123")
	require.NoError(t, err)
	require.Contains(t, output, `"contractVersion": 1`)
	require.Equal(t, 2, calls)
}

func TestInvalidThreadKeysMakeNoRequests(t *testing.T) {
	hits := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) { hits++ })
	for _, key := range []string{"", " ", strings.Repeat("é", 513)} {
		_, err := invoke(t, "", "threads", "resolve", "--thread-key", key)
		require.ErrorContains(t, err, "--thread-key")
	}
	require.Zero(t, hits)
}
