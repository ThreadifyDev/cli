package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const sampleCustomersProfileTS = `import { profile, query, agg, col, and, view } from "@threadify/profiles";

const dailyRefundVolume = query
  .steps("issue_refund")
  .where(and(col.status.eq("success"), col.context("currency").eq("USD")))
  .select({
    period: col.thread.createdAt.bucket("day"),
    value: agg.sum(col.contextNumber("amount")),
  })
  .groupBy("period")
  .orderBy("period", "asc");

export default profile("customers", {
  name: "Customers",
  description: "Customer delivery and refund health",
  refs: ["customer_id", "crm_contact_id"],
  metrics: {
    daily_refund_volume: {
      label: "Daily refund volume (USD)",
      unit: "USD",
      query: dailyRefundVolume,
    },
    refund_count: {
      label: "Refund count",
      query: query.steps("issue_refund").select({ value: agg.count() }),
    },
  },
  overview: view({
    title: "Customer Overview",
    range: "30d",
    columns: 2,
    blocks: [
      { metric: "refund_count", display: "stat" },
      { metric: "daily_refund_volume", display: "line" },
      { source: "details", title: "Profile details" },
    ],
  }),
});
`

func TestCompileProfileTypeScriptWithEmbeddedEsbuild(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "customers.profile.ts")
	require.NoError(t, os.WriteFile(path, []byte(sampleCustomersProfileTS), 0644))

	comp, err := compileProfileFile(path)
	require.NoError(t, err)
	require.Equal(t, "customers", comp.Slug)
	require.Contains(t, comp.Compiled, `require("@threadify/profiles")`)
	require.Equal(t, []string{"customer_id", "crm_contact_id"}, comp.Refs)
	require.Equal(t, []string{"daily_refund_volume", "refund_count"}, comp.MetricKeys)

	// TypeScript type annotations are stripped cleanly.
	typedPath := filepath.Join(dir, "typed.profile.ts")
	typedSrc := `import { profile } from "@threadify/profiles";
const title: string = "Accounts";
export default profile("accounts", { name: title, refs: ["account_id"] });
`
	require.NoError(t, os.WriteFile(typedPath, []byte(typedSrc), 0644))
	typedComp, err := compileProfileFile(typedPath)
	require.NoError(t, err)
	require.Equal(t, "accounts", typedComp.Slug)
	require.NotContains(t, typedComp.Compiled, ": string")

	// Syntax error fails cleanly.
	badPath := filepath.Join(dir, "broken.profile.ts")
	require.NoError(t, os.WriteFile(badPath, []byte(`export default profile("broken", {`), 0644))
	_, err = compileProfileFile(badPath)
	require.Error(t, err)
}

func TestCompileProfileRejectsForbiddenThreadifyImports(t *testing.T) {
	dir := t.TempDir()

	// Direct imports (even unused, which TS esbuild would otherwise elide).
	for _, tc := range []struct {
		name string
		src  string
		want string
	}{
		{
			name: "import @threadify/sdk",
			src:  `import { Threadify } from "@threadify/sdk";` + "\n" + `import { profile } from "@threadify/profiles"; export default profile("c", { name: "C", refs: ["id"] });`,
			want: "@threadify/sdk",
		},
		{
			name: "import @threadify/rules",
			src:  `import { rulebook } from "@threadify/rules";` + "\n" + `import { profile } from "@threadify/profiles"; export default profile("c", { name: "C", refs: ["id"] });`,
			want: "@threadify/rules",
		},
		{
			name: "require @threadify/sdk",
			src:  `const sdk = require("@threadify/sdk"); export default profile("c", { name: "C", refs: ["id"] });`,
			want: "@threadify/sdk",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			safe := strings.NewReplacer(" ", "_", "/", "_", "@", "").Replace(tc.name)
			p := filepath.Join(dir, safe+".profile.ts")
			require.NoError(t, os.WriteFile(p, []byte(tc.src), 0644))
			_, err := compileProfileFile(p)
			require.Error(t, err)
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, "@threadify/profiles")
		})
	}

	// Transitive imports are checked in each bundled input's metadata.
	helperPath := filepath.Join(dir, "helper.ts")
	require.NoError(t, os.WriteFile(helperPath, []byte(`import { rulebook } from "@threadify/rules"; export const bad = rulebook;`), 0644))
	transitivePath := filepath.Join(dir, "transitive.profile.ts")
	require.NoError(t, os.WriteFile(transitivePath, []byte(`import { profile } from "@threadify/profiles"; import { bad } from "./helper"; console.log(bad); export default profile("t", { name: "T", refs: ["id"] });`), 0644))
	_, err := compileProfileFile(transitivePath)
	require.Error(t, err)
	require.ErrorContains(t, err, "@threadify/rules")
	require.ErrorContains(t, err, "helper.ts")
	require.NoError(t, os.WriteFile(helperPath, []byte(`import { unused } from "@threadify/sdk"; export const bad = 1;`), 0644))
	_, err = compileProfileFile(transitivePath)
	require.ErrorContains(t, err, "@threadify/sdk")

	// Comments mentioning @threadify/sdk or @threadify/rules are allowed.
	commentPath := filepath.Join(dir, "comment.profile.ts")
	commentSrc := `// Never import from "@threadify/sdk" or "@threadify/rules" here.
import { profile } from "@threadify/profiles";
export default profile("ok", { name: "OK", refs: ["id"] });
`
	require.NoError(t, os.WriteFile(commentPath, []byte(commentSrc), 0644))
	comp, err := compileProfileFile(commentPath)
	require.NoError(t, err)
	require.Equal(t, "ok", comp.Slug)
}

func TestProfileSetupPullDiffTestSyncAndPublishFlow(t *testing.T) {
	workDir := t.TempDir()
	origDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(workDir))
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	var lastSyncBody map[string]any
	var lastTestInput map[string]any
	var lastStatusPath string
	var lastStatusBody map[string]any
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
			case strings.Contains(req.Query, "profilesSdk"):
				graphQLOps = append(graphQLOps, "profilesSdk")
				reply(w, map[string]any{"profilesSdk": map[string]any{
					"etag":  "prof-etag-1",
					"types": testProfileTypes,
				}})
			case strings.Contains(req.Query, "profileTest"):
				graphQLOps = append(graphQLOps, "profileTest")
				lastTestInput, _ = req.Variables["input"].(map[string]any)
				reply(w, map[string]any{"profileTest": map[string]any{
					"slug":                "customers",
					"name":                "Customers",
					"refs":                []string{"customer_id", "crm_contact_id"},
					"range":               "7d",
					"liveVersion":         2,
					"entitiesMatched":     12,
					"existingProfiles":    9,
					"wouldCreateProfiles": 3,
					"metrics": []map[string]any{
						{
							"key":       "daily_refund_volume",
							"label":     "Daily refund volume (USD)",
							"unit":      "USD",
							"sql":       "SELECT date_trunc('day', t.created_at) AS period, SUM(amount) AS value FROM thread_step_states s ...",
							"explainOk": true,
						},
						{
							"key":          "refund_count",
							"label":        "Refund count",
							"explainOk":    false,
							"explainError": "relation missing",
						},
					},
					"entities": []map[string]any{
						{
							"refValue":     "CUST-001",
							"profileId":    "prof-1",
							"existsInLive": true,
							"name":         "Acme Corp",
							"metrics": []map[string]any{
								{"key": "daily_refund_volume", "label": "Daily refund volume (USD)", "value": 420.5, "liveValue": 300, "changed": true},
								{"key": "refund_count", "label": "Refund count", "value": 3, "liveValue": 3, "changed": false},
							},
						},
						{
							"refValue":     "CUST-NEW",
							"existsInLive": false,
							"metrics": []map[string]any{
								{"key": "daily_refund_volume", "label": "Daily refund volume (USD)", "value": 50, "changed": true},
							},
						},
					},
					"overviewValid": true,
					"warnings":      []string{"metric refund_count failed EXPLAIN"},
				}})
			case strings.Contains(req.Query, "profileDefinition("):
				graphQLOps = append(graphQLOps, "profileDefinition")
				require.Equal(t, "customers", req.Variables["slug"])
				ver := 2
				src := sampleCustomersProfileTS
				if v, _ := req.Variables["version"].(float64); v == 1 {
					ver = 1
					src = strings.Replace(sampleCustomersProfileTS, `"crm_contact_id"`, `"legacy_id"`, 1)
					src = strings.Replace(src, `columns: 2`, `columns: 3`, 1)
				}
				reply(w, map[string]any{"profileDefinition": map[string]any{
					"profile": map[string]any{
						"id": "p1", "slug": "customers", "name": "Customers",
						"refs": []string{"customer_id", "crm_contact_id"}, "status": "live",
						"latestVersion": 2, "liveVersion": 2,
					},
					"version": map[string]any{
						"id": "pv2", "slug": "customers", "version": ver, "status": "live",
						"source": src, "contentHash": "h", "refs": []string{"customer_id", "crm_contact_id"},
					},
				}})
			case strings.Contains(req.Query, "profileVersions("):
				graphQLOps = append(graphQLOps, "profileVersions")
				reply(w, map[string]any{"profileVersions": map[string]any{
					"profile":  map[string]any{"id": "p1", "slug": "customers", "name": "Customers", "latestVersion": 2, "liveVersion": 2},
					"versions": []map[string]any{{"id": "pv2", "slug": "customers", "version": 2, "status": "live"}},
				}})
			case strings.Contains(req.Query, "profileDefinitions("):
				graphQLOps = append(graphQLOps, "profileDefinitions")
				reply(w, map[string]any{"profileDefinitions": map[string]any{
					"totalCount": 1,
					"items":      []map[string]any{{"id": "p1", "slug": "customers", "name": "Customers", "latestVersion": 2, "liveVersion": 2}},
				}})
			default:
				t.Errorf("unexpected GraphQL query: %s", req.Query)
				reply(w, map[string]any{})
			}
		case r.Method == "POST" && r.URL.Path == "/proxy/v1/profiles/sync":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&lastSyncBody))
			if syncConflict {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"message":             `Profile "customers" was updated to v3 since your last pull (v2).`,
					"expectedBaseVersion": 2,
					"remoteLatestVersion": 3,
					"remoteSource":        sampleCustomersProfileTS + "// remote edit\n",
				})
				return
			}
			status := "draft"
			if pub, _ := lastSyncBody["publish"].(bool); pub {
				status = "live"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"profile": map[string]any{"id": "p1", "slug": "customers", "name": "Customers", "latestVersion": 3},
				"version": map[string]any{"id": "pv3", "slug": "customers", "version": 3, "status": status, "source": "raw-src", "compiled": "raw-js"},
				"created": true,
			})
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/proxy/v1/profiles/") && strings.HasSuffix(r.URL.Path, "/status"):
			lastStatusPath = r.URL.Path
			require.NoError(t, json.NewDecoder(r.Body).Decode(&lastStatusBody))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"profile": map[string]any{"id": "p1", "slug": "customers", "name": "Customers", "latestVersion": 3, "liveVersion": 3},
				"version": map[string]any{"id": "pv3", "slug": "customers", "version": 3, "status": "live", "source": "raw-src", "compiled": "raw-js"},
			})
		default:
			http.NotFound(w, r)
		}
	})

	// 1. profile setup
	out, err := invoke(t, "", "profile", "setup")
	require.NoError(t, err)
	require.Contains(t, out, ".threadify/profiles.d.ts")
	require.FileExists(t, filepath.Join(workDir, ".threadify/profiles.d.ts"))
	require.FileExists(t, filepath.Join(workDir, ".threadify/profiles-sdk.etag"))
	require.FileExists(t, filepath.Join(workDir, ".threadify/profiles.tsconfig.json"))

	// 2. profile pull customers
	out, err = invoke(t, "", "profile", "pull", "customers")
	require.NoError(t, err)
	require.Contains(t, out, "Pulled customers v2 (live)")
	customersPath := filepath.Join(workDir, "threadify/profiles/customers.profile.ts")
	require.FileExists(t, customersPath)
	require.FileExists(t, filepath.Join(workDir, profileLockPath))

	// 3. profile diff remote versions (customers@1 customers@2)
	out, err = invoke(t, "", "profile", "diff", "customers@1", "customers@2")
	require.NoError(t, err)
	require.Contains(t, out, "Refs added:       crm_contact_id")
	require.Contains(t, out, "Refs removed:     legacy_id")
	require.Contains(t, out, "Overview:         changed")
	require.Contains(t, out, "--- customers@v1")

	// 4. profile test with --ref, --range, --limit, --show-sql
	out, err = invoke(t, "", "profile", "test", customersPath, "--ref", "CUST-001", "--range", "7d", "--limit", "5", "--show-sql")
	require.NoError(t, err)
	require.Equal(t, "CUST-001", lastTestInput["refValue"])
	require.Equal(t, "7d", lastTestInput["range"])
	require.Equal(t, float64(5), lastTestInput["limit"])
	require.Equal(t, true, lastTestInput["includeSql"])
	require.Contains(t, out, "12 entities matched in the last 7d (9 existing, 3 would be created)")
	require.Contains(t, out, "Compared with  live v2")
	require.Contains(t, out, "Overview       valid")
	require.Contains(t, out, "EXPLAIN ok")
	require.Contains(t, out, "EXPLAIN failed: relation missing")
	require.Contains(t, out, "SELECT date_trunc('day'")
	require.Contains(t, out, "CUST-001 — Acme Corp (existing)")
	require.Contains(t, out, "daily_refund_volume: 420.5 (live: 300, changed)")
	require.Contains(t, out, "refund_count: 3 (unchanged)")
	require.Contains(t, out, "CUST-NEW (would create)")
	require.Contains(t, out, "metric refund_count failed EXPLAIN")

	// 5. profile sync (draft by default)
	edited := strings.Replace(sampleCustomersProfileTS, "Customer delivery and refund health", "Updated customer profile", 1)
	require.NoError(t, os.WriteFile(customersPath, []byte(edited), 0644))
	out, err = invoke(t, "", "profile", "sync", customersPath, "--team", "growth")
	require.NoError(t, err)
	require.Contains(t, out, "Uploaded customers v3 as a draft")
	require.Equal(t, false, lastSyncBody["publish"])
	require.Equal(t, float64(2), lastSyncBody["baseVersion"])
	require.Equal(t, "growth", lastSyncBody["team"])

	// 5b. profile sync --publish --json omits raw source/compiled blobs
	out, err = invoke(t, "", "profile", "sync", customersPath, "--publish", "--json")
	require.NoError(t, err)
	require.Equal(t, true, lastSyncBody["publish"])
	require.NotContains(t, out, `"source"`)
	require.NotContains(t, out, `"compiled"`)
	require.Contains(t, out, `"slug": "customers"`)

	// 6. profile publish customers --version 3
	out, err = invoke(t, "", "profile", "publish", "customers", "--version", "3")
	require.NoError(t, err)
	require.Contains(t, out, "Published customers v3 (live)")
	require.Equal(t, "/proxy/v1/profiles/customers/versions/3/status", lastStatusPath)
	require.Equal(t, "live", lastStatusBody["status"])

	// 6b. profile publish --json omits verbose blobs
	out, err = invoke(t, "", "profile", "publish", "customers", "--version", "3", "--json")
	require.NoError(t, err)
	require.NotContains(t, out, `"source"`)
	require.NotContains(t, out, `"compiled"`)
	require.Contains(t, out, `"status": "live"`)

	// 7. profile sync 409 conflict displays diff and fails cleanly
	syncConflict = true
	out, err = invoke(t, "", "profile", "sync", customersPath)
	require.ErrorContains(t, err, "updated to v3")
	require.Contains(t, out, "+++ ")

	// Verify GraphQL helper methods directly (profileDefinitions, profileVersions).
	c, err := resolveClient(clientFlags{})
	require.NoError(t, err)
	defs, err := c.profileDefinitions(context.Background(), "cust", "growth", 10, 0)
	require.NoError(t, err)
	require.Equal(t, 1, defs.TotalCount)
	require.Equal(t, "customers", defs.Items[0].Slug)

	vers, err := c.profileVersions(context.Background(), "customers")
	require.NoError(t, err)
	require.Len(t, vers.Versions, 1)
	require.Equal(t, 2, vers.Versions[0].Version)

	require.Contains(t, graphQLOps, "profilesSdk")
	require.Contains(t, graphQLOps, "profileDefinition")
	require.Contains(t, graphQLOps, "profileDefinitions")
	require.Contains(t, graphQLOps, "profileVersions")
	require.Contains(t, graphQLOps, "profileTest")
}

func TestProfilePullRejectsMissingSourceAndProtectsLocalEdits(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("THREADIFY_API_URL", "")

	remoteSource := ""
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		reply := func(data any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": data}) }
		switch {
		case strings.Contains(req.Query, "profilesSdk"):
			reply(map[string]any{"profilesSdk": map[string]string{"types": testProfileTypes, "etag": "e"}})
		case strings.Contains(req.Query, "profileDefinition("):
			reply(map[string]any{"profileDefinition": map[string]any{
				"profile": map[string]any{
					"id": "p-vendors", "slug": "vendors", "name": "Vendors",
					"description": "Vendor profile", "refs": []string{"vendor_id"},
					"latestVersion": 1, "liveVersion": 1,
				},
				"version": map[string]any{
					"id": "pv1", "slug": "vendors", "version": 1, "status": "live",
					"source": remoteSource, "refs": []string{"vendor_id"},
				},
			}})
		default:
			t.Fatalf("unexpected query: %s", req.Query)
		}
	})

	// Pulling a profile with no synced code source fails instead of synthesizing legacy source.
	_, err := invoke(t, "", "profile", "pull", "vendors")
	require.ErrorContains(t, err, "no synced code version yet")
	target := filepath.Join(defaultProfilesDir, "vendors.profile.ts")
	require.NoFileExists(t, target)

	remoteSource = `import { profile } from "@threadify/profiles";

export default profile("vendors", {
  name: "Vendors",
  description: "Vendor profile",
  refs: ["vendor_id"],
});
`
	out, err := invoke(t, "", "profile", "pull", "vendors")
	require.NoError(t, err)
	require.Contains(t, out, "Pulled vendors v1 (live)")

	comp, err := compileProfileFile(target)
	require.NoError(t, err)
	require.Equal(t, "vendors", comp.Slug)
	require.Equal(t, []string{"vendor_id"}, comp.Refs)

	// Local edits are protected unless --force is passed.
	require.NoError(t, os.WriteFile(target, []byte(comp.Source+"\n// local edit\n"), 0644))
	_, err = invoke(t, "", "profile", "pull", "vendors")
	require.ErrorContains(t, err, "local uncommitted edits")

	_, err = invoke(t, "", "profile", "pull", "vendors", "--force")
	require.NoError(t, err)
}

func TestProfileTeamFlagAndValidation(t *testing.T) {
	hits := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) { hits++ })

	for _, args := range [][]string{
		{"profile", "init", "customers", "--team", "growth"},
		{"profile", "setup", "--team", "growth"},
		{"profile", "pull", "customers", "--team", "growth"},
		{"profile", "diff", "customers@1", "customers@2", "--team", "growth"},
		{"profile", "test", "customers.profile.ts", "--team", "growth"},
		{"profile", "publish", "customers", "--version", "1", "--team", "growth"},
	} {
		_, err := invoke(t, "", args...)
		require.Error(t, err, args)
		require.ErrorContains(t, err, "--team is only supported by `threadify profile sync`")
	}

	_, err := invoke(t, "", "profile", "publish", "customers")
	require.ErrorContains(t, err, "--version")

	_, err = invoke(t, "", "profile", "publish")
	require.ErrorContains(t, err, "requires a profile slug")

	dir := t.TempDir()
	p := filepath.Join(dir, "customers.profile.ts")
	require.NoError(t, os.WriteFile(p, []byte(sampleCustomersProfileTS), 0644))
	_, err = invoke(t, "", "profile", "test", p, "--range", "14d")
	require.ErrorContains(t, err, "invalid --range")

	require.Zero(t, hits)
}

func TestProfileHelpAndExistingProfileCommandsIntact(t *testing.T) {
	out, err := invoke(t, "", "profile", "help")
	require.NoError(t, err)
	require.Contains(t, out, "threadify profile init")
	require.Contains(t, out, "threadify profile publish")

	topHelp, err := invoke(t, "", "help", "all")
	require.NoError(t, err)
	require.Contains(t, topHelp, "threadify profile init")
	require.NotContains(t, topHelp, "profile-types")
	require.Contains(t, topHelp, "threadify profiles list")
}

func TestSummarizeProfileDiffDetectsRefsMetricsAndOverviewChanges(t *testing.T) {
	before := `import { profile, query, agg, view } from "@threadify/profiles";
export default profile("customers", {
  name: "Customers",
  refs: ["customer_id", "old_ref"],
  metrics: {
    refund_count: { label: "Refunds", query: query.steps("refund").select({ value: agg.count() }) },
    legacy_metric: { label: "Legacy", query: query.threads().select({ value: agg.count() }) },
  },
  overview: view({ title: "V1", range: "30d", columns: 2, blocks: [{ source: "details" }] }),
});
`
	after := `import { profile, query, agg, view } from "@threadify/profiles";
export default profile("customers", {
  name: "Customers",
  refs: ["customer_id", "crm_id"],
  metrics: {
    refund_count: { label: "Refund Count (Updated)", query: query.steps("refund").select({ value: agg.count() }) },
    new_metric: { label: "New", query: query.violations().select({ value: agg.count() }) },
  },
  overview: view({ title: "V2", range: "30d", columns: 1, blocks: [{ source: "details" }] }),
});
`
	s := summarizeProfileDiff(before, after)
	require.Equal(t, []string{"crm_id"}, s.RefsAdded)
	require.Equal(t, []string{"old_ref"}, s.RefsRemoved)
	require.Equal(t, []string{"new_metric"}, s.MetricsAdded)
	require.Equal(t, []string{"legacy_metric"}, s.MetricsRemoved)
	require.Equal(t, []string{"refund_count"}, s.MetricsChanged)
	require.Equal(t, "changed", s.OverviewChange)

	noOverview := `import { profile } from "@threadify/profiles";
export default profile("customers", { name: "Customers", refs: ["customer_id"] });
`
	require.Equal(t, "added", summarizeProfileDiff(noOverview, after).OverviewChange)
	require.Equal(t, "removed", summarizeProfileDiff(before, noOverview).OverviewChange)
}

func TestProfilePullPathTraversalAndPartialLock(t *testing.T) {
	t.Run("rejects unsafe path traversal remote slug", func(t *testing.T) {
		parent := t.TempDir()
		dir := filepath.Join(parent, "profiles")
		require.NoError(t, os.MkdirAll(dir, 0o755))

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"profileDefinition": map[string]any{
						"profile": map[string]any{"id": "p1", "slug": "../evil", "name": "Evil", "latestVersion": 1},
						"version": map[string]any{"version": 1, "slug": "../evil", "status": "live", "source": sampleCustomersProfileTS},
					},
				},
			})
		}))
		defer srv.Close()

		c := client{base: srv.URL, key: "test-key", timeout: 5 * time.Second}
		lock := profileLockFile{Version: 1, Profiles: map[string]profileLockEntry{}}
		_, err := c.profilePullOne(context.Background(), "evil", 0, dir, true, &lock)
		require.Error(t, err)
		require.ErrorContains(t, err, "unsafe remote name")
		require.NoFileExists(t, filepath.Join(parent, "evil.profile.ts"))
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
			case strings.Contains(req.Query, "profileDefinitions("):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"profileDefinitions": map[string]any{
							"totalCount": 2,
							"items":      []map[string]any{{"id": "p1", "slug": "customers"}, {"id": "p2", "slug": "broken"}},
						},
					},
				})
			case req.Variables["slug"] == "customers":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"profileDefinition": map[string]any{
							"profile": map[string]any{"id": "p1", "slug": "customers", "name": "Customers", "latestVersion": 1},
							"version": map[string]any{"version": 1, "slug": "customers", "status": "live", "source": sampleCustomersProfileTS},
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
		err := c.profilePull(context.Background(), "", 0, defaultProfilesDir, false, false, &out)
		require.ErrorContains(t, err, "boom on broken")
		require.FileExists(t, filepath.Join(defaultProfilesDir, "customers.profile.ts"))

		lock, lockErr := readProfileLock(profileLockPath)
		require.NoError(t, lockErr)
		require.Contains(t, lock.Profiles, "customers")
		require.Equal(t, 1, lock.Profiles["customers"].BaseVersion)
	})
}

func TestProfileDeleteCLI(t *testing.T) {
	var deletedPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodDelete {
			deletedPaths = append(deletedPaths, r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "deleted"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	err := Run(context.Background(), []string{
		"profile", "delete", "customers", "--version", "3", "--yes",
		"--api-url", srv.URL, "--key", "test-key",
	}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err, errOut.String())
	require.Contains(t, out.String(), `Deleted "customers" v3.`)

	out.Reset()
	errOut.Reset()
	err = Run(context.Background(), []string{
		"profile", "delete", "customers", "--yes", "--json",
		"--api-url", srv.URL, "--key", "test-key",
	}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err, errOut.String())
	require.Contains(t, out.String(), `"message": "deleted"`)
	require.Equal(t, []string{"/v1/profiles/customers/versions/3", "/v1/profiles/customers"}, deletedPaths)
}
