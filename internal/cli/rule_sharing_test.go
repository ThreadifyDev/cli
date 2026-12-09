package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRuleShareDeprecateDeleteAndDeprecationWarnings(t *testing.T) {
	var (
		lastShareBody      map[string]any
		lastDeprecateBody  map[string]any
		clearedDeprecation bool
		deleteBlocked      = true
		deletedID          string
		impactItems        = []map[string]any{}
	)

	workDir := t.TempDir()
	origDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(workDir))
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/proxy/graphql":
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch {
			case strings.Contains(req.Query, "rulebookSharingImpact"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{"rulebookSharingImpact": impactItems},
				})
			case strings.Contains(req.Query, "RulebookID"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{"rulebook": map[string]any{"rulebook": map[string]any{"id": "rb-uuid-1"}}},
				})
			case strings.Contains(req.Query, "rulebookTest"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"rulebookTest": map[string]any{
							"rulebook":            "refunds",
							"threadsEvaluated":    5,
							"wouldPass":           5,
							"wouldFail":           0,
							"baselineViolations":  0,
							"candidateViolations": 0,
							"newViolations":       0,
							"resolvedViolations":  0,
							"unchangedViolations": 0,
							"examples":            []any{},
							"deprecatedImports": []map[string]any{{
								"name": "payments",
								"deprecation": map[string]any{
									"message":      "Use payments-v2",
									"date":         "2027-01-31",
									"deprecatedAt": "2026-12-08T00:00:00Z",
								},
							}},
							"warnings": []string{`Imported rulebook "payments" is deprecated: Use payments-v2 (date: 2027-01-31)`},
						},
					},
				})
			case strings.Contains(req.Query, "rulesSdk"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{"rulesSdk": map[string]any{"etag": "e1", "types": "// types"}},
				})
			case strings.Contains(req.Query, "workflows("):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{"workflows": map[string]any{"totalCount": 0, "items": []any{}}},
				})
			default:
				http.Error(w, "unexpected graphql query: "+req.Query, 400)
			}

		case r.Method == "PUT" && r.URL.Path == "/proxy/v1/rulebooks/payments/sharing":
			body, _ := io.ReadAll(r.Body)
			lastShareBody = nil
			_ = json.Unmarshal(body, &lastShareBody)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sharing":           lastShareBody["sharing"],
				"sharedTeams":       lastShareBody["teams"],
				"affectedImporters": impactItems,
			})

		case r.Method == "PUT" && r.URL.Path == "/proxy/v1/rulebooks/payments/deprecation":
			body, _ := io.ReadAll(r.Body)
			lastDeprecateBody = nil
			_ = json.Unmarshal(body, &lastDeprecateBody)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"deprecation": map[string]any{
					"message": lastDeprecateBody["message"],
					"date":    lastDeprecateBody["date"],
				},
			})

		case r.Method == "DELETE" && r.URL.Path == "/proxy/v1/rulebooks/payments/deprecation":
			clearedDeprecation = true
			_ = json.NewEncoder(w).Encode(map[string]any{"deprecation": nil})

		case r.Method == "POST" && r.URL.Path == "/proxy/v1/rulebooks/sync":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"contract": map[string]any{"id": "c1", "name": "refunds", "latestVersion": 1},
				"version":  map[string]any{"id": "v1", "version": 1, "status": "draft", "sourceFormat": "code"},
				"deprecatedImports": []map[string]any{{
					"name": "payments",
					"deprecation": map[string]any{
						"message":      "Use payments-v2",
						"date":         "2027-01-31",
						"deprecatedAt": "2026-12-08T00:00:00Z",
					},
				}},
				"warnings": []string{`Imported rulebook "payments" is deprecated: Use payments-v2 (date: 2027-01-31)`},
				"created":  true,
			})

		case r.Method == "DELETE" && r.URL.Path == "/proxy/v1/contracts/rb-uuid-1":
			if deleteBlocked {
				w.WriteHeader(409)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error":   "rulebook_has_importers",
					"message": "Cannot delete rulebook while it has active importers",
					"importers": []map[string]any{{
						"name":     "refunds",
						"version":  2,
						"status":   "live",
						"teamName": "Checkout",
					}},
				})
				return
			}
			deletedID = "rb-uuid-1"
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Contract deleted successfully"})

		default:
			http.Error(w, "unexpected request: "+r.Method+" "+r.URL.Path, 404)
		}
	})

	// 1. rule share --teams a,b
	out, err := invoke(t, "", "rule", "share", "payments", "--teams", "checkout,billing")
	require.NoError(t, err)
	require.Contains(t, out, `Shared "payments" with 2 team(s).`)
	require.Equal(t, "teams", lastShareBody["sharing"])
	require.Equal(t, []any{"checkout", "billing"}, lastShareBody["teams"])

	// 2. rule share --private with affected importers: declined prompt cancels without calling PUT.
	impactItems = []map[string]any{{
		"name":    "refunds",
		"version": 2,
		"status":  "live",
		"team":    map[string]any{"id": "t-b", "name": "Checkout", "slug": "checkout"},
	}}
	lastShareBody = nil
	out, err = invoke(t, "n\n", "rule", "share", "payments", "--private")
	require.Error(t, err)
	require.Contains(t, err.Error(), "cancelled")
	require.Contains(t, out, "refunds (Checkout, v2 live, follows live)")
	require.Nil(t, lastShareBody)

	// Confirming with --yes proceeds and prints affected importers.
	out, err = invoke(t, "", "rule", "share", "payments", "--private", "--yes")
	require.NoError(t, err)
	require.Equal(t, "private", lastShareBody["sharing"])
	require.Contains(t, out, "Affected active importers (1):")

	// 3. rule deprecate --message ... --date ... and --remove
	out, err = invoke(t, "", "rule", "deprecate", "payments", "--message", "Use payments-v2", "--date", "2027-01-31")
	require.NoError(t, err)
	require.Contains(t, out, `Deprecated "payments" (2027-01-31): Use payments-v2`)
	require.Equal(t, "Use payments-v2", lastDeprecateBody["message"])
	require.Equal(t, "2027-01-31", lastDeprecateBody["date"])

	out, err = invoke(t, "", "rule", "deprecate", "payments", "--remove")
	require.NoError(t, err)
	require.True(t, clearedDeprecation)
	require.Contains(t, out, `Removed deprecation notice from "payments".`)

	// 4. rule test and rule sync print deprecation warnings, and --fail-on deprecated-imports exits non-zero.
	tmp := t.TempDir()
	rbPath := filepath.Join(tmp, "refunds.rulebook.ts")
	require.NoError(t, os.WriteFile(rbPath, []byte(sampleRefundsTS), 0644))

	out, err = invoke(t, "", "rule", "test", rbPath)
	require.NoError(t, err)
	require.Contains(t, out, `Warning: Imported rulebook "payments" is deprecated: Use payments-v2 (date: 2027-01-31)`)

	_, err = invoke(t, "", "rule", "test", rbPath, "--fail-on", "deprecated-imports")
	require.Error(t, err)
	require.Contains(t, err.Error(), "deprecated-imports")

	out, err = invoke(t, "", "rule", "sync", rbPath)
	require.NoError(t, err)
	require.Contains(t, out, `Warning: Imported rulebook "payments" is deprecated: Use payments-v2 (date: 2027-01-31)`)

	_, err = invoke(t, "", "rule", "sync", rbPath, "--fail-on", "deprecated-imports")
	require.Error(t, err)
	require.Contains(t, err.Error(), "deprecated-imports")

	// 5. rule delete prints blocking importers on 409, and succeeds once cleared.
	_, err = invoke(t, "", "rule", "delete", "payments", "--yes")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Remove these imports first:")
	require.Contains(t, err.Error(), "refunds (Checkout, v2 live, follows live)")

	deleteBlocked = false
	out, err = invoke(t, "", "rule", "delete", "payments", "--yes")
	require.NoError(t, err)
	require.Equal(t, "rb-uuid-1", deletedID)
	require.Contains(t, out, `Deleted "payments".`)
}
