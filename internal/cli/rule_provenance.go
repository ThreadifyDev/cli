package cli

import (
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var repoSlugPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]+(/[a-zA-Z0-9_.-]+)+$`)

// Only send a recognized provider slug and repository-relative path. Remote
// URLs can contain credentials, query strings, or private filesystem paths.
func ruleGitSource(filePath, commit string) map[string]string {
	readGit := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = filepath.Dir(filePath)
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	provider, repo := parseRuleGitRemote(readGit("config", "--get", "remote.origin.url"))
	if provider == "" {
		return nil
	}
	name := filepath.Base(filePath)
	rel := readGit("ls-files", "--full-name", "--error-unmatch", "--", name)
	if rel == "" || strings.ContainsAny(rel, "\n\\\"") || len(repo)+len(rel)+len(provider)+2 > 512 {
		return nil
	}
	source := map[string]string{"provider": provider, "repo": repo, "path": rel}
	if head := readGit("rev-parse", "HEAD:"+rel); head != "" && head == readGit("hash-object", "--", name) {
		source["commitSha"] = commit
	}
	if branch := readGit("branch", "--show-current"); branch != "" && len(branch) <= 255 {
		source["branch"] = branch
	}
	return source
}

func parseRuleGitRemote(raw string) (string, string) {
	if rest, ok := strings.CutPrefix(raw, "git@"); ok {
		raw = "ssh://" + strings.Replace(rest, ":", "/", 1)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "ssh") {
		return "", ""
	}
	provider := map[string]string{"github.com": "github", "gitlab.com": "gitlab", "bitbucket.org": "bitbucket"}[strings.ToLower(u.Hostname())]
	repo := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	if provider == "" || len(repo) > 255 || !repoSlugPattern.MatchString(repo) || strings.Contains(repo, "..") {
		return "", ""
	}
	return provider, repo
}
