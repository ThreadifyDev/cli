package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRuleSyncGitSource(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	run("init", "-q", "-b", "main")
	run("remote", "add", "origin", "https://user:secret@github.com/acme/payments.git?token=secret")
	file := filepath.Join(dir, "rules", "refunds.rulebook.ts")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("export default {}"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "initial")
	raw, err := ruleBuildSyncPayload(compiledRulebook{Name: "refunds"}, file, rulebookLockFile{}, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Provenance struct{ Code []map[string]string }
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Provenance.Code) != 1 || strings.Contains(string(raw), "secret") || strings.Contains(string(raw), dir) {
		t.Fatalf("unexpected provenance %s", raw)
	}
	entry := body.Provenance.Code[0]
	if entry["repo"] != "acme/payments" || entry["path"] != "rules/refunds.rulebook.ts" || entry["commitSha"] == "" || entry["branch"] != "main" {
		t.Fatal(entry)
	}
	if provider, repo := parseRuleGitRemote("git@gitlab.com:acme/team/payments.git"); provider != "gitlab" || repo != "acme/team/payments" {
		t.Fatal(provider, repo)
	}
	if provider, _ := parseRuleGitRemote("file:///tmp/my-repo"); provider != "" {
		t.Fatal(provider)
	}
}
