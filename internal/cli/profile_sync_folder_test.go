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

type fakeProfileEngine struct {
	mu       sync.Mutex
	versions map[string][]fakeVersion
	syncs    []string
}

func (e *fakeProfileEngine) serve(t *testing.T) http.HandlerFunc {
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
			case strings.Contains(req.Query, "profilesSdk"):
				reply(map[string]any{"profilesSdk": map[string]string{"types": testProfileTypes, "etag": "e"}})
			case strings.Contains(req.Query, "query ProfileDefinitions"):
				items := []map[string]any{}
				for slug := range e.versions {
					items = append(items, map[string]any{"id": slug, "slug": slug, "name": slug, "latestVersion": len(e.versions[slug])})
				}
				reply(map[string]any{"profileDefinitions": map[string]any{"totalCount": len(items), "items": items}})
			case strings.Contains(req.Query, "query ProfileDefinition("):
				slug := req.Variables["slug"].(string)
				vs := e.versions[slug]
				latest := vs[len(vs)-1]
				reply(map[string]any{"profileDefinition": map[string]any{
					"profile": map[string]any{"id": slug, "slug": slug, "name": slug, "latestVersion": len(vs)},
					"version": map[string]any{"version": len(vs), "slug": slug, "status": latest.status, "contentHash": latest.hash},
				}})
			default:
				t.Fatalf("unexpected query: %s", req.Query)
			}
		case r.URL.Path == "/proxy/v1/profiles/sync":
			var body struct {
				Source, Compiled string
				Publish          bool
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			compiled, err := compileProfileSource(body.Source, "x.profile.ts")
			require.NoError(t, err)
			slug, hash := compiled.Slug, hashText(body.Source+"\x00"+body.Compiled)
			e.syncs = append(e.syncs, slug)
			status := "draft"
			if body.Publish {
				status = "live"
			}
			vs := e.versions[slug]
			unchanged := len(vs) > 0 && vs[len(vs)-1].hash == hash
			if unchanged {
				vs[len(vs)-1].status = status
			} else {
				vs = append(vs, fakeVersion{hash: hash, status: status})
			}
			e.versions[slug] = vs
			_ = json.NewEncoder(w).Encode(map[string]any{
				"profile":   map[string]any{"id": slug, "slug": slug, "name": slug, "latestVersion": len(vs)},
				"version":   map[string]any{"version": len(vs), "slug": slug, "status": status},
				"unchanged": unchanged && !body.Publish,
			})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}
}

func profileTS(slug, ref string) string {
	return `import { profile } from "@threadify/profiles";
export default profile("` + slug + `", {
  name: "` + titleFromSlug(slug) + `",
  refs: ["` + ref + `"],
});
`
}

func profileFolderSyncFixture(t *testing.T) *fakeProfileEngine {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("THREADIFY_API_URL", "")
	engine := &fakeProfileEngine{versions: map[string][]fakeVersion{}}
	setup(t, engine.serve(t))
	dir := filepath.Join(defaultProfilesDir, "nested")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	write := func(path, content string) { require.NoError(t, os.WriteFile(path, []byte(content), 0o644)) }
	write(filepath.Join(defaultProfilesDir, "customers.profile.ts"), profileTS("customers", "customer_id"))
	write(filepath.Join(dir, "orders.profile.ts"), profileTS("orders", "order_id"))
	write(filepath.Join(defaultProfilesDir, "notes.ts"), "export {}") // not a profile
	return engine
}

func TestProfileFolderSyncPreviewsAsksAndSyncsOnlyChanges(t *testing.T) {
	engine := profileFolderSyncFixture(t)

	// First run: both are new; "n" cancels without syncing.
	out, err := invoke(t, "n\n", "profile", "sync", defaultProfilesDir)
	require.ErrorContains(t, err, "sync cancelled")
	require.Contains(t, out, "2 profiles in threadify/profiles\n")
	require.Regexp(t, `customers\s+new: v1 as draft`, out)
	require.Regexp(t, `orders\s+new: v1 as draft`, out)
	require.Contains(t, out, "Sync 2 profiles? [y/N]")
	require.Empty(t, engine.syncs)

	// "y" syncs both.
	_, err = invoke(t, "y\n", "profile", "sync", defaultProfilesDir)
	require.NoError(t, err)
	require.Equal(t, []string{"customers", "orders"}, engine.syncs)

	// Nothing changed: no prompt, no sync.
	engine.syncs = nil
	out, err = invoke(t, "", "profile", "sync")
	require.NoError(t, err)
	require.Regexp(t, `customers\s+up to date \(v1 draft\)`, out)
	require.Contains(t, out, "Everything is up to date.")
	require.NotContains(t, out, "[y/N]")
	require.Empty(t, engine.syncs)

	// Change one profile: only that profile gets v2, confirmed by --y.
	require.NoError(t, os.WriteFile(filepath.Join(defaultProfilesDir, "customers.profile.ts"), []byte(profileTS("customers", "crm_id")), 0o644))
	out, err = invoke(t, "", "profile", "sync", "--y")
	require.NoError(t, err)
	require.Regexp(t, `customers\s+v1 → v2 \(draft\)`, out)
	require.Regexp(t, `orders\s+up to date \(v1 draft\)`, out)
	require.NotContains(t, out, "[y/N]")
	require.Equal(t, []string{"customers"}, engine.syncs)
	require.Len(t, engine.versions["customers"], 2)

	// --publish promotes unchanged drafts to live, with -y.
	engine.syncs = nil
	out, err = invoke(t, "", "profile", "sync", "--publish", "-y")
	require.NoError(t, err)
	require.Regexp(t, `customers\s+publish v2`, out)
	require.Equal(t, []string{"customers", "orders"}, engine.syncs)
}

func TestProfileFolderSyncStopsOnConflictsBeforeSyncingAnything(t *testing.T) {
	engine := profileFolderSyncFixture(t)
	_, err := invoke(t, "", "profile", "sync", "--y")
	require.NoError(t, err)

	engine.versions["customers"] = append(engine.versions["customers"], fakeVersion{hash: "remote", status: "draft"})
	require.NoError(t, os.WriteFile(filepath.Join(defaultProfilesDir, "customers.profile.ts"), []byte(profileTS("customers", "local_id")), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(defaultProfilesDir, "nested", "orders.profile.ts"), []byte(profileTS("orders", "order_ref")), 0o644))
	engine.syncs = nil

	out, err := invoke(t, "", "profile", "sync", "--y")
	require.ErrorContains(t, err, "threadify profile pull")
	require.Regexp(t, `customers\s+conflict: Engine is at v2, you last synced v1`, out)
	require.Empty(t, engine.syncs)

	_, err = invoke(t, "", "profile", "sync", "--y", "--force")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"customers", "orders"}, engine.syncs)
}

func TestProfileFolderSyncJSONNeedsConfirmationAndReportsEachProfile(t *testing.T) {
	profileFolderSyncFixture(t)
	_, err := invoke(t, "", "profile", "sync", "--json")
	require.ErrorContains(t, err, "--y")

	out, err := invoke(t, "", "profile", "sync", "--json", "--y")
	require.NoError(t, err)
	var result struct {
		Synced   int                     `json:"synced"`
		Profiles []profileFolderSyncItem `json:"profiles"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &result), out)
	require.Equal(t, 2, result.Synced)
	require.Equal(t, "customers", result.Profiles[0].Slug)
	require.Equal(t, syncNew, result.Profiles[0].Action)
	require.NotEmpty(t, result.Profiles[0].Result)
}

func TestProfileSingleFileSyncWorks(t *testing.T) {
	engine := profileFolderSyncFixture(t)
	_, err := invoke(t, "", "profile", "sync", filepath.Join(defaultProfilesDir, "nested", "orders.profile.ts"))
	require.NoError(t, err)
	require.Equal(t, []string{"orders"}, engine.syncs)
}

func TestProfileFolderSyncSuppressesPerFileHintsAndShowsFolderHint(t *testing.T) {
	profileFolderSyncFixture(t)

	out, err := invoke(t, "", "profile", "sync", "--y")
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(out, "Next:"), "expected a single folder-level Next hint, got:\n%s", out)
	require.NotContains(t, out, "threadify profile publish")
	require.Contains(t, out, "Next: make them live\n  threadify profile sync threadify/profiles --publish")

	out, err = invoke(t, "", "profile", "sync", "--publish", "--y")
	require.NoError(t, err)
	require.NotContains(t, out, "Next:")
}
