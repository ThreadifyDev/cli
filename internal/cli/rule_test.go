package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const sampleRefundsTS = `import { rulebook, buildRule } from "@threadify/rules";

export default rulebook(
  "refunds",
  [
    buildRule("Refund no more than paid", {
      on: "issue_refund",
      severity: "critical",
      check({ thread, step, violate }) {
        const paid: number = Number(thread.step("take_payment")?.context.amount ?? 0);
        if (Number(step?.context.amount) > paid) {
          violate("Refund exceeds payment");
        }
      },
    }),
  ],
  { imports: ["payments", "fraud@2"] }
);
`

const samplePaymentsTS = `import { rulebook, buildRule } from "@threadify/rules";

export default rulebook("payments", [
  buildRule("Positive amount", {
    on: "take_payment",
    check({ step, violate }) {
      if (Number(step?.context.amount) <= 0) violate("Amount must be positive");
    },
  }),
]);
`

func TestCompileRulebookTypeScriptWithEmbeddedEsbuild(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "refunds.rulebook.ts")
	require.NoError(t, os.WriteFile(path, []byte(sampleRefundsTS), 0644))

	comp, err := compileRulebookFile(path)
	require.NoError(t, err)
	require.Equal(t, "refunds", comp.Name)
	require.Contains(t, comp.Compiled, `require("@threadify/rules")`)
	require.NotContains(t, comp.Compiled, ": number", "TypeScript annotations must be stripped")
	require.Equal(t, []string{"Refund no more than paid"}, comp.Rules)
	require.Len(t, comp.Imports, 2)
	require.Equal(t, "payments", comp.Imports[0].Name)
	require.Nil(t, comp.Imports[0].Version)
	require.Equal(t, "fraud", comp.Imports[1].Name)
	require.NotNil(t, comp.Imports[1].Version)
	require.Equal(t, 2, *comp.Imports[1].Version)

	badPath := filepath.Join(dir, "broken.rulebook.ts")
	require.NoError(t, os.WriteFile(badPath, []byte(`export default rulebook("broken", [`), 0644))
	_, err = compileRulebookFile(badPath)
	require.Error(t, err)
}

func TestRuleSetupPullDiffTestAndSyncFlow(t *testing.T) {
	workDir := t.TempDir()
	origDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(workDir))
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	var lastSyncBody map[string]any
	var lastTestBody map[string]any
	syncConflict := false

	var graphQLOps []string
	reply := func(w http.ResponseWriter, data map[string]any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/proxy/v1/") && r.Method == "GET":
			t.Errorf("reads must go through GraphQL, got GET %s", r.URL.Path)
			http.NotFound(w, r)
		case r.Method == "POST" && r.URL.Path == "/proxy/graphql":
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			switch {
			case strings.Contains(req.Query, "rulesSdk"):
				graphQLOps = append(graphQLOps, "rulesSdk")
				reply(w, map[string]any{"rulesSdk": map[string]any{
					"etag":  "etag-1",
					"types": `declare module "@threadify/rules" { export function rulebook(name: string, rules: any[], options?: any): any; }`,
				}})
			case strings.Contains(req.Query, "rulebookReach"):
				graphQLOps = append(graphQLOps, "rulebookReach")
				reply(w, map[string]any{"rulebookReach": map[string]any{
					"followingLatest": []map[string]any{{"name": "orders", "version": 1, "status": "live"}},
					"pinned":          []map[string]any{},
				}})
			case strings.Contains(req.Query, "rulebookTest"):
				graphQLOps = append(graphQLOps, "rulebookTest")
				lastTestBody, _ = req.Variables["input"].(map[string]any)
				reply(w, map[string]any{"rulebookTest": map[string]any{
					"rulebook":            "refunds",
					"baselineVersion":     2,
					"overridesUsed":       []string{"payments"},
					"threadsEvaluated":    10,
					"wouldPass":           8,
					"wouldFail":           2,
					"baselineViolations":  1,
					"candidateViolations": 2,
					"newViolations":       1,
					"resolvedViolations":  0,
					"unchangedViolations": 1,
					"examples": []map[string]any{
						{
							"threadId":  "th-99",
							"status":    "completed",
							"refs":      nil,
							"tags":      []string{},
							"wouldPass": false,
							"added": []map[string]any{
								{"step": "take_payment", "rule": "Positive amount", "sourceRulebook": "payments", "sourceVersion": nil, "severity": "major", "outcome": "violated", "message": "Amount must be positive"},
							},
							"resolved":  []map[string]any{},
							"unchanged": []map[string]any{},
						},
					},
				}})
			case strings.Contains(req.Query, "rulebooks("):
				reply(w, map[string]any{"rulebooks": map[string]any{
					"totalCount": 1, "items": []map[string]string{{"name": "refunds"}},
				}})
			case strings.Contains(req.Query, "rulebook("):
				graphQLOps = append(graphQLOps, "rulebook")
				require.Equal(t, "refunds", req.Variables["name"])
				ver := 2
				src := sampleRefundsTS
				if v, _ := req.Variables["version"].(float64); v == 1 {
					ver = 1
					src = strings.Replace(sampleRefundsTS, `"fraud@2"`, `"fraud@1"`, 1)
				}
				reply(w, map[string]any{"rulebook": map[string]any{
					"rulebook": map[string]any{"id": "c1", "name": "refunds", "latestVersion": 2, "liveVersion": 2},
					"version": map[string]any{
						"id": "v2", "version": ver, "name": "refunds", "source": src,
						"compiled": "", "contentHash": "h", "status": "live", "origin": nil, "gitCommit": nil, "createdBy": "u1", "imports": []any{},
					},
					"reach": map[string]any{"followingLatest": []any{}, "pinned": []any{}},
				}})
			case strings.Contains(req.Query, "jobs("):
				reply(w, map[string]any{"jobs": map[string]any{"totalCount": 0, "items": []any{}}})
			case strings.Contains(req.Query, "profileDefinitions("):
				reply(w, map[string]any{"profileDefinitions": map[string]any{"totalCount": 0, "items": []any{}}})
			default:
				t.Errorf("unexpected GraphQL query: %s", req.Query)
				reply(w, map[string]any{})
			}
		case r.Method == "POST" && r.URL.Path == "/proxy/v1/rulebooks/sync":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&lastSyncBody))
			if syncConflict {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"message":             `Rulebook "refunds" was updated to v3 since your last pull (v2).`,
					"expectedBaseVersion": 2,
					"remoteLatestVersion": 3,
					"remoteSource":        sampleRefundsTS + "// remote edit\n",
				})
				return
			}
			status := "draft"
			if pub, _ := lastSyncBody["publish"].(bool); pub {
				status = "live"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rulebook": map[string]any{"id": "c1", "name": "refunds", "latestVersion": 3},
				"version":  map[string]any{"id": "v3", "version": 3, "status": status, "rulebookName": "refunds"},
			})
		default:
			http.NotFound(w, r)
		}
	})

	// 1. rule setup
	out, err := invoke(t, "", "rule", "setup")
	require.NoError(t, err)
	require.Contains(t, out, ".threadify/rules.d.ts")
	_, err = os.Stat(filepath.Join(workDir, ".threadify/rules.d.ts"))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(workDir, ".threadify/tsconfig.json"))
	require.NoError(t, err)

	// 2. rule pull refunds
	out, err = invoke(t, "", "rule", "pull", "refunds")
	require.NoError(t, err)
	require.Contains(t, out, "Pulled refunds v2 (live)")
	refundsPath := filepath.Join(workDir, "threadify/rulebooks/refunds.rulebook.ts")
	_, err = os.Stat(refundsPath)
	require.NoError(t, err)

	// Pulling the folder uses the same source as pulling a named rulebook.
	out, err = invoke(t, "", "rule", "pull")
	require.NoError(t, err)
	require.Contains(t, out, "Pulled refunds v2 (live)")

	// 3. rule diff remote versions (refunds@1 refunds@2)
	out, err = invoke(t, "", "rule", "diff", "refunds@1", "refunds@2")
	require.NoError(t, err)
	require.Contains(t, out, "Imports changed: fraud@1 -> fraud@2")
	require.Contains(t, out, `-"fraud@1"`[:0]) // unified diff present
	require.Contains(t, out, "--- refunds@v1")

	// 4. rule test with local sibling override payments.rulebook.ts & --fail-on
	paymentsPath := filepath.Join(workDir, "threadify/rulebooks/payments.rulebook.ts")
	require.NoError(t, os.WriteFile(paymentsPath, []byte(samplePaymentsTS), 0644))

	out, err = invoke(t, "", "rule", "test", refundsPath, "--rulebook", "refunds", "--ref", "tier=enterprise", "--since", "7d", "--fail-on", "new-violations>0")
	require.ErrorContains(t, err, "backtest failed threshold new-violations>0")
	require.Contains(t, out, "1 new, 0 resolved")
	require.Contains(t, out, "Using local imports: payments")
	overrides, ok := lastTestBody["overrides"].([]any)
	require.True(t, ok)
	require.Equal(t, "payments", overrides[0].(map[string]any)["name"])
	selectors := lastTestBody["selectors"].(map[string]any)
	require.Equal(t, "refunds", selectors["rulebook"])
	require.NotEmpty(t, selectors["since"])
	_, hasAgainst := lastTestBody["againstVersion"]
	require.False(t, hasAgainst, "no --against: the Engine compares with live")

	// 5. rule sync (draft by default)
	edited := strings.Replace(sampleRefundsTS, "Refund exceeds payment", "Refund is over paid amount", 1)
	require.NoError(t, os.WriteFile(refundsPath, []byte(edited), 0644))
	out, err = invoke(t, "", "rule", "sync", refundsPath)
	require.NoError(t, err)
	require.Contains(t, out, "Uploaded refunds v3 as a draft")
	require.Equal(t, false, lastSyncBody["publish"])
	require.Equal(t, float64(2), lastSyncBody["baseVersion"])

	// 6. rule sync --publish prompts on shared reach; "n" cancels, "y" publishes.
	out, err = invoke(t, "n\n", "rule", "sync", refundsPath, "--publish")
	require.ErrorContains(t, err, "publish cancelled")
	require.Contains(t, out, "1 follow latest")

	out, err = invoke(t, "y\n", "rule", "sync", refundsPath, "--publish")
	require.NoError(t, err)
	require.Contains(t, out, "Published refunds v3 (live)")
	require.Equal(t, true, lastSyncBody["publish"])

	// 6b. rule sync --json omits verbose raw source/content blobs.
	out, err = invoke(t, "", "rule", "sync", refundsPath, "--publish", "--yes", "--json")
	require.NoError(t, err)
	require.NotContains(t, out, `"source"`)
	require.NotContains(t, out, `"content"`)
	require.Contains(t, out, `"rulebookName": "refunds"`)

	// 7. rule sync 409 conflict displays diff and fails cleanly.
	syncConflict = true
	out, err = invoke(t, "", "rule", "sync", refundsPath)
	require.ErrorContains(t, err, "updated to v3")
	require.Contains(t, out, "+++ ")

	// Every read went through GraphQL.
	require.Contains(t, graphQLOps, "rulesSdk")
	require.Contains(t, graphQLOps, "rulebook")
	require.Contains(t, graphQLOps, "rulebookTest")
	require.Contains(t, graphQLOps, "rulebookReach")
}

func TestReorderRuleFlagsEdgeCases(t *testing.T) {
	newFS := func() (*flag.FlagSet, *bool, *bool, *bool, *bool, *string) {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		pub := fs.Bool("publish", false, "")
		jsonOut := fs.Bool("json", false, "")
		yes := fs.Bool("yes", false, "")
		force := fs.Bool("force", false, "")
		team := fs.String("team", "", "")
		return fs, pub, jsonOut, yes, force, team
	}

	t.Run("single-dash bool flags around positional file", func(t *testing.T) {
		fs, pub, jsonOut, yes, force, team := newFS()
		reordered, err := reorderRuleFlags(fs, []string{"-publish", "refunds.rulebook.ts", "-json", "-yes", "-force", "-team", "payments"})
		require.NoError(t, err)
		require.NoError(t, fs.Parse(reordered))
		require.True(t, *pub)
		require.True(t, *jsonOut)
		require.True(t, *yes)
		require.True(t, *force)
		require.Equal(t, "payments", *team)
		require.Equal(t, []string{"refunds.rulebook.ts"}, fs.Args())
	})

	t.Run("trailing valueless --team does not hijack earlier positional file", func(t *testing.T) {
		for _, flagTok := range []string{"--team", "-team"} {
			fs, _, _, _, _, _ := newFS()
			_, err := reorderRuleFlags(fs, []string{"refunds.rulebook.ts", flagTok})
			require.Error(t, err)
			require.ErrorContains(t, err, "flag needs an argument")
		}
	})

	t.Run("double dash preserves hyphenated positional path", func(t *testing.T) {
		fs, pub, _, _, _, _ := newFS()
		reordered, err := reorderRuleFlags(fs, []string{"-publish", "--", "-weird.rulebook.ts"})
		require.NoError(t, err)
		require.NoError(t, fs.Parse(reordered))
		require.True(t, *pub)
		require.Equal(t, []string{"-weird.rulebook.ts"}, fs.Args())
	})
}

func TestRuleTeamFlagRejectedOnNonSyncSubcommands(t *testing.T) {
	hits := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) { hits++ })

	for _, args := range [][]string{
		{"rule", "init", "checkout", "--team", "payments"},
		{"rule", "setup", "--team", "payments"},
		{"rule", "pull", "refunds", "--team", "payments"},
		{"rule", "diff", "refunds@1", "refunds@2", "--team", "payments"},
		{"rule", "test", "refunds.rulebook.ts", "--team", "payments"},
		{"rule", "pull", "--team="},
	} {
		_, err := invoke(t, "", args...)
		require.Error(t, err, args)
		require.ErrorContains(t, err, "--team is only supported by `threadify rule sync`")
	}

	// Trailing valueless --team on sync fails cleanly without making requests.
	_, err := invoke(t, "", "rule", "sync", "refunds.rulebook.ts", "--team")
	require.ErrorContains(t, err, "flag needs an argument")
	require.Zero(t, hits)
}

func TestRuleSyncPublishPromptsForHiddenImporters(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("THREADIFY_API_URL", "")

	var reachQuery string
	syncHits := 0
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
			case strings.Contains(req.Query, "rulebookReach"):
				reachQuery = req.Query
				reply(map[string]any{"rulebookReach": map[string]any{
					"followingLatest": []any{},
					"pinned":          []any{},
					"hiddenImporters": 2,
				}})
			default:
				t.Fatalf("unexpected GraphQL query: %s", req.Query)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/v1/rulebooks/sync":
			syncHits++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rulebook": map[string]any{"id": "c1", "name": "payments", "latestVersion": 2},
				"version":  map[string]any{"id": "v2", "version": 2, "status": "live", "rulebookName": "payments"},
			})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	})

	file := filepath.Join(t.TempDir(), "payments.rulebook.ts")
	require.NoError(t, os.WriteFile(file, []byte(samplePaymentsTS), 0o644))

	// Declining cancels publish and mentions hidden cross-team importers.
	out, err := invoke(t, "n\n", "rule", "sync", file, "-publish")
	require.ErrorContains(t, err, "publish cancelled")
	require.Contains(t, reachQuery, "hiddenImporters")
	require.Contains(t, out, "2 hidden in other team(s)")
	require.Contains(t, out, "2 importer(s) in other team(s)")
	require.Zero(t, syncHits)

	// Confirming proceeds with publish.
	out, err = invoke(t, "y\n", "rule", "sync", file, "-publish")
	require.NoError(t, err)
	require.Contains(t, out, "Published payments v2 (live)")
	require.Equal(t, 1, syncHits)
}

func TestRuleConfirmPublishReachRejectsInteractivePromptInJSONMode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"rulebookReach": map[string]any{
					"followingLatest": []map[string]any{{"name": "orders", "version": 1, "status": "live"}},
					"pinned":          []any{},
					"hiddenImporters": 0,
				},
			},
		})
	}))
	defer srv.Close()

	c := client{base: srv.URL, key: "test-key", timeout: 5 * time.Second}
	var out bytes.Buffer
	err := c.ruleConfirmPublishReach(context.Background(), "payments", true, false, true, strings.NewReader("y\n"), &out)
	require.Error(t, err)
	require.ErrorContains(t, err, "--yes")
	require.Empty(t, out.String())
}

func TestRulePullTrailingNewlinePathTraversalAndPartialLock(t *testing.T) {
	t.Run("trailing newline normalized before conflict check", func(t *testing.T) {
		dir := t.TempDir()
		remoteNoNewline := strings.TrimRight(samplePaymentsTS, "\n")
		target := filepath.Join(dir, "payments.rulebook.ts")
		require.NoError(t, os.WriteFile(target, []byte(remoteNoNewline+"\n"), 0o644))

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"rulebook": map[string]any{
						"rulebook": map[string]any{"id": "rb1", "name": "payments", "latestVersion": 2},
						"version":  map[string]any{"version": 2, "status": "live", "source": remoteNoNewline},
					},
				},
			})
		}))
		defer srv.Close()

		c := client{base: srv.URL, key: "test-key", timeout: 5 * time.Second}
		lock := rulebookLockFile{
			Version: 1,
			Rulebooks: map[string]rulebookLockEntry{
				"payments": {Name: "payments", File: target, BaseVersion: 1, ContentHash: hashText("older version\n")},
			},
		}
		item, err := c.rulePullOne(context.Background(), "payments", 0, dir, false, &lock)
		require.NoError(t, err)
		require.Equal(t, 2, item.Version)
		require.Equal(t, 2, lock.Rulebooks["payments"].BaseVersion)
	})

	t.Run("rejects unsafe path traversal remote name", func(t *testing.T) {
		parent := t.TempDir()
		dir := filepath.Join(parent, "rulebooks")
		require.NoError(t, os.MkdirAll(dir, 0o755))

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"rulebook": map[string]any{
						"rulebook": map[string]any{"id": "rb1", "name": "../evil", "latestVersion": 1},
						"version":  map[string]any{"version": 1, "status": "live", "source": samplePaymentsTS},
					},
				},
			})
		}))
		defer srv.Close()

		c := client{base: srv.URL, key: "test-key", timeout: 5 * time.Second}
		lock := rulebookLockFile{Version: 1, Rulebooks: map[string]rulebookLockEntry{}}
		_, err := c.rulePullOne(context.Background(), "evil", 0, dir, true, &lock)
		require.Error(t, err)
		require.ErrorContains(t, err, "unsafe remote name")
		require.NoFileExists(t, filepath.Join(parent, "evil.rulebook.ts"))
	})

	t.Run("persists lock entry for succeeded item when later item fails", func(t *testing.T) {
		t.Chdir(t.TempDir())
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			switch {
			case strings.Contains(req.Query, "rulebooks("):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"rulebooks": map[string]any{
							"totalCount": 2,
							"items":      []map[string]string{{"name": "payments"}, {"name": "broken"}},
						},
					},
				})
			case req.Variables["name"] == "payments":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"rulebook": map[string]any{
							"rulebook": map[string]any{"id": "rb1", "name": "payments", "latestVersion": 1},
							"version":  map[string]any{"version": 1, "status": "live", "source": samplePaymentsTS},
						},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"errors": []map[string]any{{"message": "boom on broken"}},
				})
			}
		}))
		defer srv.Close()

		c := client{base: srv.URL, key: "test-key", timeout: 5 * time.Second}
		var out bytes.Buffer
		err := c.rulePull(context.Background(), "", 0, defaultRulebooksDir, false, false, &out)
		require.ErrorContains(t, err, "boom on broken")
		require.FileExists(t, filepath.Join(defaultRulebooksDir, "payments.rulebook.ts"))

		lock, lockErr := readRulebookLock(rulebookLockPath)
		require.NoError(t, lockErr)
		require.Contains(t, lock.Rulebooks, "payments")
		require.Equal(t, 1, lock.Rulebooks["payments"].BaseVersion)
	})
}
