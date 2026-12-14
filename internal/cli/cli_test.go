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

func TestRulebooksAndProfileWrites(t *testing.T) {
	var method, path, content string
	var data []byte
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "test-private-key", r.Header.Get("X-API-Key"))
		method, path, content = r.Method, r.URL.Path, r.Header.Get("Content-Type")
		data, _ = io.ReadAll(r.Body)
		fmt.Fprint(w, `{"id":"created"}`)
	})
	for _, action := range []string{"create", "update"} {
		args := []string{"rulebooks", action, "--file", "-"}
		if action == "update" {
			args = append(args, "--id", "rulebook-123")
		}
		_, err := invoke(t, "name: example\n", args...)
		require.NoError(t, err)
		require.Equal(t, "application/yaml", content)
		require.Equal(t, "name: example\n", string(data))
		if action == "update" {
			require.Equal(t, "PUT", method)
			require.Equal(t, "/proxy/v1/rulebooks/rulebook-123", path)
		} else {
			require.Equal(t, "POST", method)
		}
	}
	_, err := invoke(t, "", "profiles", "create", "--type-id", "type-1", "--ref-value", "CUST-001", "--name", "Jane Doe")
	require.NoError(t, err)
	require.Equal(t, "PUT", method)
	require.Equal(t, "/proxy/v1/entity-profiles", path)
	require.Equal(t, "application/json", content)
	require.JSONEq(t, `{"type_id":"type-1","ref_value":"CUST-001","name":"Jane Doe"}`, string(data))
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
	output, err := invoke(t, "", "threads", "verify", "--id", "123", "--json")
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
		_, err := invoke(t, "", "profiles", "list", "--type", "Customers")
		require.Error(t, err)
		require.NotContains(t, err.Error(), "test-private-key")
	}
	require.Zero(t, hits)
}

func TestConfigPermissionsAndEndpointCredentialIsolation(t *testing.T) {
	server := setup(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":{"entityProfilesByType":{"totalCount":0,"items":[]}}}`)
	})
	t.Setenv("THREADIFY_ENGINE_URL", "")
	t.Setenv("THREADIFY_API_KEY", "")
	output, err := invoke(t, "secret-from-stdin\n", "config", "set", "--engine-url", server+"/proxy/", "--api-key-stdin")
	require.NoError(t, err)
	require.NotContains(t, output, "secret-from-stdin")
	info, err := os.Stat(configPath())
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	_, err = invoke(t, "", "profiles", "list", "--type", "Customers")
	require.NoError(t, err)
	_, err = invoke(t, "", "profiles", "list", "--type", "Customers", "--engine-url", "https://another.example")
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

	output, err := invoke(t, "", "skills", "install", "--agent", "codex", "--json")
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
		for _, ref := range []string{"instrumentation", "rulebooks", "entity-profiles", "jobs", "webhooks"} {
			require.FileExists(t, filepath.Join(installation.Path, "references", ref+".md"))
		}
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
		{"rulebooks", "delete", "--id", "123"}, {"rulebooks", "create"}, {"rulebooks", "list", "--refs", "{}"}, {"threads", "find"}, {"threads", "start", "--refs", "null"}, {"threads", "start", "--tags", "null"}, {"profiles", "get"}, {"profiles", "list", "--type", "Customer", "--limit", "0"}, {"rulebooks", "list", "--engine-url", "https://host/path?key=secret"}, {"threads", "get", "--id", "123", "--timeout", "0s"}, {"skills", "install"}, {"skills", "install", "--agent", "chatgpt"}, {"skills", "install", "--agent", "codex", "--project", "--user"}, {"profile-types", "list"}, {"profile-types", "create", "--file", "-"}, {"unknown", "list"},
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
	output, err := invoke(t, "", "threads", "start", "--refs", `{"order_id":"ORD-1001"}`, "--json")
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
			require.Equal(t, "checkout:1", command["rulebookName"])
		} else {
			for _, field := range []string{"rulebookName", "label", "refs", "tags", "role"} {
				require.NotContains(t, command, field)
			}
		}
		calls++
		require.NoError(t, conn.WriteJSON(map[string]any{"action": "thread", "status": "success", "threadId": "internal", "threadKey": "order:123", "rulebookName": "checkout", "rulebookVersion": 1}))
	})
	output, err := invoke(t, "", "threads", "resolve", "--thread-key", " order:123 ", "--rulebook", "checkout:1", "--label", "Order", "--json")
	require.NoError(t, err)
	require.Contains(t, output, `"threadId": "internal"`)
	output, err = invoke(t, "", "threads", "resolve", "--thread-key", "order:123", "--json")
	require.NoError(t, err)
	require.Contains(t, output, `"rulebookVersion": 1`)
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

func invokeWithStderr(t *testing.T, input string, args ...string) (string, string, error) {
	t.Helper()
	var output, stderr bytes.Buffer
	err := Run(context.Background(), args, strings.NewReader(input), &output, &stderr)
	return output.String(), stderr.String(), err
}

func TestThreadsDeleteValidationMakesNoRequests(t *testing.T) {
	hits := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) { hits++ })
	for _, args := range [][]string{
		{"threads", "delete"},
		{"threads", "delete", "--dry-run"},
		{"threads", "delete", "--id", "t1", "--status", "completed"},
		{"threads", "delete", "--id", "t1", "--all"},
		{"threads", "delete", "--version", "2"},
		{"threads", "delete", "--ref", "missing-equals"},
		{"threads", "delete", "--ref", "=value"},
		{"threads", "delete", "--ref", "   =value"},
		{"threads", "delete", "--status", "completed", "extra-arg"},
	} {
		_, err := invoke(t, "", args...)
		require.Error(t, err, args)
	}
	require.Zero(t, hits)
}

func TestThreadsDeleteDryRunAndFilterMapping(t *testing.T) {
	var seen []map[string]any
	server := setup(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "POST", r.Method)
		require.Equal(t, "/proxy/v1/threads/delete", r.URL.Path)
		require.Equal(t, "flag-key", r.Header.Get("X-API-Key"))
		var payload map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
		seen = append(seen, payload)
		json.NewEncoder(w).Encode(deleteThreadsResponse{
			Matched:        5,
			SkippedRunning: 2,
			Remaining:      3,
		})
	})

	output, err := invoke(t, "",
		"--api-url", server+"/proxy", "--key", "flag-key", "--timeout", "10s",
		"threads", "delete",
		"--rulebook", "orders",
		"--version", "3",
		"--status", "failed",
		"--tag", "vip", "--tag", "eu",
		"--ref", "order_id=ORD-1", "--ref", "region=us=east",
		"--ref-key", "customer_id",
		"--ref-value", "C-9",
		"--before", "2026-01-02T00:00:00Z",
		"--after", "2026-01-01T00:00:00Z",
		"--completed-before", "2026-01-03T00:00:00Z",
		"--completed-after", "2026-01-02T12:00:00Z",
		"--team", "payments",
		"--dry-run",
	)
	require.NoError(t, err)
	require.Len(t, seen, 1)
	require.Equal(t, true, seen[0]["dryRun"])
	require.Equal(t, false, seen[0]["includeRunning"])
	filter := seen[0]["filter"].(map[string]any)
	require.Equal(t, "orders", filter["rulebookName"])
	require.EqualValues(t, 3, filter["rulebookVersion"])
	require.Equal(t, "failed", filter["status"])
	require.Equal(t, []any{"vip", "eu"}, filter["tags"])
	require.Equal(t, map[string]any{"order_id": "ORD-1", "region": "us=east"}, filter["refs"])
	require.Equal(t, "customer_id", filter["refKey"])
	require.Equal(t, "C-9", filter["refValue"])
	require.Equal(t, "2026-01-02T00:00:00Z", filter["startedBefore"])
	require.Equal(t, "2026-01-01T00:00:00Z", filter["startedAfter"])
	require.Equal(t, "2026-01-03T00:00:00Z", filter["completedBefore"])
	require.Equal(t, "2026-01-02T12:00:00Z", filter["completedAfter"])
	require.Equal(t, "payments", filter["team"])

	var resp deleteThreadsResponse
	require.NoError(t, json.Unmarshal([]byte(output), &resp))
	require.Equal(t, deleteThreadsResponse{Matched: 5, SkippedRunning: 2, Remaining: 3}, resp)
}

func TestThreadsDeleteConfirmationAndAllTypedPrompt(t *testing.T) {
	t.Run("declined prompt cancels without deleting", func(t *testing.T) {
		for _, input := range []string{"", "n\n", "no\n"} {
			calls := 0
			setup(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				var req deleteThreadsPayload
				require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				require.True(t, req.DryRun)
				json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 2, Remaining: 2})
			})
			_, stderr, err := invokeWithStderr(t, input, "threads", "delete", "--id", "t1", "--id", "t2")
			require.ErrorContains(t, err, "cancelled")
			require.Contains(t, stderr, "Matched 2 thread(s); 2 eligible to delete.")
			require.Equal(t, 1, calls)
		}
	})

	t.Run("confirmed with y deletes", func(t *testing.T) {
		var dryRuns []bool
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			var req deleteThreadsPayload
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			dryRuns = append(dryRuns, req.DryRun)
			if req.DryRun {
				json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 2, SkippedRunning: 1, Remaining: 1})
				return
			}
			json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 2, Deleted: 1, SkippedRunning: 1, Remaining: 0})
		})
		output, stderr, err := invokeWithStderr(t, "y\n", "threads", "delete", "--id", "t1", "--id", "t2")
		require.NoError(t, err)
		require.Equal(t, []bool{true, false}, dryRuns)
		require.Contains(t, stderr, "Skipped 1 running thread(s)")
		var resp deleteThreadsResponse
		require.NoError(t, json.Unmarshal([]byte(output), &resp))
		require.Equal(t, 1, resp.Deleted)
	})

	t.Run("all without filters rejects y and accepts delete or count", func(t *testing.T) {
		calls := 0
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			var payload map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
			require.Equal(t, map[string]any{}, payload["filter"])
			if payload["dryRun"] == true {
				json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 4, Remaining: 4})
				return
			}
			json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 4, Deleted: 4, Remaining: 0})
		})

		_, _, err := invokeWithStderr(t, "y\n", "threads", "delete", "--all")
		require.ErrorContains(t, err, "cancelled")
		require.Equal(t, 1, calls)

		calls = 0
		output, stderr, err := invokeWithStderr(t, "delete\n", "threads", "delete", "--all")
		require.NoError(t, err)
		require.Contains(t, stderr, `Type "delete" or 4`)
		require.Equal(t, 2, calls)
		require.Contains(t, output, `"deleted": 4`)

		calls = 0
		output, _, err = invokeWithStderr(t, "4", "threads", "delete", "--all")
		require.NoError(t, err)
		require.Equal(t, 2, calls)
		require.Contains(t, output, `"deleted": 4`)
	})

	t.Run("remaining zero skips confirmation and execution", func(t *testing.T) {
		calls := 0
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 1, SkippedRunning: 1, Remaining: 0})
		})
		output, stderr, err := invokeWithStderr(t, "", "threads", "delete", "--status", "active")
		require.NoError(t, err)
		require.Empty(t, stderr)
		require.Equal(t, 1, calls)
		require.Contains(t, output, `"skippedRunning": 1`)
	})
}

func TestThreadsDeleteBatchLoopAndIncludeRunning(t *testing.T) {
	call := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		var req deleteThreadsPayload
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		require.True(t, req.IncludeRunning)
		call++
		switch call {
		case 1:
			require.True(t, req.DryRun)
			json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 150, Remaining: 150})
		case 2:
			require.False(t, req.DryRun)
			json.NewEncoder(w).Encode(deleteThreadsResponse{
				Matched:        150,
				Deleted:        100,
				DeletedRunning: 12,
				SkippedRunning: 0,
				Remaining:      50,
			})
		case 3:
			require.False(t, req.DryRun)
			json.NewEncoder(w).Encode(deleteThreadsResponse{
				Matched:        50,
				Deleted:        50,
				DeletedRunning: 5,
				SkippedRunning: 1,
				Remaining:      0,
			})
		default:
			t.Fatalf("unexpected call %d", call)
		}
	})

	output, stderr, err := invokeWithStderr(t, "", "threads", "delete", "--status", "active", "--include-running", "--yes")
	require.NoError(t, err)
	require.Empty(t, stderr)
	require.Equal(t, 3, call)
	var summary deleteThreadsResponse
	require.NoError(t, json.Unmarshal([]byte(output), &summary))
	require.Equal(t, deleteThreadsResponse{
		Matched:        150,
		Deleted:        150,
		DeletedRunning: 17,
		SkippedRunning: 1,
		Remaining:      0,
	}, summary)

	// Verify --include-running without --yes warns with the exact running count.
	call = 0
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		call++
		json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 3, Running: 2, Remaining: 3})
	})
	_, stderr, err = invokeWithStderr(t, "n\n", "threads", "delete", "--id", "t1", "--include-running")
	require.ErrorContains(t, err, "cancelled")
	require.Contains(t, stderr, "Warning: 2 running thread(s) will be cancelled first.")
	require.Equal(t, 1, call)
}

func TestThreadsCloseRESTAnd403WebSocketFallback(t *testing.T) {
	t.Run("REST 200 with reason and default status", func(t *testing.T) {
		var method, path string
		var body map[string]any
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			method, path = r.Method, r.URL.EscapedPath()
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			json.NewEncoder(w).Encode(map[string]any{"threadId": "thr/1", "status": body["status"]})
		})
		output, err := invoke(t, "", "threads", "close", "--id", "thr/1", "--reason", "stuck job", "--json")
		require.NoError(t, err)
		require.Equal(t, "POST", method)
		require.Equal(t, "/proxy/v1/threads/thr%2F1/end", path)
		require.Equal(t, "cancelled", body["status"])
		require.Equal(t, "stuck job", body["reason"])
		require.Contains(t, output, `"status": "cancelled"`)
	})

	t.Run("HTTP 403 falls back to WebSocket threadEnd", func(t *testing.T) {
		restCalls := 0
		wsCalls := 0
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/proxy/v1/threads/thr-2/end" {
				restCalls++
				http.Error(w, "missing thread.end permission", http.StatusForbidden)
				return
			}
			require.Equal(t, "/proxy/threads", r.URL.Path)
			wsCalls++
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			require.NoError(t, err)
			defer conn.Close()
			var connect, command map[string]any
			require.NoError(t, conn.ReadJSON(&connect))
			require.NoError(t, conn.WriteJSON(map[string]any{"action": "connect", "status": "success"}))
			require.NoError(t, conn.ReadJSON(&command))
			require.Equal(t, "threadEnd", command["action"])
			require.Equal(t, "thr-2", command["threadId"])
			require.Equal(t, "completed", command["status"])
			require.Equal(t, "done", command["reason"])
			require.NoError(t, conn.WriteJSON(map[string]any{"action": "threadEnd", "status": "success", "threadId": "thr-2"}))
		})
		output, err := invoke(t, "", "threads", "close", "--id", "thr-2", "--status", "completed", "--reason", "done", "--json")
		require.NoError(t, err)
		require.Equal(t, 1, restCalls)
		require.Equal(t, 1, wsCalls)
		require.Contains(t, output, `"threadId": "thr-2"`)
	})

	t.Run("non-403 error does not fall back to WebSocket", func(t *testing.T) {
		wsCalls := 0
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/proxy/threads" {
				wsCalls++
				return
			}
			http.Error(w, "not found", http.StatusNotFound)
		})
		_, err := invoke(t, "", "threads", "close", "--id", "thr-404")
		require.ErrorContains(t, err, "Engine HTTP 404")
		require.Zero(t, wsCalls)
	})
}
