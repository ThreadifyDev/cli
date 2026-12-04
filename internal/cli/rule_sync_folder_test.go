package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// fakeRulebookEngine keeps versions in memory and hashes content like the Engine does.
type fakeRulebookEngine struct {
	mu       sync.Mutex
	versions map[string][]fakeVersion
	syncs    []string
}

type fakeVersion struct {
	hash, status string
}

func (e *fakeRulebookEngine) serve(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		reply := func(data any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": data}) }
		switch {
		case r.URL.Path == "/proxy/graphql":
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			switch {
			case strings.Contains(req.Query, "rulesSdk"):
				reply(map[string]any{"rulesSdk": map[string]string{"types": testRuleTypes, "etag": "e"}})
			case strings.Contains(req.Query, "query Rulebooks"):
				items := []map[string]string{}
				for name := range e.versions {
					items = append(items, map[string]string{"name": name})
				}
				reply(map[string]any{"rulebooks": map[string]any{"totalCount": len(items), "items": items}})
			case strings.Contains(req.Query, "query Rulebook("):
				name := req.Variables["name"].(string)
				vs := e.versions[name]
				latest := vs[len(vs)-1]
				reply(map[string]any{"rulebook": map[string]any{
					"rulebook": map[string]any{"id": name, "name": name, "latestVersion": len(vs)},
					"version":  map[string]any{"version": len(vs), "name": name, "status": latest.status, "contentHash": latest.hash, "sourceFormat": "code"},
				}})
			default:
				t.Fatalf("unexpected query: %s", req.Query)
			}
		case r.URL.Path == "/proxy/v1/rulebooks/sync":
			var body struct {
				Source, Compiled string
				Publish          bool
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			compiled, err := compileRulebookSource(body.Source, "x.rulebook.ts")
			require.NoError(t, err)
			name, hash := compiled.Name, hashText(body.Source+"\x00"+body.Compiled)
			e.syncs = append(e.syncs, name)
			status := "draft"
			if body.Publish {
				status = "live"
			}
			vs := e.versions[name]
			unchanged := len(vs) > 0 && vs[len(vs)-1].hash == hash
			if unchanged {
				vs[len(vs)-1].status = status
			} else {
				vs = append(vs, fakeVersion{hash: hash, status: status})
			}
			e.versions[name] = vs
			_ = json.NewEncoder(w).Encode(map[string]any{
				"contract":  map[string]any{"id": name, "name": name, "latestVersion": len(vs)},
				"version":   map[string]any{"version": len(vs), "status": status, "contractName": name},
				"unchanged": unchanged && !body.Publish,
			})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}
}

func rulebookTS(name, rule string, imports ...string) string {
	opts := ""
	if len(imports) > 0 {
		opts = `, { imports: ["` + strings.Join(imports, `", "`) + `"] }`
	}
	return `import { rulebook, buildRule } from "@threadify/rules";
export default rulebook("` + name + `", [
  buildRule("` + rule + `", { on: "pay", check() {} }),
]` + opts + `);
`
}

func folderSyncFixture(t *testing.T) *fakeRulebookEngine {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("THREADIFY_API_URL", "")
	engine := &fakeRulebookEngine{versions: map[string][]fakeVersion{}}
	setup(t, engine.serve(t))
	dir := filepath.Join(defaultRulebooksDir, "nested")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	write := func(path, content string) { require.NoError(t, os.WriteFile(path, []byte(content), 0o644)) }
	write(filepath.Join(defaultRulebooksDir, "checkout.rulebook.ts"), rulebookTS("checkout", "a", "payments"))
	write(filepath.Join(dir, "payments.rulebook.ts"), rulebookTS("payments", "a"))
	write(filepath.Join(defaultRulebooksDir, "notes.ts"), "export {}") // not a rulebook
	return engine
}

func TestFolderSyncPreviewsAsksAndSyncsOnlyChanges(t *testing.T) {
	engine := folderSyncFixture(t)

	// First run: both are new; "n" changes nothing.
	out, err := invoke(t, "n\n", "rule", "sync", defaultRulebooksDir)
	require.ErrorContains(t, err, "sync cancelled")
	require.Contains(t, out, "2 rulebooks in threadify/rulebooks:")
	require.Regexp(t, `checkout\s+new → v1 \(draft\)\s+new`, out)
	require.Regexp(t, `payments\s+new → v1 \(draft\)\s+new`, out)
	require.Contains(t, out, "Sync 2 rulebooks? [y/N]")
	require.Empty(t, engine.syncs)

	// "y" syncs both, the imported rulebook first.
	_, err = invoke(t, "y\n", "rule", "sync", defaultRulebooksDir)
	require.NoError(t, err)
	require.Equal(t, []string{"payments", "checkout"}, engine.syncs)

	// Nothing changed: no question, no sync.
	engine.syncs = nil
	out, err = invoke(t, "", "rule", "sync") // the folder is the default
	require.NoError(t, err)
	require.Regexp(t, `checkout\s+v1 \(draft\)\s+unchanged`, out)
	require.Contains(t, out, "Everything is up to date.")
	require.NotContains(t, out, "[y/N]")
	require.Empty(t, engine.syncs)

	// Change one rule: only that rulebook gets a new version, confirmed by --y.
	require.NoError(t, os.WriteFile(filepath.Join(defaultRulebooksDir, "checkout.rulebook.ts"), []byte(rulebookTS("checkout", "b", "payments")), 0o644))
	out, err = invoke(t, "", "rule", "sync", "--y")
	require.NoError(t, err)
	require.Regexp(t, `checkout\s+v1 → v2 \(draft\)\s+changed`, out)
	require.Regexp(t, `payments\s+v1 \(draft\)\s+unchanged`, out)
	require.NotContains(t, out, "[y/N]")
	require.Equal(t, []string{"checkout"}, engine.syncs)
	require.Len(t, engine.versions["checkout"], 2)

	// --publish turns an unchanged draft into a publish, with -y as well.
	engine.syncs = nil
	out, err = invoke(t, "", "rule", "sync", "--publish", "-y")
	require.NoError(t, err)
	require.Regexp(t, `checkout\s+v2 → live\s+publish`, out)
	require.Equal(t, []string{"payments", "checkout"}, engine.syncs)
}

func TestFolderSyncStopsOnConflictsBeforeSyncingAnything(t *testing.T) {
	engine := folderSyncFixture(t)
	_, err := invoke(t, "", "rule", "sync", "--y")
	require.NoError(t, err)

	// Someone else syncs checkout v2; this checkout still edits from v1.
	engine.versions["checkout"] = append(engine.versions["checkout"], fakeVersion{hash: "remote", status: "draft"})
	require.NoError(t, os.WriteFile(filepath.Join(defaultRulebooksDir, "checkout.rulebook.ts"), []byte(rulebookTS("checkout", "local", "payments")), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(defaultRulebooksDir, "nested", "payments.rulebook.ts"), []byte(rulebookTS("payments", "changed")), 0o644))
	engine.syncs = nil
	out, err := invoke(t, "", "rule", "sync", "--y")
	require.ErrorContains(t, err, "threadify rule pull")
	require.Regexp(t, `checkout\s+v2 → v3\s+conflict: Engine is at v2, you last synced v1`, out)
	require.Empty(t, engine.syncs, "nothing is synced while a conflict is unresolved")

	// --force overrides, like single-file sync.
	_, err = invoke(t, "", "rule", "sync", "--y", "--force")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"payments", "checkout"}, engine.syncs)
}

func TestFolderSyncJSONNeedsConfirmationAndReportsEachRulebook(t *testing.T) {
	folderSyncFixture(t)
	_, err := invoke(t, "", "rule", "sync", "--json")
	require.ErrorContains(t, err, "--y")

	out, err := invoke(t, "", "rule", "sync", "--json", "--y")
	require.NoError(t, err)
	var result struct {
		Synced    int              `json:"synced"`
		Rulebooks []folderSyncItem `json:"rulebooks"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &result), out)
	require.Equal(t, 2, result.Synced)
	require.Equal(t, "payments", result.Rulebooks[0].Name)
	require.Equal(t, syncNew, result.Rulebooks[0].Action)
	require.NotEmpty(t, result.Rulebooks[0].Result)
}

func TestSingleFileSyncStillWorks(t *testing.T) {
	engine := folderSyncFixture(t)
	_, err := invoke(t, "", "rule", "sync", filepath.Join(defaultRulebooksDir, "nested", "payments.rulebook.ts"))
	require.NoError(t, err)
	require.Equal(t, []string{"payments"}, engine.syncs)
}
