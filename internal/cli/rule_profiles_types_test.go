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

func TestRuleSetupGeneratesProfileTypesFromRemoteAndLocal(t *testing.T) {
	root := t.TempDir()
	t.Setenv("THREADIFY_API_URL", "")
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		switch {
		case strings.Contains(req.Query, "rulesSdk"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"rulesSdk": map[string]string{"types": testRuleTypes, "etag": "new"},
			}})
		case strings.Contains(req.Query, "profileDefinitions("):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"profileDefinitions": map[string]any{
					"totalCount": 1,
					"items": []map[string]any{
						{
							"id":            "prof-1",
							"slug":          "customers",
							"name":          "Customers",
							"refs":          []string{"customer_id"},
							"latestVersion": 2,
							"liveVersion":   2,
						},
					},
				},
			}})
		case strings.Contains(req.Query, "profileDefinition("):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"profileDefinition": map[string]any{
					"profile": map[string]any{
						"id":          "prof-1",
						"slug":        "customers",
						"name":        "Customers",
						"refs":        []string{"customer_id"},
						"liveVersion": 2,
					},
					"version": map[string]any{
						"id":      "ver-2",
						"slug":    "customers",
						"version": 2,
						"status":  "live",
						"refs":    []string{"customer_id"},
						"metrics": []map[string]any{
							{
								"key":   "refund_count",
								"label": "Refund count",
								"queryAst": map[string]any{
									"version":  1,
									"from":     "steps",
									"stepName": "issue_refund",
									"where":    map[string]any{"op": "eq", "expr": map[string]any{"kind": "col", "name": "status"}, "value": "success"},
									"select": []map[string]any{
										{"alias": "count", "expr": map[string]any{"kind": "agg", "fn": "countDistinct", "arg": map[string]any{"kind": "col", "name": "threadId"}}},
									},
								},
							},
							{
								// Non-scalar grouped metric must be filtered out from rulebook types.
								"key":   "daily_refunds",
								"label": "Daily refunds",
								"queryAst": map[string]any{
									"version":  1,
									"from":     "steps",
									"stepName": "issue_refund",
									"select": []map[string]any{
										{"alias": "day", "expr": map[string]any{"kind": "bucket", "granularity": "day", "arg": map[string]any{"kind": "col", "name": "lastUpdatedAt"}}},
										{"alias": "count", "expr": map[string]any{"kind": "agg", "fn": "count"}},
									},
									"groupBy": []string{"day"},
								},
							},
							{
								// Sum over context JSONB must be filtered out in v1.
								"key":   "refund_volume",
								"label": "Refund volume",
								"queryAst": map[string]any{
									"version":  1,
									"from":     "steps",
									"stepName": "issue_refund",
									"select": []map[string]any{
										{"alias": "total", "expr": map[string]any{"kind": "agg", "fn": "sum", "arg": map[string]any{"kind": "context", "path": []string{"amount"}, "cast": "number"}}},
									},
								},
							},
						},
					},
				},
			}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"jobs": map[string]any{"items": []any{}, "totalCount": 0},
			}})
		}
	})

	require.NoError(t, os.MkdirAll(filepath.Join(root, defaultProfilesDir), 0755))
	require.NoError(t, os.WriteFile(
		filepath.Join(root, defaultProfilesDir, "merchants.profile.ts"),
		[]byte(`
import { profile, query, col, agg } from "@threadify/profiles";
export default profile("vip-merchants", {
  name: "VIP Merchants",
  refs: ["merchant_id"],
  metrics: {
    "chargeback-count": {
      label: "Chargebacks",
      query: query.steps("chargeback").where(col.status.eq("success")).select({ count: agg.countDistinct(col.threadId) }),
    },
    "total_spend": {
      label: "Total spend",
      query: query.steps("charge").select({ total: agg.sum(col.contextNumber("amount")) }),
    },
  },
});
`),
		0644,
	))
	require.NoError(t, os.MkdirAll(filepath.Join(root, defaultRulebooksDir), 0755))

	out, err := invoke(t, "", "rule", "setup", "--dir", root)
	require.NoError(t, err)
	require.Contains(t, out, "rulebook-profiles.d.ts  2 profiles")

	dtsBytes, err := os.ReadFile(filepath.Join(root, ".threadify", "types", "rulebook-profiles.d.ts"))
	require.NoError(t, err)
	dts := string(dtsBytes)

	// Remote customers scalar metric included; grouped and sum metrics excluded.
	require.Contains(t, dts, `/** Customers · refs: customer_id · live v2 */`)
	require.Contains(t, dts, `"customers": {`)
	require.Contains(t, dts, `"refund_count": ProfileMetricReader;`)
	require.NotContains(t, dts, `"daily_refunds"`)
	require.NotContains(t, dts, `"refund_volume"`)

	// Local hyphenated profile & metric included; sum/context metric excluded.
	require.Contains(t, dts, `/** VIP Merchants · refs: merchant_id */`)
	require.Contains(t, dts, `"vip-merchants": {`)
	require.Contains(t, dts, `"chargeback-count": ProfileMetricReader;`)
	require.NotContains(t, dts, `"total_spend"`)

	// Both tsconfig files include rulebook-profiles.d.ts.
	rootTSConfig, err := os.ReadFile(filepath.Join(root, ".threadify", "tsconfig.json"))
	require.NoError(t, err)
	require.Contains(t, string(rootTSConfig), "./types/rulebook-profiles.d.ts")

	ruleTSConfig, err := os.ReadFile(filepath.Join(root, defaultRulebooksDir, "tsconfig.json"))
	require.NoError(t, err)
	require.Contains(t, string(ruleTSConfig), "../../.threadify/types/rulebook-profiles.d.ts")
}

func TestProfileSetupAlsoRefreshesRulebookProfileTypes(t *testing.T) {
	root := t.TempDir()
	t.Setenv("THREADIFY_API_URL", "")
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		switch {
		case strings.Contains(req.Query, "profilesSdk"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"profilesSdk": map[string]string{"types": testProfileTypes, "etag": "p1"},
			}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"profileDefinitions": map[string]any{"totalCount": 0, "items": []any{}},
			}})
		}
	})
	require.NoError(t, os.MkdirAll(filepath.Join(root, defaultProfilesDir), 0755))
	require.NoError(t, os.WriteFile(
		filepath.Join(root, defaultProfilesDir, "customers.profile.ts"),
		[]byte(`
import { profile, query, col, agg } from "@threadify/profiles";
export default profile("customers", {
  name: "Customers",
  refs: ["customer_id"],
  metrics: {
    refund_count: {
      label: "Refund count",
      query: query.steps("issue_refund").where(col.status.eq("success")).select({ count: agg.countDistinct(col.threadId) }),
    },
  },
});
`),
		0644,
	))

	_, err := invoke(t, "", "profile", "setup", "--dir", root)
	require.NoError(t, err)

	dtsBytes, err := os.ReadFile(filepath.Join(root, ".threadify", "types", "rulebook-profiles.d.ts"))
	require.NoError(t, err)
	require.Contains(t, string(dtsBytes), `"customers": {`)
	require.Contains(t, string(dtsBytes), `"refund_count": ProfileMetricReader;`)
}

func TestProfileSyncAndPublishRefreshRulebookProfileTypes(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("THREADIFY_API_URL", "")

	var liveVersion int
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/v1/profiles/sync"):
			liveVersion = 1
			_ = json.NewEncoder(w).Encode(map[string]any{
				"profile": map[string]any{"id": "prof-1", "slug": "customers", "name": "Customers", "latestVersion": 1, "liveVersion": 1},
				"version": map[string]any{"id": "ver-1", "slug": "customers", "version": 1, "status": "live"},
				"changed": true,
			})
			return
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/v1/profiles/customers/versions/2/status"):
			liveVersion = 2
			_ = json.NewEncoder(w).Encode(map[string]any{
				"profile": map[string]any{"id": "prof-1", "slug": "customers", "name": "Customers", "latestVersion": 2, "liveVersion": 2},
				"version": map[string]any{"id": "ver-2", "slug": "customers", "version": 2, "status": "live"},
			})
			return
		}
		var req struct{ Query string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		switch {
		case strings.Contains(req.Query, "profilesSdk"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"profilesSdk": map[string]string{"types": testProfileTypes, "etag": "p1"},
			}})
		case strings.Contains(req.Query, "profileDefinitions("):
			if liveVersion == 0 {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
					"profileDefinitions": map[string]any{"totalCount": 0, "items": []any{}},
				}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"profileDefinitions": map[string]any{
					"totalCount": 1,
					"items": []map[string]any{{
						"id": "prof-1", "slug": "customers", "name": "Customers",
						"refs": []string{"customer_id"}, "latestVersion": liveVersion, "liveVersion": liveVersion,
					}},
				},
			}})
		case strings.Contains(req.Query, "profileDefinition("):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"profileDefinition": map[string]any{
					"profile": map[string]any{
						"id": "prof-1", "slug": "customers", "name": "Customers",
						"refs": []string{"customer_id"}, "liveVersion": liveVersion,
					},
					"version": map[string]any{
						"id": "ver", "slug": "customers", "version": liveVersion, "status": "live",
						"refs": []string{"customer_id"},
						"metrics": []map[string]any{{
							"key":   "refund_count",
							"label": "Refund count",
							"queryAst": map[string]any{
								"version": 1, "from": "steps", "stepName": "issue_refund",
								"select": []map[string]any{
									{"alias": "count", "expr": map[string]any{"kind": "agg", "fn": "countDistinct", "arg": map[string]any{"kind": "col", "name": "threadId"}}},
								},
							},
						}},
					},
				},
			}})
		}
	})

	profileDir := filepath.Join(root, defaultProfilesDir)
	require.NoError(t, os.MkdirAll(profileDir, 0755))
	profileFile := filepath.Join(profileDir, "customers.profile.ts")
	require.NoError(t, os.WriteFile(profileFile, []byte(`
import { profile, query, col, agg } from "@threadify/profiles";
export default profile("customers", {
  name: "Customers",
  refs: ["customer_id"],
  metrics: {
    refund_count: {
      label: "Refund count",
      query: query.steps("issue_refund").select({ count: agg.countDistinct(col.threadId) }),
    },
  },
});
`), 0644))

	_, err := invoke(t, "", "profile", "sync", profileFile, "--publish")
	require.NoError(t, err)
	dtsBytes, err := os.ReadFile(filepath.Join(root, ".threadify", "types", "rulebook-profiles.d.ts"))
	require.NoError(t, err)
	require.Contains(t, string(dtsBytes), "live v1")

	_, err = invoke(t, "", "profile", "publish", "customers", "--version", "2")
	require.NoError(t, err)
	dtsBytes, err = os.ReadFile(filepath.Join(root, ".threadify", "types", "rulebook-profiles.d.ts"))
	require.NoError(t, err)
	require.Contains(t, string(dtsBytes), "live v2")
}
