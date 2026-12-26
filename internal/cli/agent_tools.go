package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	skillbundle "github.com/ThreadifyDev/cli/skills"
)

const (
	maxRepoFileSize     = 1 << 20   // 1 MiB
	binaryCheckBytes    = 8 * 1024  // 8 KiB
	maxReadLines        = 250       // max lines returned by repo_read_file
	maxReadBytes        = 32 * 1024 // 32 KiB cap for repo_read_file & repo_search
	maxSearchQueryLen   = 500
	maxSearchLineChars  = 300
	maxListFilesLimit   = 200
	defaultListFilesLim = 100
	maxSearchResultsLim = 50
	defaultSearchLim    = 30
	maxDraftTestLimit   = 200
	defaultDraftTestLim = 50
)

var agentSkippedDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	".venv":        true,
	"__pycache__":  true,
	".harnest":     true,
	".next":        true,
	".turbo":       true,
	"target":       true,
}

var secretFileExts = map[string]bool{
	".pem":      true,
	".key":      true,
	".p12":      true,
	".pfx":      true,
	".jks":      true,
	".keystore": true,
}

var secretExactNames = map[string]bool{
	".npmrc":   true,
	".pypirc":  true,
	".netrc":   true,
	"cli.yaml": true,
}

var sshKeyPrefixes = []string{
	"id_rsa",
	"id_ed25519",
	"id_ecdsa",
}

var allowedEnvExampleNames = map[string]bool{
	".env.example":  true,
	".env.sample":   true,
	".env.template": true,
}

type agentProposedFile struct {
	Path    string   `json:"path"`
	Name    string   `json:"name,omitempty"`
	Kind    string   `json:"kind,omitempty"`
	Summary string   `json:"summary,omitempty"`
	Written bool     `json:"written"`
	Reason  string   `json:"reason,omitempty"`
	Rules   []string `json:"rules,omitempty"`
	Hunks   int      `json:"hunks,omitempty"`
}

const (
	mountedSkillsPrefix = "@skills"
)

var gitignoreBypassDirPrefixes = []string{
	".agent",
	".agents/skills",
	".claude/skills",
	".cursor/skills",
	".cursor/rules",
	".github/skills",
}

type mountedSkill struct {
	slug     string // unique mount name exposed under @skills/<slug>
	root     string // resolved absolute path to dir or regular file
	isFile   bool   // true when a single file was mounted
	fileName string // base filename when isFile is true
}

type repoSandbox struct {
	repoRoot     string
	rootName     string
	rulebooksDir string
	rulebooksRel string
	skills       []mountedSkill
	docs         []mountedSkill
	userURLs     map[string]string
	fetchHTTPClient *http.Client

	client     *client
	reader     *bufio.Reader
	lineReader *sessionLineReader
	out        io.Writer
	stderr     io.Writer
	autoYes     bool
	autoApprove bool
	readOnly    bool
	jsonOut     bool
	ui         *agentUI
	patchStore *agentPatchStore
	undoStack  []undoEntry
	gitNoted   bool

	proposed []agentProposedFile
}

func (s *repoSandbox) skillSlugs() []string {
	if len(s.skills) == 0 {
		return nil
	}
	slugs := make([]string, len(s.skills))
	for i, sk := range s.skills {
		slugs[i] = sk.slug
	}
	return slugs
}

func (s *repoSandbox) findMountedSkill(slug string) (mountedSkill, bool) {
	for _, sk := range s.skills {
		if sk.slug == slug {
			return sk, true
		}
	}
	return mountedSkill{}, false
}

func detectGitRoot() string {
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		return ""
	}
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir
	}
	return ""
}

func resolveRepoRoot(repoDir string) (string, error) {
	rawRoot := strings.TrimSpace(repoDir)
	if rawRoot == "" {
		rawRoot = detectGitRoot()
	}
	if rawRoot == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("determine working directory: %w", err)
		}
		rawRoot = wd
	}
	absRoot, err := filepath.Abs(rawRoot)
	if err != nil {
		return "", fmt.Errorf("resolve repository directory %q: %w", rawRoot, err)
	}
	resolvedRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", fmt.Errorf("repository directory %q: %w", rawRoot, err)
	}
	resolvedRoot = filepath.Clean(resolvedRoot)
	info, err := os.Stat(resolvedRoot)
	if err != nil {
		return "", fmt.Errorf("repository directory %q: %w", rawRoot, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("repository path %q is not a directory", rawRoot)
	}
	return resolvedRoot, nil
}

func isMountedReadOnlyPath(raw string) bool {
	return isMountedSkillPath(raw) || isMountedDocPath(raw)
}

func isRestrictedWritePath(relSlash string, isDir bool) bool {
	return hasSkippedDirSegment(relSlash) || isExcludedSkillPath(relSlash) || isAlwaysReadableRepoPath(relSlash, isDir)
}

func resolveRulebooksDir(resolvedRoot, rulebooksDir string) (string, string, error) {
	rawRB := strings.TrimSpace(rulebooksDir)
	if rawRB == "" {
		rawRB = defaultRulebooksDir
	}
	if isMountedReadOnlyPath(rawRB) {
		return "", "", fmt.Errorf("--rulebooks-dir %q cannot point to a mounted read-only path", rulebooksDir)
	}
	if hasParentSegment(rawRB) {
		return "", "", fmt.Errorf("--rulebooks-dir %q must stay inside the repository root", rulebooksDir)
	}
	rbAbs, rbRel, err := resolvePathWithinRoot(resolvedRoot, rawRB, resolvedRoot)
	if err != nil {
		return "", "", fmt.Errorf("--rulebooks-dir %q must stay inside the repository root: %w", rawRB, err)
	}
	if isRestrictedWritePath(rbRel, true) {
		return "", "", fmt.Errorf("--rulebooks-dir %q cannot be inside a restricted directory", rawRB)
	}
	if st, err := os.Stat(rbAbs); err == nil && !st.IsDir() {
		return "", "", fmt.Errorf("--rulebooks-dir %q exists and is not a directory", rawRB)
	}
	return rbAbs, rbRel, nil
}

func newRepoSandbox(repoDir, rulebooksDir string, c *client, reader *bufio.Reader, out, stderr io.Writer, autoYes, jsonOut bool, skillPaths ...string) (*repoSandbox, error) {
	resolvedRoot, err := resolveRepoRoot(repoDir)
	if err != nil {
		return nil, err
	}
	rbAbs, rbRel, err := resolveRulebooksDir(resolvedRoot, rulebooksDir)
	if err != nil {
		return nil, err
	}
	mountedSkills, err := resolveMountedSkills(skillPaths)
	if err != nil {
		return nil, err
	}

	return &repoSandbox{
		repoRoot:     resolvedRoot,
		rootName:     filepath.Base(resolvedRoot),
		rulebooksDir: rbAbs,
		rulebooksRel: rbRel,
		skills:       mountedSkills,
		client:       c,
		reader:       reader,
		lineReader:   newSessionLineReader(reader),
		out:          out,
		stderr:       stderr,
		autoYes:      autoYes,
		jsonOut:      jsonOut,
		ui:           newAgentUI(out, stderr, jsonOut, false),
	}, nil
}

// isWithinDir returns true when target equals base or is strictly inside base.
func isWithinDir(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func hasParentSegment(raw string) bool {
	if strings.ContainsRune(raw, '\x00') {
		return true
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func hasSkippedDirSegment(relSlash string) bool {
	if relSlash == "" || relSlash == "." {
		return false
	}
	for _, seg := range strings.Split(relSlash, "/") {
		if agentSkippedDirs[seg] {
			return true
		}
	}
	return false
}

// isAllowedReadOnlyDotSDKPath permits read-only inspection of Harnest's generated
// local SDK bindings (`.harnest/sdk/...`, referenced in go.mod / pyproject.toml)
// while keeping `.harnest/` runtime state, caches, and locks blocked and non-writable.
func isAllowedReadOnlyDotSDKPath(relSlash string) bool {
	clean := strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(relSlash)), "/")
	if clean != ".harnest/sdk" && !strings.HasPrefix(clean, ".harnest/sdk/") {
		return false
	}
	rest := strings.TrimPrefix(clean, ".harnest/")
	return !hasSkippedDirSegment(rest)
}

// isExcludedSkillPath reports whether a slash-separated relative path targets
// any bundled Threadify skill (legacy threadify-cli or any canonical skill under
// skills/<name>, .agents/skills/<name>, .claude/skills/<name>, etc.).
func isExcludedSkillPath(relSlash string) bool {
	clean := strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(relSlash)), "/")
	if clean == "" || clean == "." {
		return false
	}
	segs := strings.Split(clean, "/")
	for i := 0; i+1 < len(segs); i++ {
		if strings.EqualFold(segs[i], "skills") && isBundledSkillName(segs[i+1]) {
			return true
		}
	}
	return false
}

func isBundledSkillName(name string) bool {
	if strings.EqualFold(name, legacyBundledSkillRoot) {
		return true
	}
	for _, bundled := range skillbundle.SkillNames() {
		if strings.EqualFold(name, bundled) {
			return true
		}
	}
	return false
}

// isExcludedSkillInMount checks skills/threadify-cli exclusion inside a mounted
// skill directory, including when the mounted directory itself is named "skills".
func isExcludedSkillInMount(mountRoot, relSlash string) bool {
	if isExcludedSkillPath(relSlash) {
		return true
	}
	if strings.EqualFold(filepath.Base(mountRoot), "skills") && relSlash != "" && relSlash != "." {
		return isExcludedSkillPath("skills/" + relSlash)
	}
	return false
}

// isAlwaysReadableRepoPath reports whether a repo-relative path belongs to a
// framework skill/doc location that remains readable even if ignored by
// .gitignore. Secret, binary, size, restricted-dir, and skills/threadify-cli
// rules still apply unconditionally.
func isAlwaysReadableRepoPath(relSlash string, isDir bool) bool {
	clean := strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(relSlash)), "/")
	if clean == "" || clean == "." {
		return false
	}
	if !isDir && (clean == "AGENTS.md" || clean == "CLAUDE.md") {
		return true
	}
	for _, prefix := range gitignoreBypassDirPrefixes {
		if clean == prefix || strings.HasPrefix(clean, prefix+"/") {
			return true
		}
	}
	return false
}

// shouldTraverseIgnoredRepoDir reports whether WalkDir should still descend
// into a gitignored directory because it is an allowlisted framework skill
// directory or an ancestor of one (e.g. .agents -> .agents/skills).
func shouldTraverseIgnoredRepoDir(relSlash string) bool {
	clean := strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(relSlash)), "/")
	if clean == "" || clean == "." {
		return false
	}
	for _, prefix := range gitignoreBypassDirPrefixes {
		if clean == prefix || strings.HasPrefix(clean, prefix+"/") || strings.HasPrefix(prefix, clean+"/") {
			return true
		}
	}
	return false
}

func expandHomePath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", errors.New("--skill path cannot be empty")
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory for --skill %q: %w", raw, err)
		}
		if p == "~" {
			return home, nil
		}
		return filepath.Join(home, p[2:]), nil
	}
	return p, nil
}

func isHomeDir(resolved string, info os.FileInfo) bool {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return false
	}
	if homeAbs, absErr := filepath.Abs(home); absErr == nil {
		homeClean := filepath.Clean(homeAbs)
		if resolved == homeClean {
			return true
		}
		if homeResolved, evalErr := filepath.EvalSymlinks(homeClean); evalErr == nil {
			if resolved == filepath.Clean(homeResolved) {
				return true
			}
		}
	}
	if homeInfo, statErr := os.Stat(home); statErr == nil && info != nil {
		if os.SameFile(homeInfo, info) {
			return true
		}
	}
	return false
}

func sanitizeSkillSlug(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	prevDash := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	slug := strings.Trim(b.String(), "-_")
	if slug == "" {
		return "skill"
	}
	return slug
}

func isGenericSkillFileName(base string) bool {
	switch strings.ToLower(base) {
	case "skill.md", "readme.md", "index.md", "instructions.md":
		return true
	default:
		return false
	}
}

func deriveSkillSlug(resolved string, isFile bool) string {
	base := filepath.Base(resolved)
	if !isFile {
		return sanitizeSkillSlug(base)
	}
	if isGenericSkillFileName(base) {
		parent := filepath.Dir(resolved)
		if parent != resolved {
			parentInfo, _ := os.Stat(parent)
			if filepath.Dir(parent) != parent && !isHomeDir(parent, parentInfo) {
				parentBase := filepath.Base(parent)
				if !strings.EqualFold(parentBase, "skills") {
					if slug := sanitizeSkillSlug(parentBase); slug != "" && slug != "skill" {
						return slug
					}
				}
			}
		}
	}
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if stem != "" {
		return sanitizeSkillSlug(stem)
	}
	return sanitizeSkillSlug(base)
}

func resolveMountedSkills(rawPaths []string) ([]mountedSkill, error) {
	return resolveMounts(rawPaths, skillsMountSpec.flagName)
}

func isMountedSkillPath(raw string) bool {
	return isMountedPrefix(raw, mountedSkillsPrefix)
}

func parseMountedSkillPath(raw string) (slug, subRel string, err error) {
	return parseMountedPath(raw, skillsMountSpec.prefix, skillsMountSpec.label)
}

// resolvePathSymlinks walks up to the deepest existing path component via Lstat
// (so dangling symlinks are never skipped as non-existent), resolves symlinks on
// that ancestor, and rejoins the missing suffix.
func resolvePathSymlinks(candidate, raw string) (string, error) {
	cur := candidate
	var missing []string
	for {
		_, err := os.Lstat(cur)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("invalid path %q: %w", raw, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("path %q cannot be resolved", raw)
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
	}

	resolvedAncestor, err := filepath.EvalSymlinks(cur)
	if err != nil {
		return "", fmt.Errorf("path %q cannot be resolved safely", raw)
	}
	resolved := resolvedAncestor
	for i := len(missing) - 1; i >= 0; i-- {
		resolved = filepath.Join(resolved, missing[i])
	}
	return filepath.Clean(resolved), nil
}

// resolvePathWithinRoot cleans raw against baseForRel, resolves symlinks on the
// deepest existing ancestor (rejecting dangling symlinks), and ensures the
// final resolved path stays within root.
func resolvePathWithinRoot(root, raw, baseForRel string) (string, string, error) {
	if strings.ContainsRune(raw, '\x00') {
		return "", "", errors.New("path contains NUL byte")
	}
	var candidate string
	if filepath.IsAbs(raw) {
		candidate = filepath.Clean(raw)
	} else {
		candidate = filepath.Clean(filepath.Join(baseForRel, raw))
	}

	resolved, err := resolvePathSymlinks(candidate, raw)
	if err != nil {
		return "", "", err
	}

	if !isWithinDir(root, resolved) {
		return "", "", fmt.Errorf("path %q escapes allowed root", raw)
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil {
		return "", "", fmt.Errorf("path %q escapes allowed root", raw)
	}
	relSlash := filepath.ToSlash(rel)
	if relSlash == "." {
		relSlash = ""
	}
	return resolved, relSlash, nil
}

func isExampleFileName(lowerBase string) bool {
	for _, tag := range []string{".example", ".sample", ".template"} {
		if strings.HasSuffix(lowerBase, tag) || strings.Contains(lowerBase, tag+".") {
			return true
		}
	}
	return false
}

func isEnvFile(lowerBase string) bool {
	return lowerBase == ".env" || strings.HasPrefix(lowerBase, ".env.")
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func isSecretKeywordFile(lowerBase string) bool {
	if !strings.Contains(lowerBase, "secret") && !strings.Contains(lowerBase, "credential") {
		return false
	}
	return !isExampleFileName(lowerBase)
}

// isSecretFile reports whether a file path is blocked by the hard secret denylist.
func isSecretFile(filePath string) bool {
	base := strings.ToLower(filepath.Base(filePath))
	if base == "" || base == "." || base == "/" {
		return false
	}
	if isEnvFile(base) {
		return !allowedEnvExampleNames[base]
	}
	if secretExactNames[base] || secretFileExts[strings.ToLower(filepath.Ext(base))] {
		return true
	}
	return hasAnyPrefix(base, sshKeyPrefixes) || isSecretKeywordFile(base)
}

func isBinaryFile(absPath string) (bool, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf := make([]byte, binaryCheckBytes)
	n, err := f.Read(buf)
	if err != nil && err != io.EOF {
		return false, err
	}
	return bytes.IndexByte(buf[:n], 0) >= 0, nil
}

// --- Gitignore matching ---

type gitignoreRule struct {
	baseRel  string // slash-separated dir relative to repoRoot, "" for root
	pattern  string
	negated  bool
	dirOnly  bool
	anchored bool
}

func stripGitignoreNegation(line string) (string, bool) {
	if strings.HasPrefix(line, "!") {
		return line[1:], true
	}
	if strings.HasPrefix(line, `\#`) || strings.HasPrefix(line, `\!`) {
		return line[1:], false
	}
	return line, false
}

func parseGitignoreLine(rawLine, baseRel string) (gitignoreRule, bool) {
	line := strings.TrimSuffix(rawLine, "\r")
	if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
		return gitignoreRule{}, false
	}
	line = trimUnescapedTrailingSpaces(line)
	line, negated := stripGitignoreNegation(line)
	dirOnly := strings.HasSuffix(line, "/")
	line = strings.TrimRight(line, "/")
	anchored := strings.Contains(line, "/")
	line = strings.TrimLeft(line, "/")
	if line == "" {
		return gitignoreRule{}, false
	}
	return gitignoreRule{
		baseRel:  baseRel,
		pattern:  line,
		negated:  negated,
		dirOnly:  dirOnly,
		anchored: anchored,
	}, true
}

func parseGitignoreFile(absPath, baseRel string) []gitignoreRule {
	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil
	}
	var rules []gitignoreRule
	for _, rawLine := range strings.Split(string(data), "\n") {
		if rule, ok := parseGitignoreLine(rawLine, baseRel); ok {
			rules = append(rules, rule)
		}
	}
	return rules
}

func trimUnescapedTrailingSpaces(s string) string {
	end := len(s)
	for end > 0 && s[end-1] == ' ' {
		// Count preceding backslashes.
		bs := 0
		for i := end - 2; i >= 0 && s[i] == '\\'; i-- {
			bs++
		}
		if bs%2 == 1 {
			break
		}
		end--
	}
	return strings.ReplaceAll(s[:end], `\ `, " ")
}

func (r gitignoreRule) matches(relSlash string, isDir bool) bool {
	if r.dirOnly && !isDir {
		return false
	}
	subRel := relSlash
	if r.baseRel != "" {
		prefix := r.baseRel + "/"
		if !strings.HasPrefix(relSlash, prefix) {
			return false
		}
		subRel = relSlash[len(prefix):]
	}
	if subRel == "" {
		return false
	}
	if !r.anchored {
		return globMatchPath(r.pattern, path.Base(subRel))
	}
	return globMatchPath(r.pattern, subRel)
}

type globMatcher struct {
	patSegs []string
	tarSegs []string
	memo    []byte // 0 = unvisited, 1 = false, 2 = true
}

func matchGlobSegment(patSeg, tarSeg string) bool {
	segPat := strings.ReplaceAll(patSeg, "**", "*")
	matched, err := path.Match(segPat, tarSeg)
	return err == nil && matched
}

func (m *globMatcher) eval(pi, ti int) bool {
	pLen, tLen := len(m.patSegs), len(m.tarSegs)
	if pi == pLen {
		return ti == tLen
	}
	if m.patSegs[pi] == "**" {
		// Match zero segments or consume one segment and keep matching.
		return m.match(pi+1, ti) || (ti < tLen && m.match(pi, ti+1))
	}
	if ti == tLen {
		return false
	}
	return matchGlobSegment(m.patSegs[pi], m.tarSegs[ti]) && m.match(pi+1, ti+1)
}

func (m *globMatcher) match(pi, ti int) bool {
	idx := pi*(len(m.tarSegs)+1) + ti
	if m.memo[idx] != 0 {
		return m.memo[idx] == 2
	}
	ok := m.eval(pi, ti)
	if ok {
		m.memo[idx] = 2
	} else {
		m.memo[idx] = 1
	}
	return ok
}

// globMatchPath matches a slash-separated glob pattern supporting *, ?, [...],
// and ** (matching zero or more path segments) in O(P*T) time.
func globMatchPath(pattern, target string) bool {
	pattern = strings.TrimPrefix(path.Clean("/"+pattern), "/")
	target = strings.TrimPrefix(path.Clean("/"+target), "/")
	if pattern == "" || target == "" {
		return pattern == target
	}
	patSegs := strings.Split(pattern, "/")
	tarSegs := strings.Split(target, "/")
	m := globMatcher{
		patSegs: patSegs,
		tarSegs: tarSegs,
		memo:    make([]byte, (len(patSegs)+1)*(len(tarSegs)+1)),
	}
	return m.match(0, 0)
}

func evalGitignoreRules(rules []gitignoreRule, relSlash string, isDir bool) bool {
	ignored := false
	for _, r := range rules {
		if r.matches(relSlash, isDir) {
			ignored = !r.negated
		}
	}
	return ignored
}

type gitignoreCache struct {
	root   string
	byDir  map[string][]gitignoreRule
	loaded map[string]bool
}

func newGitignoreCache(root string) *gitignoreCache {
	return &gitignoreCache{
		root:   root,
		byDir:  map[string][]gitignoreRule{},
		loaded: map[string]bool{},
	}
}

func (g *gitignoreCache) rulesForDir(relDir string) []gitignoreRule {
	if g.loaded[relDir] {
		return g.byDir[relDir]
	}
	g.loaded[relDir] = true
	dirAbs := g.root
	if relDir != "" {
		dirAbs = filepath.Join(g.root, filepath.FromSlash(relDir))
	}
	rules := parseGitignoreFile(filepath.Join(dirAbs, ".gitignore"), relDir)
	g.byDir[relDir] = rules
	return rules
}

// rulesAlongAncestors collects .gitignore rules from repoRoot down to relDir.
func (g *gitignoreCache) rulesAlongAncestors(relDir string) []gitignoreRule {
	var all []gitignoreRule
	all = append(all, g.rulesForDir("")...)
	if relDir == "" || relDir == "." {
		return all
	}
	parts := strings.Split(relDir, "/")
	cur := ""
	for _, part := range parts {
		if cur == "" {
			cur = part
		} else {
			cur += "/" + part
		}
		all = append(all, g.rulesForDir(cur)...)
	}
	return all
}

// isIgnored checks relSlash and all of its ancestor directories against .gitignore files.
func (g *gitignoreCache) isIgnored(relSlash string, isDir bool) bool {
	if relSlash == "" || relSlash == "." {
		return false
	}
	parts := strings.Split(relSlash, "/")
	var rules []gitignoreRule
	rules = append(rules, g.rulesForDir("")...)
	cur := ""
	for i, part := range parts {
		if cur == "" {
			cur = part
		} else {
			cur += "/" + part
		}
		entryIsDir := isDir || i < len(parts)-1
		if evalGitignoreRules(rules, cur, entryIsDir) {
			return true
		}
		if i < len(parts)-1 {
			rules = append(rules, g.rulesForDir(cur)...)
		}
	}
	return false
}

const maxBraceExpansions = 64

func findBraceGroup(s string) (int, int) {
	open, depth := -1, 0
	for i := 0; i < len(s); i++ {
		if s[i] == '{' {
			if depth == 0 {
				open = i
			}
			depth++
		} else if s[i] == '}' && depth > 0 {
			depth--
			if depth == 0 {
				return open, i
			}
		}
	}
	return -1, -1
}

func splitBraceOptions(body string) []string {
	var parts []string
	start, depth := 0, 0
	for i := 0; i < len(body); i++ {
		switch body[i] {
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, body[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, body[start:])
	return parts
}

func expandBracePatterns(pattern string, limit int) []string {
	out := []string{pattern}
	for i := 0; i < len(out); {
		cur := out[i]
		open, closeIdx := findBraceGroup(cur)
		if open < 0 {
			i++
			continue
		}
		opts := splitBraceOptions(cur[open+1 : closeIdx])
		if len(opts) < 2 || len(out)-1+len(opts) > limit {
			i++
			continue
		}
		prefix, suffix := cur[:open], cur[closeIdx+1:]
		expanded := make([]string, 0, len(opts))
		for _, opt := range opts {
			expanded = append(expanded, prefix+opt+suffix)
		}
		out = append(out[:i], append(expanded, out[i+1:]...)...)
	}
	return out
}

func matchesSingleFilePattern(pattern, relSlash string) bool {
	if !strings.Contains(pattern, "/") {
		return globMatchPath(pattern, path.Base(relSlash))
	}
	return globMatchPath(strings.TrimPrefix(pattern, "./"), relSlash)
}

func matchesFilePattern(pattern, relSlash string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return true
	}
	pattern = filepath.ToSlash(pattern)
	for _, candidate := range expandBracePatterns(pattern, maxBraceExpansions) {
		if matchesSingleFilePattern(candidate, relSlash) {
			return true
		}
	}
	return false
}

// --- Tool Dispatcher ---

func (s *repoSandbox) execute(ctx context.Context, name string, args map[string]any) map[string]any {
	if args == nil {
		args = map[string]any{}
	}
	if res, ok := s.executeReadTool(ctx, name, args); ok {
		return res
	}
	return s.executeActionTool(ctx, name, args)
}

func (s *repoSandbox) executeReadTool(ctx context.Context, name string, args map[string]any) (map[string]any, bool) {
	switch name {
	case "repo_list_files":
		return s.toolListFiles(args), true
	case "repo_search":
		return s.toolSearch(args), true
	case "repo_read_file":
		return s.toolReadFile(args), true
	case "read_pdf":
		return s.toolReadPDF(args), true
	case "fetch_url":
		return s.toolFetchURL(ctx, args), true
	default:
		return nil, false
	}
}

func (s *repoSandbox) executeActionTool(ctx context.Context, name string, args map[string]any) map[string]any {
	if s.readOnly && isBlockedReadOnlyAction(name) {
		return map[string]any{"ok": false, "error": name + " is disabled in --read-only mode"}
	}
	switch name {
	case "ask_question":
		return s.toolAskQuestion(ctx, args)
	case "test_rulebook_draft":
		return s.toolTestRulebookDraft(ctx, args)
	case "propose_rulebook":
		return s.toolProposeRulebook(ctx, args)
	case "propose_code_change":
		return s.toolProposeCodeChange(ctx, args)
	case "repo_run_command":
		return s.toolRunCommand(ctx, args)
	default:
		return map[string]any{"ok": false, "error": "unknown CLI tool"}
	}
}

func isBlockedReadOnlyAction(name string) bool {
	switch name {
	case "ask_question", "propose_rulebook", "propose_code_change", "repo_run_command":
		return true
	default:
		return false
	}
}

func (s *repoSandbox) activeUI() *agentUI {
	if s.ui != nil {
		return s.ui
	}
	return newAgentUI(s.out, s.stderr, s.jsonOut, false)
}

func pluralWord(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

func argString(args map[string]any, key string) string {
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	if str, ok := v.(string); ok {
		return str
	}
	return fmt.Sprintf("%v", v)
}

func argBool(args map[string]any, key string) bool {
	v, ok := args[key]
	if !ok || v == nil {
		return false
	}
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return strings.EqualFold(strings.TrimSpace(b), "true")
	default:
		return false
	}
}

func argIntClamped(args map[string]any, key string, def, minVal, maxVal int) int {
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	var n int
	switch t := v.(type) {
	case float64:
		n = int(t)
	case int:
		n = t
	case int64:
		n = int(t)
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(t))
		if err != nil {
			return def
		}
		n = parsed
	default:
		return def
	}
	if n < minVal {
		return minVal
	}
	if n > maxVal {
		return maxVal
	}
	return n
}

func argStringSlice(args map[string]any, key string) []string {
	v, ok := args[key]
	if !ok || v == nil {
		return nil
	}
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if str, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(str); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	default:
		return nil
	}
}

func validateRawReadablePath(raw string) error {
	if hasParentSegment(raw) {
		return fmt.Errorf("path %q must not traverse parent directories", raw)
	}
	if isExcludedSkillPath(raw) {
		return fmt.Errorf("access to excluded skill path %q is blocked", raw)
	}
	// Check secret denylist on requested basename BEFORE symlink resolution too.
	if isSecretFile(raw) {
		return fmt.Errorf("access to sensitive file %q is blocked", raw)
	}
	return nil
}

func validateResolvedReadablePath(absPath, relSlash string) error {
	if hasSkippedDirSegment(relSlash) && !isAllowedReadOnlyDotSDKPath(relSlash) {
		clean := strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(relSlash)), "/")
		if clean == ".harnest" || strings.HasPrefix(clean, ".harnest/") {
			return fmt.Errorf("access to restricted path %q is blocked (read-only SDK types are available under \".harnest/sdk\")", relSlash)
		}
		return fmt.Errorf("access to restricted path %q is blocked", relSlash)
	}
	if isExcludedSkillPath(relSlash) {
		return fmt.Errorf("access to excluded skill path %q is blocked", relSlash)
	}
	if isSecretFile(absPath) {
		return fmt.Errorf("access to sensitive file %q is blocked", relSlash)
	}
	return nil
}

func (s *repoSandbox) checkGitignoreReadable(relSlash string, isDir bool) error {
	if isAlwaysReadableRepoPath(relSlash, isDir) || isAllowedReadOnlyDotSDKPath(relSlash) || (isDir && shouldTraverseIgnoredRepoDir(relSlash)) {
		return nil
	}
	gi := newGitignoreCache(s.repoRoot)
	if gi.isIgnored(relSlash, isDir) {
		return fmt.Errorf("path %q is ignored by .gitignore", relSlash)
	}
	return nil
}

// resolveReadablePath validates a requested path for read/list/search tools.
func (s *repoSandbox) resolveReadablePath(raw string) (absPath, relSlash string, info os.FileInfo, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "." {
		st, statErr := os.Stat(s.repoRoot)
		if statErr != nil {
			return "", "", nil, statErr
		}
		return s.repoRoot, "", st, nil
	}
	if err := validateRawReadablePath(raw); err != nil {
		return "", "", nil, err
	}
	absPath, relSlash, err = resolvePathWithinRoot(s.repoRoot, raw, s.repoRoot)
	if err != nil {
		return "", "", nil, err
	}
	if err := validateResolvedReadablePath(absPath, relSlash); err != nil {
		return "", "", nil, err
	}
	info, err = os.Stat(absPath)
	if err != nil {
		return "", "", nil, err
	}
	if err := s.checkGitignoreReadable(relSlash, info.IsDir()); err != nil {
		return "", "", nil, err
	}
	return absPath, relSlash, info, nil
}

func relWithinRepo(root, p string) (string, bool) {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func shouldSkipWalkDir(name, relSlash string, gi *gitignoreCache, allowDotSDK bool) bool {
	if allowDotSDK && isAllowedReadOnlyDotSDKPath(relSlash) {
		return isExcludedSkillPath(relSlash)
	}
	if agentSkippedDirs[name] || hasSkippedDirSegment(relSlash) || isExcludedSkillPath(relSlash) {
		return true
	}
	return !shouldTraverseIgnoredRepoDir(relSlash) && gi.isIgnored(relSlash, true)
}

func isWalkFileIgnored(relSlash string, gi *gitignoreCache) bool {
	return !isAlwaysReadableRepoPath(relSlash, false) && gi.isIgnored(relSlash, false)
}

func (s *repoSandbox) isWalkTargetBlocked(relSlash, absPath string, gi *gitignoreCache, allowDotSDK bool) bool {
	if allowDotSDK && isAllowedReadOnlyDotSDKPath(relSlash) {
		return isExcludedSkillPath(relSlash) || isSecretFile(absPath)
	}
	if hasSkippedDirSegment(relSlash) || isExcludedSkillPath(relSlash) || isSecretFile(absPath) {
		return true
	}
	return isWalkFileIgnored(relSlash, gi)
}

func (s *repoSandbox) isWalkEntryBlocked(relSlash, resolved string, gi *gitignoreCache, allowDotSDK bool) bool {
	return isSecretFile(relSlash) || s.isWalkTargetBlocked(relSlash, resolved, gi, allowDotSDK)
}

func (s *repoSandbox) resolveWalkSymlink(p string, gi *gitignoreCache, allowDotSDK bool) (string, bool) {
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", false
	}
	r = filepath.Clean(r)
	if !isWithinDir(s.repoRoot, r) {
		return "", false
	}
	targetRel, err := filepath.Rel(s.repoRoot, r)
	if err != nil {
		return "", false
	}
	targetRelSlash := filepath.ToSlash(targetRel)
	if s.isWalkTargetBlocked(targetRelSlash, r, gi, allowDotSDK) {
		return "", false
	}
	st, err := os.Stat(r)
	if err != nil || !st.Mode().IsRegular() || !fileSizeAllowedForWalk(r, st.Size()) {
		return "", false
	}
	return r, true
}

func (s *repoSandbox) resolveWalkFileEntry(p string, d fs.DirEntry, gi *gitignoreCache, allowDotSDK bool) (string, bool) {
	if d.Type()&os.ModeSymlink != 0 {
		return s.resolveWalkSymlink(p, gi, allowDotSDK)
	}
	if !d.Type().IsRegular() {
		return "", false
	}
	info, err := d.Info()
	if err != nil || !fileSizeAllowedForWalk(p, info.Size()) {
		return "", false
	}
	return p, true
}

func (s *repoSandbox) visitWalkEntry(p string, d fs.DirEntry, walkErr error, gi *gitignoreCache, allowDotSDK bool, fn func(absPath, relSlash string) error) error {
	if walkErr != nil || p == s.repoRoot {
		return nil
	}
	relSlash, ok := relWithinRepo(s.repoRoot, p)
	if !ok {
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	}
	if d.IsDir() {
		if shouldSkipWalkDir(d.Name(), relSlash, gi, allowDotSDK) {
			return filepath.SkipDir
		}
		return nil
	}
	// Skip non-regular files except symlinks that resolve safely inside repoRoot.
	resolved, ok := s.resolveWalkFileEntry(p, d, gi, allowDotSDK)
	if !ok {
		return nil
	}
	if s.isWalkEntryBlocked(relSlash, resolved, gi, allowDotSDK) {
		return nil
	}
	return fn(resolved, relSlash)
}

// safeWalkFiles invokes fn for every readable, non-secret file <= 1 MiB under startAbs.
func (s *repoSandbox) safeWalkFiles(startAbs string, fn func(absPath, relSlash string) error) error {
	gi := newGitignoreCache(s.repoRoot)
	startRel, _ := relWithinRepo(s.repoRoot, startAbs)
	allowDotSDK := isAllowedReadOnlyDotSDKPath(startRel)
	return filepath.WalkDir(startAbs, func(p string, d fs.DirEntry, walkErr error) error {
		return s.visitWalkEntry(p, d, walkErr, gi, allowDotSDK, fn)
	})
}

type resolvedSkillTarget struct {
	allSkills bool
	skill     mountedSkill
	absPath   string
	virtPath  string
	isDir     bool
	info      os.FileInfo
}

func (s *repoSandbox) resolveMountedSkillTarget(raw string) (resolvedSkillTarget, error) {
	return resolveMountedTarget(raw, s.skills, skillsMountSpec)
}

func (s *repoSandbox) walkMountedSkill(sk mountedSkill, startAbs string, fn func(absPath, virtPath string) error) error {
	return walkMountedEntry(sk, startAbs, skillsMountSpec, fn)
}

func (s *repoSandbox) walkAllMountedSkills(fn func(absPath, virtPath string) error) error {
	return walkMountedGroup(s.skills, skillsMountSpec, fn)
}

var errStopWalk = errors.New("stop walk")

func (s *repoSandbox) listMountedGroup(reqPath string, mounts []mountedSkill, spec mountSpec, collect func(*[]string) func(string, string) error) ([]string, error) {
	target, err := resolveMountedTarget(reqPath, mounts, spec)
	if err != nil {
		return nil, err
	}
	if !target.isDir {
		return nil, fmt.Errorf("%q is not a directory", target.virtPath)
	}
	var out []string
	if target.allSkills {
		_ = walkMountedGroup(mounts, spec, collect(&out))
	} else {
		_ = walkMountedEntry(target.skill, target.absPath, spec, collect(&out))
	}
	sort.Strings(out)
	return out, nil
}

func (s *repoSandbox) listRepoAndMounts(reqPath string, collect func(*[]string) func(string, string) error, truncated *bool) ([]string, error) {
	startAbs, _, info, err := s.resolveReadablePath(reqPath)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%q is not a directory", reqPath)
	}
	var files []string
	_ = s.safeWalkFiles(startAbs, collect(&files))
	sort.Strings(files)
	if reqPath != "" {
		return files, nil
	}
	files = appendSortedMountFiles(files, s.skills, skillsMountSpec, collect, truncated)
	files = appendSortedMountFiles(files, s.docs, docsMountSpec, collect, truncated)
	return files, nil
}

func appendSortedMountFiles(files []string, mounts []mountedSkill, spec mountSpec, collect func(*[]string) func(string, string) error, truncated *bool) []string {
	if *truncated || len(mounts) == 0 {
		return files
	}
	var extra []string
	_ = walkMountedGroup(mounts, spec, collect(&extra))
	sort.Strings(extra)
	return append(files, extra...)
}

func formatListFilesDetail(reqPath, pattern string, count int, truncated bool) string {
	plus := ""
	if truncated {
		plus = "+"
	}
	countStr := fmt.Sprintf("(%d%s %s)", count, plus, pluralWord(count, "file", "files"))
	parts := make([]string, 0, 3)
	if reqPath != "" {
		parts = append(parts, reqPath)
	}
	if pattern != "" {
		parts = append(parts, pattern)
	}
	return strings.Join(append(parts, countStr), " ")
}

func (s *repoSandbox) toolListFiles(args map[string]any) map[string]any {
	reqPath := strings.TrimSpace(argString(args, "path"))
	pattern := strings.TrimSpace(argString(args, "pattern"))
	limit := argIntClamped(args, "limit", defaultListFilesLim, 1, maxListFilesLimit)
	ui := s.activeUI()

	total := 0
	truncated := false
	collect := func(dst *[]string) func(absPath, displayPath string) error {
		return func(absPath, displayPath string) error {
			if !matchesFilePattern(pattern, displayPath) || !isListableFile(absPath) {
				return nil
			}
			if total >= limit {
				truncated = true
				return errStopWalk
			}
			total++
			*dst = append(*dst, displayPath)
			return nil
		}
	}

	var (
		files []string
		err   error
	)
	if mounts, spec, ok := s.mountGroupForPath(reqPath); ok {
		files, err = s.listMountedGroup(reqPath, mounts, spec, collect)
	} else {
		files, err = s.listRepoAndMounts(reqPath, collect, &truncated)
	}
	if err != nil {
		ui.PrintLocalTool("list_files", truncateRunes(err.Error(), 60), false)
		return map[string]any{"ok": false, "error": err.Error()}
	}
	if files == nil {
		files = []string{}
	}
	ui.PrintLocalTool("list_files", formatListFilesDetail(reqPath, pattern, len(files), truncated), true)
	return map[string]any{
		"ok":        true,
		"root_name": s.rootName,
		"files":     files,
		"truncated": truncated,
	}
}

func isListableFile(absPath string) bool {
	if isPDFFile(absPath) {
		return true
	}
	bin, err := isBinaryFile(absPath)
	return err == nil && !bin
}

func truncateRunes(s string, maxChars int) string {
	if maxChars <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxChars {
		return s
	}
	if maxChars <= 3 {
		return string(runes[:maxChars])
	}
	return string(runes[:maxChars-3]) + "..."
}

type searchMatch struct {
	Path string `json:"path"`
	Page int    `json:"page,omitempty"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

type searchCollector struct {
	filePattern string
	matcher     lineMatcher
	maxResults  int
	matches     []searchMatch
	totalBytes  int
	truncated   bool
}

func (sc *searchCollector) scanFile(absPath, relSlash string) error {
	if !matchesFilePattern(sc.filePattern, relSlash) {
		return nil
	}
	if isPDFFile(absPath) {
		return sc.scanPDF(absPath, relSlash)
	}
	text, ok := readSearchableText(absPath)
	if !ok {
		return nil
	}
	return sc.scanLines(text, relSlash)
}

func (sc *searchCollector) scanPDF(absPath, relSlash string) error {
	remMatches := sc.maxResults - len(sc.matches)
	remBytes := maxReadBytes - sc.totalBytes
	if remMatches <= 0 || remBytes <= 0 {
		sc.truncated = true
		return errStopWalk
	}
	pdfMatches, used, hitCap, err := searchPDFFile(absPath, relSlash, sc.matcher.lowerQuery, sc.matcher.re, remMatches, remBytes)
	if err != nil {
		return nil
	}
	for _, m := range pdfMatches {
		sc.matches = append(sc.matches, searchMatch{Path: m.Path, Page: m.Page, Line: m.Line, Text: m.Text})
	}
	sc.totalBytes += used
	if hitCap {
		sc.truncated = true
		return errStopWalk
	}
	return nil
}

func (sc *searchCollector) scanLines(text, relSlash string) error {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for idx, line := range lines {
		if !sc.matcher.matches(line) {
			continue
		}
		if len(sc.matches) >= sc.maxResults {
			sc.truncated = true
			return errStopWalk
		}
		clipped := truncateRunes(line, maxSearchLineChars)
		entryBytes := len(relSlash) + len(clipped) + 16
		if sc.totalBytes+entryBytes > maxReadBytes {
			sc.truncated = true
			return errStopWalk
		}
		sc.totalBytes += entryBytes
		sc.matches = append(sc.matches, searchMatch{Path: relSlash, Line: idx + 1, Text: clipped})
	}
	return nil
}

func readSearchableText(absPath string) (string, bool) {
	bin, err := isBinaryFile(absPath)
	if err != nil || bin {
		return "", false
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return "", false
	}
	if isBPMNFile(absPath) {
		if len(data) > maxBPMNFileSize {
			return "", false
		}
		text, _ := stripBPMNDiagram(data)
		return text, true
	}
	if len(data) > maxRepoFileSize {
		return "", false
	}
	return string(data), true
}

func buildSearchMatcher(query string, useRegex bool) (lineMatcher, error) {
	if !useRegex {
		return lineMatcher{lowerQuery: strings.ToLower(query)}, nil
	}
	re, err := regexp.Compile(query)
	if err != nil {
		return lineMatcher{}, fmt.Errorf("invalid regex: %w", err)
	}
	return lineMatcher{lowerQuery: strings.ToLower(query), re: re}, nil
}

func (s *repoSandbox) searchMountedGroup(reqPath string, mounts []mountedSkill, spec mountSpec, sc *searchCollector) error {
	target, err := resolveMountedTarget(reqPath, mounts, spec)
	if err != nil {
		return err
	}
	if target.allSkills {
		_ = walkMountedGroup(mounts, spec, sc.scanFile)
		return nil
	}
	if target.isDir {
		_ = walkMountedEntry(target.skill, target.absPath, spec, sc.scanFile)
		return nil
	}
	if target.info != nil && !fileSizeAllowedForWalk(target.absPath, target.info.Size()) {
		return fmt.Errorf("file %q exceeds size limit", target.virtPath)
	}
	_ = sc.scanFile(target.absPath, target.virtPath)
	return nil
}

func (s *repoSandbox) searchRepoAndMounts(reqPath string, sc *searchCollector) error {
	startAbs, startRel, info, err := s.resolveReadablePath(reqPath)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		if !fileSizeAllowedForWalk(startAbs, info.Size()) {
			return fmt.Errorf("file %q exceeds 1 MiB limit", startRel)
		}
		_ = sc.scanFile(startAbs, startRel)
		return nil
	}
	_ = s.safeWalkFiles(startAbs, sc.scanFile)
	if reqPath != "" || sc.truncated {
		return nil
	}
	if len(s.skills) > 0 {
		_ = walkMountedGroup(s.skills, skillsMountSpec, sc.scanFile)
	}
	if !sc.truncated && len(s.docs) > 0 {
		_ = walkMountedGroup(s.docs, docsMountSpec, sc.scanFile)
	}
	return nil
}

func formatSearchDetail(shortQuery, reqPath string, count int, truncated bool) string {
	plus := ""
	if truncated {
		plus = "+"
	}
	countStr := fmt.Sprintf("(%d%s %s)", count, plus, pluralWord(count, "match", "matches"))
	if reqPath != "" {
		return fmt.Sprintf("%q in %s %s", shortQuery, reqPath, countStr)
	}
	return fmt.Sprintf("%q %s", shortQuery, countStr)
}

func literalSearchRegexHint(query string, useRegex bool, matchCount int) string {
	if useRegex || matchCount > 0 {
		return ""
	}
	if strings.Contains(query, "|") || strings.Contains(query, ".*") {
		return "regex=false searched for this query literally and found 0 matches; pass regex=true for alternation ('|') or regular expressions."
	}
	return ""
}

func (s *repoSandbox) toolSearch(args map[string]any) map[string]any {
	ui := s.activeUI()
	query := argString(args, "query")
	if err := validateSearchQuery(query); err != nil {
		ui.PrintLocalTool("search", fmt.Sprintf("%q (%s)", truncateRunes(query, 32), err.Error()), false)
		return map[string]any{"ok": false, "error": err.Error()}
	}
	shortQuery := truncateRunes(query, 44)
	useRegex := argBool(args, "regex")
	matcher, err := buildSearchMatcher(query, useRegex)
	if err != nil {
		ui.PrintLocalTool("search", fmt.Sprintf("%q (%s)", shortQuery, truncateRunes(err.Error(), 40)), false)
		return map[string]any{"ok": false, "error": err.Error()}
	}

	reqPath := strings.TrimSpace(argString(args, "path"))
	sc := &searchCollector{
		filePattern: strings.TrimSpace(argString(args, "file_pattern")),
		matcher:     matcher,
		maxResults:  argIntClamped(args, "max_results", defaultSearchLim, 1, maxSearchResultsLim),
		matches:     make([]searchMatch, 0),
	}

	if mounts, spec, ok := s.mountGroupForPath(reqPath); ok {
		err = s.searchMountedGroup(reqPath, mounts, spec, sc)
	} else {
		err = s.searchRepoAndMounts(reqPath, sc)
	}
	if err != nil {
		ui.PrintLocalTool("search", fmt.Sprintf("%q (%s)", shortQuery, truncateRunes(err.Error(), 40)), false)
		return map[string]any{"ok": false, "error": err.Error()}
	}

	ui.PrintLocalTool("search", formatSearchDetail(shortQuery, reqPath, len(sc.matches), sc.truncated), true)
	res := map[string]any{"ok": true, "matches": sc.matches, "truncated": sc.truncated}
	if hint := literalSearchRegexHint(query, useRegex, len(sc.matches)); hint != "" {
		res["hint"] = hint
	}
	return res
}

func validateSearchQuery(query string) error {
	if query == "" {
		return errors.New("query is required")
	}
	if len(query) > maxSearchQueryLen {
		return fmt.Errorf("query exceeds maximum length (%d chars)", maxSearchQueryLen)
	}
	return nil
}

func readTextFileContent(absPath, relSlash string, size int64) (text string, diagramStripped bool, uiNote string, err error) {
	if isPDFFile(absPath) {
		return "", false, "use read_pdf", fmt.Errorf("%q is a PDF file; use read_pdf (supports page ranges) or repo_search (greps PDF text directly)", relSlash)
	}
	if err := checkTextFileSize(absPath, relSlash, size); err != nil {
		return "", false, truncateRunes(err.Error(), 48), err
	}
	bin, err := isBinaryFile(absPath)
	if err != nil {
		return "", false, truncateRunes(err.Error(), 48), err
	}
	if bin {
		return "", false, "binary file", fmt.Errorf("file %q appears to be binary", relSlash)
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return "", false, truncateRunes(err.Error(), 48), err
	}
	if isBPMNFile(absPath) {
		t, stripped := stripBPMNDiagram(data)
		return t, stripped, "", nil
	}
	return string(data), false, "", nil
}

func checkTextFileSize(absPath, relSlash string, size int64) error {
	if isBPMNFile(absPath) {
		if size > maxBPMNFileSize {
			return fmt.Errorf("file %q exceeds 16 MiB BPMN limit", relSlash)
		}
		return nil
	}
	if size > maxRepoFileSize {
		return fmt.Errorf("file %q exceeds 1 MiB limit", relSlash)
	}
	return nil
}

func sliceBoundedLines(lines []string, startLine, endLine, maxBytes int) (content string, actualEnd int, hitByteCap bool) {
	if endLine > len(lines) {
		endLine = len(lines)
	}
	var buf strings.Builder
	actualEnd = startLine - 1
	for ln := startLine; ln <= endLine; ln++ {
		line := lines[ln-1]
		need := len(line)
		if buf.Len() > 0 {
			need++
		}
		if buf.Len()+need > maxBytes {
			if buf.Len() == 0 {
				buf.WriteString(truncateBytesUTF8(line, maxBytes))
				actualEnd = ln
			}
			return buf.String(), actualEnd, true
		}
		if buf.Len() > 0 {
			buf.WriteByte('\n')
		}
		buf.WriteString(line)
		actualEnd = ln
	}
	return buf.String(), actualEnd, false
}

func (s *repoSandbox) toolReadFile(args map[string]any) map[string]any {
	ui := s.activeUI()
	reqPath := strings.TrimSpace(argString(args, "path"))
	if reqPath == "" {
		ui.PrintLocalTool("read", "(path is required)", false)
		return map[string]any{"ok": false, "error": "path is required"}
	}
	absPath, relSlash, info, err := s.resolveAnyReadableFile(reqPath)
	if err != nil {
		ui.PrintLocalTool("read", fmt.Sprintf("%s (%s)", fallbackLabel(relSlash, reqPath), truncateRunes(err.Error(), 48)), false)
		return map[string]any{"ok": false, "error": err.Error()}
	}
	text, diagramStripped, note, err := readTextFileContent(absPath, relSlash, info.Size())
	if err != nil {
		ui.PrintLocalTool("read", fmt.Sprintf("%s (%s)", relSlash, note), false)
		return map[string]any{"ok": false, "error": err.Error()}
	}

	lines := splitFileLines(text)
	totalLines := len(lines)
	startLine := argIntClamped(args, "start_line", 1, 1, 1<<30)
	endLine := argIntClamped(args, "end_line", startLine+maxReadLines-1, startLine, startLine+maxReadLines-1)
	if totalLines == 0 || startLine > totalLines {
		ui.PrintLocalTool("read", fmt.Sprintf("%s:%d-%d", relSlash, startLine, totalLines), true)
		return map[string]any{"ok": true, "path": relSlash, "start_line": startLine, "end_line": totalLines, "total_lines": totalLines, "content": "", "truncated": false}
	}

	content, actualEnd, hitByteCap := sliceBoundedLines(lines, startLine, endLine, maxReadBytes)
	ui.PrintLocalTool("read", fmt.Sprintf("%s:%d-%d", relSlash, startLine, actualEnd), true)
	res := map[string]any{
		"ok":          true,
		"path":        relSlash,
		"start_line":  startLine,
		"end_line":    actualEnd,
		"total_lines": totalLines,
		"content":     content,
		"truncated":   hitByteCap || actualEnd < totalLines,
	}
	if diagramStripped {
		res["diagram_stripped"] = true
	}
	return res
}

func splitFileLines(text string) []string {
	if text == "" {
		return nil
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func truncateBytesUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	b := []byte(s)
	n := maxBytes
	for n > 0 && (b[n]&0xC0) == 0x80 {
		n--
	}
	return string(b[:n])
}

func resolveOptionChoice(raw string, options []string) string {
	if len(options) == 0 {
		return raw
	}
	if idx, err := strconv.Atoi(raw); err == nil && idx >= 1 && idx <= len(options) {
		return options[idx-1]
	}
	return raw
}

func parseMultipleQuestionAnswers(raw string, options []string) []string {
	parts := strings.Split(raw, ",")
	answers := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		item := strings.TrimSpace(part)
		if item == "" {
			continue
		}
		item = resolveOptionChoice(item, options)
		if !seen[item] {
			seen[item] = true
			answers = append(answers, item)
		}
	}
	return answers
}

func (s *repoSandbox) readQuestionAnswer(ctx context.Context) (string, error) {
	lr := s.activeLineReader()
	if lr == nil {
		return "", errors.New("no interactive input available")
	}
	line, err := lr.ReadLine(ctx)
	if err != nil && err != io.EOF {
		return "", fmt.Errorf("read answer: %v", err)
	}
	raw := strings.TrimSpace(line)
	if err == io.EOF && raw == "" {
		return "", errors.New("no interactive input available (EOF)")
	}
	return raw, nil
}

func (s *repoSandbox) toolAskQuestion(ctx context.Context, args map[string]any) map[string]any {
	if s.autoApprove {
		s.activeUI().PrintLocalTool("ask", "disabled in --auto mode", false)
		return map[string]any{
			"ok":    false,
			"error": "ask_question is disabled in --auto mode; use sensible defaults if clear, or stop without editing and report what information is missing",
		}
	}
	question := strings.TrimSpace(argString(args, "question"))
	if question == "" {
		return map[string]any{"ok": false, "error": "question is required"}
	}
	options := argStringSlice(args, "options")
	multiple := argBool(args, "multiple")

	promptWriter := s.out
	if s.jsonOut {
		promptWriter = s.stderr
	}
	if promptWriter != nil {
		s.activeUI().PrintQuestionPrompt(promptWriter, question, options, multiple)
	}

	raw, err := s.readQuestionAnswer(ctx)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	s.recordUserURLs(raw)
	if multiple {
		return map[string]any{"ok": true, "answer": parseMultipleQuestionAnswers(raw, options)}
	}
	return map[string]any{"ok": true, "answer": resolveOptionChoice(raw, options)}
}

// virtualCompilePath picks an existing directory for esbuild's ResolveDir so
// compiling a draft never requires creating threadify/rulebooks before consent.
func (s *repoSandbox) virtualCompilePath(fileName string) string {
	dir := s.rulebooksDir
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		dir = s.repoRoot
	}
	return filepath.Join(dir, fileName)
}

func validateRulebookSource(source string) error {
	if strings.TrimSpace(source) == "" {
		return errors.New("source is required")
	}
	if len(source) > 4<<20 {
		return errors.New("source exceeds 4 MiB")
	}
	return nil
}

func draftRulebookFilename(name string) string {
	if name == "" || !scaffoldName.MatchString(name) {
		return "draft.rulebook.ts"
	}
	return name + ".rulebook.ts"
}

func compiledRulebookMeta(compiled compiledRulebook, fallbackName string) (string, []string) {
	rbName := compiled.Name
	if rbName == "" {
		rbName = fallbackName
	}
	rules := compiled.Rules
	if rules == nil {
		rules = []string{}
	}
	return rbName, rules
}

func mergeUniqueWarnings(groups ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, group := range groups {
		for _, w := range group {
			if w == "" || seen[w] {
				continue
			}
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

func backtestSkippedResult(rbName string, rules, warnings []string, reason string) map[string]any {
	res := map[string]any{
		"ok":               true,
		"compiled":         true,
		"rulebook":         rbName,
		"rules":            rules,
		"backtest_skipped": true,
		"reason":           reason,
	}
	if len(warnings) > 0 {
		res["warnings"] = warnings
	}
	return res
}

func formatDraftTestSummary(rbFile string, resp backtestRespDTO) string {
	if resp.ThreadsEvaluated == 0 {
		return rbFile + " (compiled, no threads matched)"
	}
	if resp.NewViolations > 0 {
		return fmt.Sprintf("%s (compiled, %s, %s)", rbFile, countOf(resp.ThreadsEvaluated, "thread"), countOf(resp.NewViolations, "new violation"))
	}
	if resp.CandidateViolations > 0 {
		return fmt.Sprintf("%s (compiled, %s, %s)", rbFile, countOf(resp.ThreadsEvaluated, "thread"), countOf(resp.CandidateViolations, "violation"))
	}
	return fmt.Sprintf("%s (compiled, %s)", rbFile, countOf(resp.ThreadsEvaluated, "thread"))
}

func buildDraftTestResult(rbName string, rules []string, resp backtestRespDTO) map[string]any {
	result := map[string]any{
		"ok":                   true,
		"compiled":             true,
		"rulebook":             rbName,
		"rules":                rules,
		"threads_tested":       resp.ThreadsEvaluated,
		"would_pass":           resp.WouldPass,
		"would_fail":           resp.WouldFail,
		"new_violations":       resp.NewViolations,
		"resolved_violations":  resp.ResolvedViolations,
		"unchanged_violations": resp.UnchangedViolations,
		"total_violations":     resp.CandidateViolations,
	}
	if resp.BaselineVersion != nil {
		result["baseline_version"] = *resp.BaselineVersion
	}
	if len(resp.Warnings) > 0 {
		result["warnings"] = resp.Warnings
	}
	if len(resp.Examples) > 0 {
		examples := resp.Examples
		if len(examples) > 5 {
			examples = examples[:5]
		}
		result["examples"] = examples
	}
	return result
}

// draftBacktestSelectors picks the threads a draft is tested against. Without a
// filter it uses the draft's own rulebook name, as `rule test` does. A new
// rulebook has no threads of its own, so the agent can select by step, refs or
// tag, or pass rulebook "*" for every rulebook.
func draftBacktestSelectors(args map[string]any, rbName, since string) (map[string]any, error) {
	opts := ruleTestOpts{
		Rulebook: strings.TrimSpace(argString(args, "rulebook")),
		Refs:     argStringSlice(args, "refs"),
		Step:     strings.TrimSpace(argString(args, "step")),
		Tag:      strings.TrimSpace(argString(args, "tag")),
		Since:    since,
		Limit:    argIntClamped(args, "limit", defaultDraftTestLim, 1, maxDraftTestLimit),
	}
	if opts.Rulebook == "" && len(opts.Refs) == 0 && opts.Step == "" && opts.Tag == "" {
		opts.Rulebook = rbName
	}
	selectors, err := ruleBuildTestSelectors(opts)
	if err != nil {
		return nil, err
	}
	for key, value := range selectors {
		if value == "" {
			delete(selectors, key)
		}
	}
	if len(opts.Refs) == 0 {
		delete(selectors, "refs")
	}
	return selectors, nil
}

func (s *repoSandbox) buildBacktestInput(compiled compiledRulebook, selectors map[string]any, args map[string]any) map[string]any {
	input := map[string]any{
		"compiled":  compiled.Compiled,
		"source":    compiled.Source,
		"selectors": selectors,
	}
	if overrides := s.localRulebookOverrides(compiled.Imports); len(overrides) > 0 {
		input["overrides"] = overrides
	}
	if mocks := extractArgMap(args, "mock_decisions", "mockDecisions"); len(mocks) > 0 {
		input["mockDecisions"] = mocks
	}
	if redecide, ok := args["redecide"].(bool); ok && redecide {
		input["redecide"] = true
	}
	return input
}

func extractArgMap(args map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		if m, ok := args[k].(map[string]any); ok && len(m) > 0 {
			return m
		}
	}
	return nil
}

func (s *repoSandbox) toolTestRulebookDraft(ctx context.Context, args map[string]any) map[string]any {
	name := strings.TrimSpace(argString(args, "name"))
	source := argString(args, "source")
	since := strings.TrimSpace(argString(args, "since"))
	if since == "" {
		since = "7d"
	}

	if err := validateRulebookSource(source); err != nil {
		return map[string]any{"ok": false, "compiled": false, "error": err.Error()}
	}

	ui := s.activeUI()
	rbFile := draftRulebookFilename(name)
	ui.StartSpinner("Testing " + rbFile + "...")
	defer ui.StopSpinner()

	compiled, err := compileRulebookSource(source, s.virtualCompilePath(rbFile))
	if err != nil {
		ui.PrintLocalTool("test", rbFile+" (compile error)", false)
		return map[string]any{
			"ok":       false,
			"compiled": false,
			"error":    err.Error(),
		}
	}
	rbName, rules := compiledRulebookMeta(compiled, name)

	if s.client == nil {
		ui.PrintLocalTool("test", rbFile+" (compiled, backtest skipped)", true)
		return backtestSkippedResult(rbName, rules, compiled.Warnings, "no Engine client configured")
	}

	selectors, err := draftBacktestSelectors(args, rbName, since)
	if err != nil {
		ui.PrintLocalTool("test", fmt.Sprintf("%s (%s)", rbFile, truncateRunes(err.Error(), 48)), false)
		return map[string]any{
			"ok":       false,
			"compiled": true,
			"rulebook": rbName,
			"rules":    rules,
			"error":    err.Error(),
		}
	}

	resp, err := s.client.rulebookTest(ctx, s.buildBacktestInput(compiled, selectors, args))
	if err != nil {
		ui.PrintLocalTool("test", rbFile+" (compiled, backtest skipped)", true)
		return backtestSkippedResult(rbName, rules, compiled.Warnings, redact(err.Error(), s.client.key))
	}

	resp.Warnings = mergeUniqueWarnings(resp.Warnings, compiled.Warnings)
	ui.PrintLocalTool("test", formatDraftTestSummary(rbFile, resp), true)
	result := buildDraftTestResult(rbName, rules, resp)
	result["selectors"] = selectors
	if resp.ThreadsEvaluated == 0 {
		result["note"] = "No threads matched these selectors, so the draft compiled but was not tested. This is not a pass."
	}
	return result
}

func (s *repoSandbox) localRulebookOverrides(imports []rulebookImportSpec) []map[string]any {
	if len(imports) == 0 {
		return nil
	}
	if st, err := os.Stat(s.rulebooksDir); err != nil || !st.IsDir() {
		return nil
	}
	seen := map[string]bool{}
	var out []map[string]any
	for _, imp := range imports {
		if seen[imp.Name] || !scaffoldName.MatchString(imp.Name) {
			continue
		}
		seen[imp.Name] = true
		abs, _, err := resolvePathWithinRoot(s.rulebooksDir, imp.Name+".rulebook.ts", s.rulebooksDir)
		if err != nil {
			continue
		}
		if _, err := os.Stat(abs); err != nil {
			continue
		}
		comp, err := compileRulebookFile(abs)
		if err != nil {
			continue
		}
		out = append(out, map[string]any{"name": imp.Name, "compiled": comp.Compiled})
	}
	return out
}

func (s *repoSandbox) parseRulebookTargetInput(name, rawPath string) (string, string, error) {
	if !scaffoldName.MatchString(name) {
		return "", "", fmt.Errorf("invalid rulebook name %q (must match ^[A-Za-z0-9][A-Za-z0-9_-]*$)", name)
	}
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return name + ".rulebook.ts", s.rulebooksDir, nil
	}
	if isMountedReadOnlyPath(rawPath) {
		return "", "", fmt.Errorf("mounted read-only path %q cannot be written", rawPath)
	}
	if hasParentSegment(rawPath) {
		return "", "", fmt.Errorf("rulebook path %q must not contain '..'", rawPath)
	}
	if !strings.HasSuffix(rawPath, ".rulebook.ts") {
		return "", "", fmt.Errorf("rulebook path %q must end with .rulebook.ts", rawPath)
	}
	if !filepath.IsAbs(rawPath) && !strings.Contains(filepath.ToSlash(rawPath), "/") {
		// Bare filename resolves inside rulebooksDir.
		return rawPath, s.rulebooksDir, nil
	}
	// Path with directory segments resolves from repoRoot and MUST land inside rulebooksDir.
	return rawPath, s.repoRoot, nil
}

func (s *repoSandbox) validateResolvedRulebookTarget(rawPath, absTarget, relFromRulebooks string) (string, error) {
	if relFromRulebooks == "" || absTarget == s.rulebooksDir {
		return "", fmt.Errorf("rulebook path must name a .rulebook.ts file inside %s", s.rulebooksRel)
	}
	if !strings.HasSuffix(absTarget, ".rulebook.ts") {
		return "", fmt.Errorf("rulebook path %q must end with .rulebook.ts", rawPath)
	}
	if !isWithinDir(s.repoRoot, absTarget) {
		return "", fmt.Errorf("rulebook path %q escapes repository root", rawPath)
	}
	rel, err := filepath.Rel(s.repoRoot, absTarget)
	if err != nil {
		return "", fmt.Errorf("rulebook path %q escapes repository root", rawPath)
	}
	relFromRepo := filepath.ToSlash(rel)
	if isRestrictedWritePath(relFromRepo, false) {
		return "", fmt.Errorf("rulebook path %q cannot be inside a restricted directory", relFromRepo)
	}
	if isSecretFile(absTarget) {
		return "", fmt.Errorf("rulebook path %q is not allowed", relFromRepo)
	}
	return relFromRepo, nil
}

// resolveRulebookTarget validates and resolves a propose_rulebook destination
// strictly inside s.rulebooksDir.
func (s *repoSandbox) resolveRulebookTarget(name, rawPath string) (absTarget, relFromRepo string, err error) {
	normalizedRaw, baseForRel, err := s.parseRulebookTargetInput(name, rawPath)
	if err != nil {
		return "", "", err
	}
	absTarget, relFromRulebooks, err := resolvePathWithinRoot(s.rulebooksDir, normalizedRaw, baseForRel)
	if err != nil {
		return "", "", fmt.Errorf("rulebook path %q must stay inside %s", normalizedRaw, s.rulebooksRel)
	}
	relFromRepo, err = s.validateResolvedRulebookTarget(normalizedRaw, absTarget, relFromRulebooks)
	if err != nil {
		return "", "", err
	}
	return absTarget, relFromRepo, nil
}

type existingRulebookFile struct {
	bytes  []byte
	text   string
	exists bool
	perm   os.FileMode
}

type rulebookProposal struct {
	rbName      string
	rules       []string
	summary     string
	targetAbs   string
	relFromRepo string
	normalized  string
	existing    existingRulebookFile
}

func (p rulebookProposal) compiledErrorResult(errMsg string) map[string]any {
	return map[string]any{
		"ok":       false,
		"compiled": true,
		"written":  false,
		"path":     p.relFromRepo,
		"error":    errMsg,
	}
}

func readExistingRulebookTarget(targetAbs, relFromRepo string) (existingRulebookFile, error) {
	existing := existingRulebookFile{perm: 0644}
	st, statErr := os.Lstat(targetAbs)
	if statErr != nil {
		return existing, nil
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return existing, errors.New("refusing to overwrite a symbolic link")
	}
	if st.IsDir() {
		return existing, fmt.Errorf("%q is a directory", relFromRepo)
	}
	data, readErr := os.ReadFile(targetAbs)
	if readErr != nil {
		return existing, readErr
	}
	existing.bytes = data
	existing.text = string(data)
	existing.exists = true
	if p := st.Mode().Perm(); p != 0 {
		existing.perm = p
	}
	return existing, nil
}

func (s *repoSandbox) prepareRulebookProposal(ui *agentUI, args map[string]any) (rulebookProposal, map[string]any) {
	name := strings.TrimSpace(argString(args, "name"))
	source := argString(args, "source")
	summary := strings.TrimSpace(argString(args, "summary"))
	rawPath := strings.TrimSpace(argString(args, "path"))

	if err := validateRulebookSource(source); err != nil {
		return rulebookProposal{}, map[string]any{"ok": false, "compiled": false, "written": false, "error": err.Error()}
	}
	targetAbs, relFromRepo, err := s.resolveRulebookTarget(name, rawPath)
	if err != nil {
		return rulebookProposal{}, map[string]any{
			"ok":       false,
			"compiled": false,
			"written":  false,
			"error":    err.Error(),
		}
	}

	ui.StopSpinner()

	// Compile FIRST — invalid TypeScript must never prompt the user or touch disk.
	compiled, err := compileRulebookSource(source, s.virtualCompilePath(filepath.Base(targetAbs)))
	if err != nil {
		ui.PrintLocalTool("propose", relFromRepo+" (compile error)", false)
		return rulebookProposal{}, map[string]any{
			"ok":       false,
			"compiled": false,
			"written":  false,
			"path":     relFromRepo,
			"error":    err.Error(),
		}
	}
	ui.PrintLocalTool("propose", relFromRepo, true)

	rbName, rules := compiledRulebookMeta(compiled, name)
	normalized := source
	if !strings.HasSuffix(normalized, "\n") {
		normalized += "\n"
	}
	existing, err := readExistingRulebookTarget(targetAbs, relFromRepo)
	p := rulebookProposal{
		rbName:      rbName,
		rules:       rules,
		summary:     summary,
		targetAbs:   targetAbs,
		relFromRepo: relFromRepo,
		normalized:  normalized,
		existing:    existing,
	}
	if err != nil {
		return rulebookProposal{}, p.compiledErrorResult(err.Error())
	}
	return p, nil
}

func (p rulebookProposal) fileChange() *fileChange {
	return &fileChange{
		Kind:    "rulebook",
		Name:    p.rbName,
		Rules:   p.rules,
		Summary: p.summary,
		AbsPath: p.targetAbs,
		RelPath: p.relFromRepo,
		Existed: p.existing.exists,
		Perm:    p.existing.perm,
		Orig:    p.existing.bytes,
		New:     []byte(p.normalized),
	}
}

func rulebookResponse(p rulebookProposal, out patchOutcome) map[string]any {
	resp := map[string]any{"ok": true, "compiled": true, "written": false, "path": p.relFromRepo}
	switch out.Status {
	case "applied":
		resp["written"], resp["rulebook"], resp["rules"] = true, p.rbName, p.rules
	case "saved":
		resp["reason"], resp["saved_patch"] = "saved_patch", out.SavedRel
	case "declined":
		resp["reason"] = "user_declined"
	case "pending":
		resp["reason"] = "confirmation_required"
	case "cancelled":
		resp["ok"], resp["reason"] = false, "cancelled"
	case "error":
		return p.compiledErrorResult(out.Err.Error())
	}
	return resp
}

func (s *repoSandbox) toolProposeRulebook(ctx context.Context, args map[string]any) map[string]any {
	ui := s.activeUI()
	p, errResp := s.prepareRulebookProposal(ui, args)
	if errResp != nil {
		return errResp
	}
	if p.existing.exists && bytes.Equal(p.existing.bytes, []byte(p.normalized)) {
		ui.PrintLocalToolMuted("unchanged", p.relFromRepo)
		resp := rulebookResponse(p, patchOutcome{})
		resp["reason"] = "unchanged"
		return resp
	}
	set := &patchSet{Kind: "rulebook", Summary: p.summary, Files: []*fileChange{p.fileChange()}}
	attachGitPatch(ctx, set)
	if !s.jsonOut && s.out != nil {
		ui.PrintProposedRulebook(s.out, set)
	}
	out := s.reviewPatchSet(ctx, ui, set, func(hasPatch bool) {
		ui.PrintConfirmPrompt(s.out, "Write", p.relFromRepo, hasPatch)
	})
	s.reportSharedOutcome(ui, set, out)
	if out.Status == "applied" {
		s.finishAppliedRulebookProposal(ctx, ui, p)
	}
	return rulebookResponse(p, out)
}

func (s *repoSandbox) finishAppliedRulebookProposal(ctx context.Context, ui *agentUI, p rulebookProposal) {
	setupWriter := s.stderr
	if s.jsonOut || setupWriter == nil {
		setupWriter = io.Discard
	}
	autoRuleSetup(ctx, s.client, filepath.Dir(p.targetAbs), setupWriter)
	ui.PrintLocalToolSuccess("wrote", p.relFromRepo)
	if !s.jsonOut && s.out != nil {
		nextStep(s.out, "upload as a draft", "threadify rule sync "+shellArg(p.relFromRepo))
	}
}

func writeFileAtomic(targetPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	if st, err := os.Lstat(targetPath); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return errors.New("refusing to overwrite symbolic link")
	}
	tmp, err := os.CreateTemp(dir, ".rulebook-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
