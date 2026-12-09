package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTeamsListHumanJSONAndIncludeDeleted(t *testing.T) {
	var lastQuery string
	var lastVars map[string]any
	var lastAPIKey string
	var teamsPayload []map[string]any

	server := setup(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/proxy/graphql", r.URL.Path)
		lastAPIKey = r.Header.Get("X-API-Key")
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		lastQuery = req.Query
		lastVars = req.Variables
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"teams": teamsPayload},
		})
	})

	teamsPayload = []map[string]any{
		{"id": "t-1", "name": "Default", "slug": "default", "description": "Default team", "isDefault": true, "deleted": false},
		{"id": "t-2", "name": "Payments", "slug": "payments", "description": nil, "isDefault": false, "deleted": false},
	}

	// Human table output (default includeDeleted=false).
	out, err := invoke(t, "", "teams", "list")
	require.NoError(t, err)
	require.Contains(t, lastQuery, "teams(includeDeleted: $includeDeleted)")
	require.Equal(t, false, lastVars["includeDeleted"])
	require.Regexp(t, `NAME\s+SLUG\s+DEFAULT\s+STATUS`, out)
	require.Regexp(t, `Default\s+default\s+yes\s+active`, out)
	require.Regexp(t, `Payments\s+payments\s+-\s+active`, out)

	// --include-deleted with --json and global/flag overrides.
	teamsPayload = append(teamsPayload, map[string]any{
		"id": "t-3", "name": "Legacy", "slug": "legacy", "description": "Old team", "isDefault": false, "deleted": true,
	})
	out, err = invoke(t, "", "--api-url", server+"/proxy", "--key", "admin-key", "teams", "list", "--include-deleted", "--json")
	require.NoError(t, err)
	require.Equal(t, "admin-key", lastAPIKey)
	require.Equal(t, true, lastVars["includeDeleted"])

	var parsed struct {
		Teams []teamDTO `json:"teams"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &parsed))
	require.Len(t, parsed.Teams, 3)
	require.Equal(t, "t-1", parsed.Teams[0].ID)
	require.True(t, parsed.Teams[0].IsDefault)
	require.Equal(t, "payments", parsed.Teams[1].Slug)
	require.Nil(t, parsed.Teams[1].Description)
	require.True(t, parsed.Teams[2].Deleted)

	// Human output shows deleted status when --include-deleted returns deleted teams.
	out, err = invoke(t, "", "teams", "list", "--include-deleted")
	require.NoError(t, err)
	require.Regexp(t, `Legacy\s+legacy\s+-\s+deleted`, out)

	// Empty list handling in human and JSON modes.
	teamsPayload = []map[string]any{}
	out, err = invoke(t, "", "teams", "list")
	require.NoError(t, err)
	require.Contains(t, out, "No teams found.")

	out, err = invoke(t, "", "teams", "list", "--json")
	require.NoError(t, err)
	require.JSONEq(t, `{"teams":[]}`, out)
}

func TestTeamsHelpAndValidationMakeNoRequests(t *testing.T) {
	hits := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) { hits++ })

	for _, args := range [][]string{{"teams"}, {"teams", "help"}, {"teams", "--help"}} {
		out, err := invoke(t, "", args...)
		require.NoError(t, err, args)
		require.Contains(t, out, "threadify teams list")
	}

	_, stderr, err := invokeWithStderr(t, "", "teams", "list", "--help")
	require.NoError(t, err)
	require.Contains(t, stderr, "threadify teams list")

	for _, args := range [][]string{
		{"teams", "unknown"},
		{"teams", "unknown", "--bogus-flag"},
		{"teams", "list", "extra-arg"},
		{"teams", "list", "--timeout", "0s"},
	} {
		_, err := invoke(t, "", args...)
		require.Error(t, err, args)
		if len(args) >= 2 && args[1] == "unknown" {
			require.ErrorContains(t, err, `unknown teams subcommand "unknown"`)
		}
	}
	require.Zero(t, hits)
}

func TestGlobalFlagsBeforeBareTeamsRouteToList(t *testing.T) {
	var lastAPIKey string
	var hits int
	server := setup(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
		lastAPIKey = r.Header.Get("X-API-Key")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"teams": []map[string]any{
					{"id": "t-1", "name": "Default", "slug": "default", "isDefault": true, "deleted": false},
				},
			},
		})
	})

	out, err := invoke(t, "", "--api-url", server+"/proxy", "--key", "global-key", "teams")
	require.NoError(t, err)
	require.Equal(t, 1, hits)
	require.Equal(t, "global-key", lastAPIKey)
	require.Regexp(t, `Default\s+default\s+yes\s+active`, out)

	out, err = invoke(t, "", "--api-url", server+"/proxy", "--key", "global-key-2", "teams", "--json")
	require.NoError(t, err)
	require.Equal(t, 2, hits)
	require.Equal(t, "global-key-2", lastAPIKey)
	require.Contains(t, out, `"slug": "default"`)

	out, err = invoke(t, "", "teams", "--json")
	require.NoError(t, err)
	require.Equal(t, 3, hits)
	require.Contains(t, out, `"slug": "default"`)
}

func TestWhoamiPassesThroughTeamFields(t *testing.T) {
	server := setup(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/proxy/auth/cli/whoami", r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user": map[string]any{
				"id":             "user-1",
				"company_id":     "comp-1",
				"email":          "alice@example.com",
				"principal_type": "user",
				"team_id":        "team-1",
				"team": map[string]any{
					"id":         "team-1",
					"name":       "Payments",
					"slug":       "payments",
					"is_default": false,
				},
			},
			"expires_at": nil,
		})
	})

	out, err := invoke(t, "", "whoami", "--json")
	require.NoError(t, err)

	var resp map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &resp))
	require.Equal(t, "THREADIFY_API_KEY", resp["local_credential_source"])
	require.Equal(t, server+"/proxy", resp["api_url"])
	user := resp["user"].(map[string]any)
	require.Equal(t, "team-1", user["team_id"])
	team := user["team"].(map[string]any)
	require.Equal(t, "payments", team["slug"])
	require.Equal(t, "Payments", team["name"])
	require.Equal(t, false, team["is_default"])
}

func TestRuleSyncTeamFlagSingleFileAndFolder(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("THREADIFY_API_URL", "")

	var syncBodies []map[string]any
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		reply := func(data any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": data}) }
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/graphql":
			var req struct {
				Query string `json:"query"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			switch {
			case strings.Contains(req.Query, "rulesSdk"):
				reply(map[string]any{"rulesSdk": map[string]string{"types": testRuleTypes, "etag": "e"}})
			case strings.Contains(req.Query, "query Rulebooks"):
				reply(map[string]any{"rulebooks": map[string]any{"totalCount": 0, "items": []any{}}})
			default:
				t.Fatalf("unexpected GraphQL query: %s", req.Query)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/v1/rulebooks/sync":
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			syncBodies = append(syncBodies, body)
			comp, err := compileRulebookSource(body["source"].(string), "x.rulebook.ts")
			require.NoError(t, err)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"contract": map[string]any{"id": comp.Name, "name": comp.Name, "latestVersion": 1},
				"version":  map[string]any{"id": "v1", "version": 1, "status": "draft", "contractName": comp.Name},
				"created":  true,
			})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	})

	require.NoError(t, os.MkdirAll(defaultRulebooksDir, 0o755))
	paymentsFile := filepath.Join(defaultRulebooksDir, "payments.rulebook.ts")
	checkoutFile := filepath.Join(defaultRulebooksDir, "checkout.rulebook.ts")
	require.NoError(t, os.WriteFile(paymentsFile, []byte(rulebookTS("payments", "a")), 0o644))
	require.NoError(t, os.WriteFile(checkoutFile, []byte(rulebookTS("checkout", "b", "payments")), 0o644))

	// 1. Single-file sync with --team before file path.
	_, err := invoke(t, "", "rule", "sync", "--team", "payments", paymentsFile)
	require.NoError(t, err)
	require.Len(t, syncBodies, 1)
	require.Equal(t, "payments", syncBodies[0]["team"])

	// 2. Single-file sync with --team after file path (whitespace trimmed).
	syncBodies = nil
	_, err = invoke(t, "", "rule", "sync", paymentsFile, "--team", "  payments  ")
	require.NoError(t, err)
	require.Len(t, syncBodies, 1)
	require.Equal(t, "payments", syncBodies[0]["team"])

	// 3. Single-file sync without --team omits "team" from payload.
	syncBodies = nil
	_, err = invoke(t, "", "rule", "sync", paymentsFile)
	require.NoError(t, err)
	require.Len(t, syncBodies, 1)
	_, hasTeam := syncBodies[0]["team"]
	require.False(t, hasTeam)

	// 4. Folder sync threads --team into every synced rulebook.
	syncBodies = nil
	_, err = invoke(t, "", "rule", "sync", "--team", "payments", "--y", defaultRulebooksDir)
	require.NoError(t, err)
	require.Len(t, syncBodies, 2)
	for _, body := range syncBodies {
		require.Equal(t, "payments", body["team"])
	}

	// 5. Folder sync without --team omits "team".
	syncBodies = nil
	_, err = invoke(t, "", "rule", "sync", "--y", defaultRulebooksDir)
	require.NoError(t, err)
	require.Len(t, syncBodies, 2)
	for _, body := range syncBodies {
		_, hasTeam := body["team"]
		require.False(t, hasTeam)
	}
}

func TestHelpDocumentsTeamsAndRuleSyncTeamFlag(t *testing.T) {
	out, err := invoke(t, "", "help", "all")
	require.NoError(t, err)
	require.Contains(t, out, "threadify teams list")
	require.Contains(t, out, "--team <slug>")
	require.Contains(t, out, "[--team TEAM]")

	out, err = invoke(t, "", "rule", "help")
	require.NoError(t, err)
	require.Contains(t, out, "--team <slug>")
}
