package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const (
	maxCodeChangeEdits     = 32
	maxCodeChangeEditBytes = 512 << 10 // 512 KiB per edit
	maxPatchBatchFiles     = 20
)

var errFileChangedOnDisk = errors.New("changed on disk since this change was proposed; nothing was written")

var openPatchFile = defaultOpenPatchFile

// lookGit returns the git binary path, or "" when git is not installed.
// Tests override it to exercise the direct-write fallback.
var lookGit = func() string {
	p, _ := exec.LookPath("git")
	return p
}

const gitMissingNote = "git was not found: .patch preview, open and save are unavailable, and confirmed changes are written directly. Install git to enable .patch review."

// --- Single-goroutine cancellable line reader ---

type sessionLine struct {
	line string
	err  error
}

// sessionLineReader owns a single goroutine reading lines from an io.Reader into
// an unbuffered channel so interactive prompts can select between stdin input
// and context cancellation without leaking goroutines or swallowing subsequent
// REPL lines.
type sessionLineReader struct {
	br   *bufio.Reader
	tty  *ttyLineEditor
	ch   chan sessionLine
	stop chan struct{}
	once sync.Once
	end  sync.Once
}

func newSessionLineReader(br *bufio.Reader) *sessionLineReader {
	if br == nil {
		return nil
	}
	return &sessionLineReader{
		br:   br,
		ch:   make(chan sessionLine),
		stop: make(chan struct{}),
	}
}

func (r *sessionLineReader) attachTTY(tty *ttyLineEditor) {
	if r == nil {
		return
	}
	r.tty = tty
}

func (r *sessionLineReader) hasTTY() bool {
	return r != nil && r.tty != nil
}

func (r *sessionLineReader) start() {
	if r == nil {
		return
	}
	r.once.Do(func() {
		go func() {
			defer close(r.ch)
			for {
				line, err := r.br.ReadString('\n')
				select {
				case r.ch <- sessionLine{line: line, err: err}:
				case <-r.stop:
					return
				}
				if err != nil {
					return
				}
			}
		}()
	})
}

func (r *sessionLineReader) Close() {
	if r == nil {
		return
	}
	if r.tty != nil {
		r.tty.Close()
	}
	r.end.Do(func() {
		close(r.stop)
	})
}

func (r *sessionLineReader) ReadLine(ctx context.Context) (string, error) {
	if r == nil {
		return "", io.EOF
	}
	if r.tty != nil {
		return r.tty.ReadLine(ctx)
	}
	r.start()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res, ok := <-r.ch:
		if !ok {
			return "", io.EOF
		}
		return res.line, res.err
	}
}

func (r *sessionLineReader) ReadPrompt(ctx context.Context, prompt string, promptWidth int, history []string) (string, error) {
	if r == nil {
		return "", io.EOF
	}
	if r.tty != nil {
		return r.tty.ReadPrompt(ctx, prompt, promptWidth, history)
	}
	return r.ReadLine(ctx)
}

// --- Types ---

type fileEdit struct {
	Old string
	New string
}

// fileChange is one file's before/after bytes. Edits are applied in memory;
// the .patch (when git is available) is derived from Orig and New.
type fileChange struct {
	Kind    string // "code" or "rulebook"
	Name    string // rulebook name
	Rules   []string
	Summary string
	AbsPath string
	RelPath string
	Existed bool
	Perm    os.FileMode
	Orig    []byte
	New     []byte
	Edits   int
}

type patchSet struct {
	Kind    string
	Summary string
	Files   []*fileChange
	Patch   string // git apply-compatible; empty when git is unavailable
}

func (ps *patchSet) editCount() int {
	n := 0
	for _, f := range ps.Files {
		n += max(f.Edits, 1)
	}
	return n
}

type undoFile struct {
	*fileChange
	AppliedSHA string
}

type undoEntry struct {
	Summary       string
	Files         []undoFile
	firstProposed int
}

// --- Temporary .patch previews ---

type agentPatchStore struct {
	mu      sync.Mutex
	tempDir string
	nextID  int
	patches []string
}

// record keeps the patch in memory for /patch save without writing a temp file.
func (ps *agentPatchStore) record(set *patchSet) {
	if ps == nil || set == nil || set.Patch == "" {
		return
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.patches = append(ps.patches, set.Patch)
}

// register stores the set's patch for /patch save and writes a preview file in a
// private temp dir (removed once the prompt finishes or on exit). It returns the
// preview path, or "".
func (ps *agentPatchStore) register(set *patchSet) string {
	if ps == nil || set == nil || set.Patch == "" {
		return ""
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.nextID++
	ps.patches = append(ps.patches, set.Patch)
	if ps.tempDir == "" {
		dir, err := os.MkdirTemp("", "threadify-patches-*")
		if err != nil {
			return ""
		}
		ps.tempDir = dir
	}
	path := filepath.Join(ps.tempDir, patchFilenameForSet(ps.nextID, set))
	if err := os.WriteFile(path, []byte(set.Patch), 0600); err != nil {
		return ""
	}
	return path
}

// removePreview deletes a single preview .patch file immediately (and cleans up
// the temp directory if it is now empty).
func (ps *agentPatchStore) removePreview(path string) {
	if ps == nil || path == "" {
		return
	}
	_ = os.Remove(path)
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.tempDir != "" && os.Remove(ps.tempDir) == nil {
		ps.tempDir = ""
	}
}

func (ps *agentPatchStore) combinedGitPatch() string {
	if ps == nil {
		return ""
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	parts := make([]string, 0, len(ps.patches))
	for _, p := range ps.patches {
		parts = append(parts, strings.TrimRight(p, "\n")+"\n")
	}
	return strings.Join(parts, "")
}

func (ps *agentPatchStore) close() {
	if ps == nil {
		return
	}
	ps.mu.Lock()
	dir := ps.tempDir
	ps.tempDir = ""
	ps.mu.Unlock()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func patchFilenameForSet(id int, set *patchSet) string {
	base := "changes"
	if len(set.Files) == 1 {
		base = sanitizePatchSlug(set.Files[0].RelPath)
	} else if strings.TrimSpace(set.Summary) != "" {
		base = sanitizePatchSlug(set.Summary)
	}
	return fmt.Sprintf("%02d-%s.patch", id, base)
}

func sanitizePatchSlug(raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 40 {
			break
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		return "change"
	}
	return s
}

// --- Text helpers ---

func normalizeLF(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func restoreLineEndings(s string, usesCRLF bool) string {
	if !usesCRLF {
		return s
	}
	return strings.ReplaceAll(s, "\n", "\r\n")
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// --- git: patch generation and apply ---

// gitFileDiff renders one file's change with `git diff --no-index` so the
// patch is byte-exact (CRLF, missing trailing newline) and `git apply`-valid.
func gitFileDiff(ctx context.Context, tmp string, f *fileChange) (string, error) {
	rel := filepath.ToSlash(f.RelPath)
	left, right := "/dev/null", "b/"+rel
	if f.Existed {
		left = "a/" + rel
		if err := writeTempFile(filepath.Join(tmp, filepath.FromSlash(left)), f.Orig); err != nil {
			return "", err
		}
	}
	if err := writeTempFile(filepath.Join(tmp, filepath.FromSlash(right)), f.New); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, lookGit(),
		"-c", "core.autocrlf=false", "-c", "core.quotepath=false",
		"diff", "--no-index", "--no-color", "--no-ext-diff", "--no-textconv", "--no-prefix", "-U3",
		"--", left, right)
	cmd.Dir = tmp
	out, err := cmd.Output()
	var exitErr *exec.ExitError
	if err != nil && !(errors.As(err, &exitErr) && exitErr.ExitCode() == 1) { // 1 == differences found
		return "", err
	}
	return normalizeGitDiff(string(out), rel), nil
}

func writeTempFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

// normalizeGitDiff fixes the new-file header and drops blob-hash `index` lines.
func normalizeGitDiff(diff, rel string) string {
	lines := strings.SplitAfter(diff, "\n")
	out := make([]string, 0, len(lines))
	inHeader := true
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "@@"):
			inHeader = false
		case inHeader && strings.HasPrefix(line, "index "):
			continue
		case inHeader && strings.HasPrefix(line, "diff --git b/"):
			line = "diff --git a/" + rel + " b/" + rel + "\n"
		}
		out = append(out, line)
	}
	return strings.Join(out, "")
}

// attachGitPatch sets set.Patch when git works; otherwise it leaves it empty
// and the set is applied by writing files directly.
func attachGitPatch(ctx context.Context, set *patchSet) {
	if lookGit() == "" {
		return
	}
	tmp, err := os.MkdirTemp("", "threadify-diff-*")
	if err != nil {
		return
	}
	defer os.RemoveAll(tmp)
	var b strings.Builder
	for _, f := range set.Files {
		d, err := gitFileDiff(ctx, tmp, f)
		if err != nil {
			return
		}
		b.WriteString(d)
	}
	set.Patch = b.String()
}

func gitApply(ctx context.Context, dir, patch string) error {
	cmd := exec.CommandContext(ctx, lookGit(), "apply", "--whitespace=nowarn", "-")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(patch)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git apply failed: %s", truncateRunes(strings.TrimSpace(string(out)), 300))
	}
	return nil
}

// previewDiff is the diff shown to the user: the git patch, or an in-process
// diff when git is unavailable.
func previewDiff(set *patchSet) string {
	if set.Patch != "" {
		return set.Patch
	}
	var b strings.Builder
	for _, f := range set.Files {
		rel := filepath.ToSlash(f.RelPath)
		left := "a/" + rel
		if !f.Existed {
			left = "/dev/null"
		}
		b.WriteString(unifiedDiff(left, "b/"+rel, normalizeLF(string(f.Orig)), normalizeLF(string(f.New))))
	}
	return b.String()
}

// --- Edit parsing and path validation ---

func parseFileEdits(raw any) ([]fileEdit, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("edits must be an array of {old_text, new_text} objects")
	}
	if len(items) > maxCodeChangeEdits {
		return nil, fmt.Errorf("too many edits (%d); maximum is %d per file", len(items), maxCodeChangeEdits)
	}
	edits := make([]fileEdit, 0, len(items))
	for i, item := range items {
		e, err := parseFileEdit(i, item)
		if err != nil {
			return nil, err
		}
		edits = append(edits, e)
	}
	return edits, nil
}

func parseFileEdit(index int, item any) (fileEdit, error) {
	m, ok := item.(map[string]any)
	if !ok {
		return fileEdit{}, fmt.Errorf("edit %d must be an object with old_text and new_text", index+1)
	}
	oldText := normalizeLF(argString(m, "old_text"))
	newText := normalizeLF(argString(m, "new_text"))
	switch {
	case oldText == "":
		return fileEdit{}, fmt.Errorf("edit %d: old_text is required and cannot be empty", index+1)
	case oldText == newText:
		return fileEdit{}, fmt.Errorf("edit %d: new_text must differ from old_text", index+1)
	case len(oldText) > maxCodeChangeEditBytes || len(newText) > maxCodeChangeEditBytes:
		return fileEdit{}, fmt.Errorf("edit %d exceeds maximum size (%d KiB)", index+1, maxCodeChangeEditBytes>>10)
	case strings.IndexByte(oldText, 0) >= 0 || strings.IndexByte(newText, 0) >= 0:
		return fileEdit{}, fmt.Errorf("edit %d contains binary NUL bytes", index+1)
	}
	return fileEdit{Old: oldText, New: newText}, nil
}

func validateRawWritablePath(rawPath string) error {
	if rawPath == "" {
		return errors.New("path is required")
	}
	if isMountedSkillPath(rawPath) || isMountedDocPath(rawPath) {
		return fmt.Errorf("mounted path %q is read-only", rawPath)
	}
	if filepath.IsAbs(rawPath) || hasParentSegment(rawPath) {
		return fmt.Errorf("path %q must be relative and stay inside the repository root", rawPath)
	}
	if strings.HasSuffix(strings.ToLower(rawPath), ".rulebook.ts") {
		return errors.New("use propose_rulebook (not propose_code_change) for .rulebook.ts files so TypeScript compilation is verified")
	}
	return nil
}

func validateResolvedWritablePath(rawPath, relFromRepo string) error {
	if relFromRepo == "." || relFromRepo == "" {
		return fmt.Errorf("path %q must point to a file, not the repository root", rawPath)
	}
	if hasSkippedDirSegment(relFromRepo) {
		return fmt.Errorf("refusing to edit restricted directory path %q", relFromRepo)
	}
	if isSecretFile(relFromRepo) {
		return fmt.Errorf("refusing to edit sensitive/secret file %q", relFromRepo)
	}
	return nil
}

func validateWritableTargetEntry(absTarget, relFromRepo string) error {
	st, err := os.Lstat(absTarget)
	if err != nil {
		return nil
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to edit symbolic link %q", relFromRepo)
	}
	if st.IsDir() {
		return fmt.Errorf("%q is a directory", relFromRepo)
	}
	return nil
}

func (s *repoSandbox) resolveWritableRepoFile(rawPath string) (absTarget, relFromRepo string, err error) {
	rawPath = strings.TrimSpace(rawPath)
	if err := validateRawWritablePath(rawPath); err != nil {
		return "", "", err
	}
	absTarget, relFromRepo, err = resolvePathWithinRoot(s.repoRoot, rawPath, s.repoRoot)
	if err != nil {
		return "", "", fmt.Errorf("path %q must stay inside the repository root: %w", rawPath, err)
	}
	if err := validateResolvedWritablePath(rawPath, relFromRepo); err != nil {
		return "", "", err
	}
	if err := validateWritableTargetEntry(absTarget, relFromRepo); err != nil {
		return "", "", err
	}
	return absTarget, relFromRepo, nil
}

// --- Building a patch set from the agent's arguments ---

func readEditableRepoFile(absTarget, relFromRepo string, st os.FileInfo) ([]byte, os.FileMode, error) {
	if st.Size() > maxRepoFileSize {
		return nil, 0, fmt.Errorf("file %q exceeds 1 MiB limit", relFromRepo)
	}
	bin, err := isBinaryFile(absTarget)
	if err != nil {
		return nil, 0, err
	}
	if bin {
		return nil, 0, fmt.Errorf("file %q appears to be binary", relFromRepo)
	}
	data, err := os.ReadFile(absTarget)
	if err != nil {
		return nil, 0, err
	}
	perm := st.Mode().Perm()
	if perm == 0 {
		perm = 0644
	}
	return data, perm, nil
}

// applyFileEdits applies each edit in order; old_text must match exactly once.
func applyFileEdits(content, rel string, edits []fileEdit) (string, error) {
	for i, e := range edits {
		pos := strings.Index(content, e.Old)
		if pos < 0 {
			return "", fmt.Errorf("edit %d: old_text not found in %s (re-read the file with repo_read_file and match exact lines; edits apply in order)", i+1, rel)
		}
		if strings.Contains(content[pos+1:], e.Old) {
			return "", fmt.Errorf("edit %d: old_text matches multiple locations in %s (include more surrounding context lines)", i+1, rel)
		}
		content = content[:pos] + e.New + content[pos+len(e.Old):]
	}
	return content, nil
}

func newFileChange(absTarget, rel, summary, newContent string) (*fileChange, error) {
	switch {
	case newContent == "":
		return nil, fmt.Errorf("file %q does not exist; supply new_content to create it", rel)
	case len(newContent) > maxRepoFileSize:
		return nil, fmt.Errorf("new_content for %q exceeds 1 MiB limit", rel)
	case strings.IndexByte(newContent, 0) >= 0:
		return nil, fmt.Errorf("new_content for %q appears to be binary", rel)
	}
	norm := normalizeLF(newContent)
	if !strings.HasSuffix(norm, "\n") {
		norm += "\n"
	}
	return &fileChange{Kind: "code", Summary: summary, AbsPath: absTarget, RelPath: rel, Perm: 0644, New: []byte(norm), Edits: 1}, nil
}

func editedFileChange(absTarget, rel, summary string, st os.FileInfo, edits []fileEdit) (*fileChange, error) {
	if len(edits) == 0 {
		return nil, fmt.Errorf("file %q already exists; supply edits (old_text -> new_text) instead of replacing the whole file", rel)
	}
	orig, perm, err := readEditableRepoFile(absTarget, rel, st)
	if err != nil {
		return nil, err
	}
	crlf := bytes.Contains(orig, []byte("\r\n"))
	updated, err := applyFileEdits(normalizeLF(string(orig)), rel, edits)
	if err != nil {
		return nil, err
	}
	next := []byte(restoreLineEndings(updated, crlf))
	if bytes.Equal(orig, next) {
		return nil, fmt.Errorf("edits produce no change to %s", rel)
	}
	return &fileChange{Kind: "code", Summary: summary, AbsPath: absTarget, RelPath: rel, Existed: true, Perm: perm, Orig: orig, New: next, Edits: len(edits)}, nil
}

func (s *repoSandbox) prepareFileChange(rawPath, summary string, rawEdits any, newContent string) (*fileChange, error) {
	absTarget, rel, err := s.resolveWritableRepoFile(rawPath)
	if err != nil {
		return nil, err
	}
	edits, err := parseFileEdits(rawEdits)
	if err != nil {
		return nil, err
	}
	st, statErr := os.Lstat(absTarget)
	switch {
	case os.IsNotExist(statErr):
		return newFileChange(absTarget, rel, summary, newContent)
	case statErr != nil:
		return nil, statErr
	}
	return editedFileChange(absTarget, rel, summary, st, edits)
}

func (s *repoSandbox) prepareBatchEntry(idx int, topSummary string, raw any, seen map[string]bool) (*fileChange, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("files[%d] must be an object with path and edits or new_content", idx)
	}
	summary := strings.TrimSpace(argString(m, "summary"))
	if summary == "" {
		summary = topSummary
	}
	ch, err := s.prepareFileChange(strings.TrimSpace(argString(m, "path")), summary, m["edits"], argString(m, "new_content"))
	if err != nil {
		return nil, fmt.Errorf("files[%d]: %w", idx, err)
	}
	if seen[ch.RelPath] {
		return nil, fmt.Errorf("duplicate file %q in patch; merge its edits into one entry", ch.RelPath)
	}
	seen[ch.RelPath] = true
	return ch, nil
}

func (s *repoSandbox) preparePatchSet(ctx context.Context, args map[string]any) (*patchSet, error) {
	topSummary := strings.TrimSpace(argString(args, "summary"))
	entries, ok := args["files"].([]any)
	if !ok || len(entries) == 0 {
		return nil, errors.New("files is required: a non-empty array of {path, edits | new_content} objects")
	}
	if len(entries) > maxPatchBatchFiles {
		return nil, fmt.Errorf("too many files in one patch (%d); maximum is %d", len(entries), maxPatchBatchFiles)
	}
	seen := make(map[string]bool, len(entries))
	set := &patchSet{Kind: "code", Summary: topSummary}
	for i, raw := range entries {
		ch, err := s.prepareBatchEntry(i, topSummary, raw, seen)
		if err != nil {
			return nil, err
		}
		set.Files = append(set.Files, ch)
	}
	attachGitPatch(ctx, set)
	return set, nil
}

// --- Applying and undoing ---

func verifyUnchangedOnDisk(files []*fileChange) error {
	for _, f := range files {
		cur, err := os.ReadFile(f.AbsPath)
		switch {
		case f.Existed && (err != nil || !bytes.Equal(cur, f.Orig)):
			return fmt.Errorf("%s %w", f.RelPath, errFileChangedOnDisk)
		case !f.Existed && err == nil:
			return fmt.Errorf("%s %w", f.RelPath, errFileChangedOnDisk)
		}
	}
	return nil
}

// restoreFiles puts every file back to its original bytes (or removes files the
// change created), newest first. It keeps going and returns the first error.
func restoreFiles(files []*fileChange) error {
	var first error
	for i := len(files) - 1; i >= 0; i-- {
		f := files[i]
		var err error
		if f.Existed {
			err = writeFileAtomic(f.AbsPath, f.Orig, f.Perm)
		} else if rmErr := os.Remove(f.AbsPath); rmErr != nil && !os.IsNotExist(rmErr) {
			err = rmErr
		}
		if err != nil && first == nil {
			first = fmt.Errorf("restore %s: %w", f.RelPath, err)
		}
	}
	return first
}

func writeAllFiles(files []*fileChange) error {
	for i, f := range files {
		if err := writeFileAtomic(f.AbsPath, f.New, f.Perm); err != nil {
			_ = restoreFiles(files[:i])
			return fmt.Errorf("write %s: %w", f.RelPath, err)
		}
	}
	return nil
}

func snapshotApplied(files []*fileChange) []undoFile {
	out := make([]undoFile, 0, len(files))
	for _, f := range files {
		cur, err := os.ReadFile(f.AbsPath)
		if err != nil {
			cur = f.New
		}
		out = append(out, undoFile{fileChange: f, AppliedSHA: sha256Hex(cur)})
	}
	return out
}

// applyPatchSet writes the change: with git it applies the exact previewed
// patch (atomic); without git it writes the computed files directly.
func (s *repoSandbox) applyPatchSet(ctx context.Context, set *patchSet) error {
	if err := verifyUnchangedOnDisk(set.Files); err != nil {
		return err
	}
	var err error
	if set.Patch != "" {
		err = gitApply(ctx, s.repoRoot, set.Patch)
	} else {
		err = writeAllFiles(set.Files)
	}
	if err != nil {
		return err
	}
	first := len(s.proposed)
	s.recordProposed(set, true, "")
	s.undoStack = append(s.undoStack, undoEntry{Summary: set.Summary, Files: snapshotApplied(set.Files), firstProposed: first})
	return nil
}

func verifyAppliedUnchanged(files []undoFile) error {
	for _, f := range files {
		st, err := os.Lstat(f.AbsPath)
		if err != nil {
			return fmt.Errorf("%s no longer exists on disk; refusing to undo", f.RelPath)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is now a symbolic link; refusing to undo", f.RelPath)
		}
		cur, err := os.ReadFile(f.AbsPath)
		if err != nil {
			return fmt.Errorf("read %s: %w", f.RelPath, err)
		}
		if sha256Hex(cur) != f.AppliedSHA {
			return fmt.Errorf("%s was modified after applying; refusing to overwrite manual edits", f.RelPath)
		}
	}
	return nil
}

func (s *repoSandbox) undoLastApplied() ([]string, error) {
	if len(s.undoStack) == 0 {
		return nil, errors.New("nothing to undo in this session")
	}
	entry := s.undoStack[len(s.undoStack)-1]
	if err := verifyAppliedUnchanged(entry.Files); err != nil {
		return nil, err
	}
	changes := make([]*fileChange, len(entry.Files))
	names := make([]string, len(entry.Files))
	for i, f := range entry.Files {
		changes[i], names[i] = f.fileChange, f.RelPath
	}
	if err := restoreFiles(changes); err != nil {
		return nil, err
	}
	for i := range entry.Files {
		if idx := entry.firstProposed + i; idx < len(s.proposed) {
			s.proposed[idx].Written = false
			s.proposed[idx].Reason = "reverted"
		}
	}
	s.undoStack = s.undoStack[:len(s.undoStack)-1]
	return names, nil
}

func (s *repoSandbox) recordProposed(set *patchSet, written bool, reason string) {
	for _, f := range set.Files {
		s.proposed = append(s.proposed, agentProposedFile{
			Path:    f.RelPath,
			Name:    f.Name,
			Kind:    f.Kind,
			Summary: f.Summary,
			Written: written,
			Reason:  reason,
			Rules:   f.Rules,
			Hunks:   f.Edits,
		})
	}
}

// --- Saving & opening .patch files ---

func (s *repoSandbox) savePatchToRepo(patchText, requestedRel string) (string, error) {
	if strings.TrimSpace(patchText) == "" {
		return "", errors.New("no patch available to save (patches require git)")
	}
	relTarget := strings.TrimSpace(requestedRel)
	if relTarget == "" {
		relTarget = s.nextUnusedPatchRelPath()
	}
	absTarget, relFromRepo, err := s.resolveWritableRepoFile(relTarget)
	if err != nil {
		return "", err
	}
	if err := writeFileAtomic(absTarget, []byte(patchText), 0644); err != nil {
		return "", fmt.Errorf("save patch %s: %w", relFromRepo, err)
	}
	return relFromRepo, nil
}

func (s *repoSandbox) nextUnusedPatchRelPath() string {
	for i := 1; i <= 999; i++ {
		candidate := fmt.Sprintf("threadify-patch-%d.patch", i)
		if _, err := os.Lstat(filepath.Join(s.repoRoot, candidate)); os.IsNotExist(err) {
			return candidate
		}
	}
	return "threadify-patch.patch"
}

func (s *repoSandbox) saveSessionPatch(requestedRel string) (string, error) {
	target := strings.TrimSpace(requestedRel)
	if target == "" {
		target = "threadify-changes.patch"
	}
	return s.savePatchToRepo(s.patchStore.combinedGitPatch(), target)
}

func preferredGUIEditor() string {
	termProg := strings.ToLower(os.Getenv("TERM_PROGRAM"))
	if os.Getenv("CURSOR_TRACE_ID") != "" || os.Getenv("CURSOR_AGENT") != "" {
		if path, err := exec.LookPath("cursor"); err == nil {
			return path
		}
	}
	if termProg == "vscode" {
		if path, err := exec.LookPath("code"); err == nil {
			return path
		}
	}
	for _, bin := range []string{"cursor", "code", "zed"} {
		if path, err := exec.LookPath(bin); err == nil {
			return path
		}
	}
	return ""
}

func defaultOpenPatchFile(ctx context.Context, patchPath string) error {
	if bin := preferredGUIEditor(); bin != "" {
		return exec.CommandContext(ctx, bin, patchPath).Run()
	}
	name, args := "xdg-open", []string{patchPath}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name = "rundll32"
		args = []string{"url.dll,FileProtocolHandler", patchPath}
	}
	return exec.CommandContext(ctx, name, args...).Run()
}

func fileURI(absPath string) string {
	slash := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	segs := strings.Split(slash, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return "file://" + strings.Join(segs, "/")
}

// --- Sandbox lifecycle & prompt helpers ---

func (s *repoSandbox) ensurePatchStore() *agentPatchStore {
	if s.patchStore == nil {
		s.patchStore = &agentPatchStore{}
	}
	return s.patchStore
}

func (s *repoSandbox) close() {
	if s == nil {
		return
	}
	if s.patchStore != nil {
		s.patchStore.close()
	}
	if s.lineReader != nil {
		s.lineReader.Close()
	}
}

func (s *repoSandbox) activeLineReader() *sessionLineReader {
	if s == nil {
		return nil
	}
	if s.reader == nil {
		return s.lineReader
	}
	if s.lineReader == nil || s.lineReader.br != s.reader {
		if s.lineReader != nil {
			s.lineReader.Close()
		}
		s.lineReader = newSessionLineReader(s.reader)
	}
	return s.lineReader
}

func (s *repoSandbox) waitForPatchDecision(ctx context.Context, patchPath string, promptFn func()) string {
	lr := s.activeLineReader()
	if lr == nil {
		return "decline"
	}
	promptFn()
	for {
		line, err := lr.ReadLine(ctx)
		if ctx.Err() != nil {
			return "cancel"
		}
		ans := strings.ToLower(strings.TrimSpace(line))
		if err == io.EOF && ans == "" {
			return "decline"
		}
		action, again := s.handlePatchPromptAnswer(ctx, ans, patchPath, err == io.EOF)
		if !again {
			return action
		}
		promptFn()
	}
}

func (s *repoSandbox) handlePatchPromptAnswer(ctx context.Context, ans, patchPath string, isEOF bool) (string, bool) {
	switch ans {
	case "y", "yes":
		return "apply", false
	case "s", "save":
		if patchPath != "" {
			return "save", false
		}
	case "o", "open":
		if patchPath != "" {
			s.openPatchForUser(ctx, patchPath)
			return "", !isEOF
		}
	}
	return "decline", false
}

func (s *repoSandbox) openPatchForUser(ctx context.Context, patchPath string) {
	if err := openPatchFile(ctx, patchPath); err != nil {
		s.activeUI().PrintWarning("Could not open patch automatically; open the patch path above.")
		return
	}
	s.activeUI().PrintStatusNote("  Opened patch in editor — type y to apply, s to save patch, or n to decline.")
}

// --- Shared review flow (propose_code_change and propose_rulebook) ---

type patchOutcome struct {
	Status   string // applied, saved, declined, cancelled, pending, error
	SavedRel string
	Err      error
}

func (s *repoSandbox) noteGitMissing(ui *agentUI, set *patchSet) {
	if set.Patch != "" || s.gitNoted || s.jsonOut {
		return
	}
	s.gitNoted = true
	ui.PrintWarning(gitMissingNote)
}

// reviewPatchSet registers the preview, asks the user (unless --yes/--json),
// and applies, saves, or declines the change. Any temporary preview .patch file
// is removed immediately once the prompt resolves (and is never created for
// --yes/--auto/--json).
func (s *repoSandbox) reviewPatchSet(ctx context.Context, ui *agentUI, set *patchSet, prompt func(hasPatch bool)) patchOutcome {
	store := s.ensurePatchStore()
	s.noteGitMissing(ui, set)
	switch {
	case s.autoYes:
		store.record(set)
		return s.applyOutcome(ctx, set)
	case s.jsonOut:
		store.record(set)
		s.recordProposed(set, false, "confirmation_required")
		return patchOutcome{Status: "pending"}
	}
	preview := store.register(set)
	defer store.removePreview(preview)
	if s.out != nil && preview != "" {
		ui.PrintPatchLink(s.out, preview)
	}
	switch s.waitForPatchDecision(ctx, preview, func() {
		if s.out != nil {
			prompt(preview != "")
		}
	}) {
	case "apply":
		return s.applyOutcome(ctx, set)
	case "save":
		return s.saveOutcome(set)
	case "cancel":
		return patchOutcome{Status: "cancelled"}
	}
	s.recordProposed(set, false, "user_declined")
	return patchOutcome{Status: "declined"}
}

func (s *repoSandbox) applyOutcome(ctx context.Context, set *patchSet) patchOutcome {
	if err := s.applyPatchSet(ctx, set); err != nil {
		return patchOutcome{Status: "error", Err: err}
	}
	return patchOutcome{Status: "applied"}
}

func (s *repoSandbox) saveOutcome(set *patchSet) patchOutcome {
	rel, err := s.savePatchToRepo(set.Patch, "")
	if err != nil {
		return patchOutcome{Status: "error", Err: err}
	}
	s.recordProposed(set, false, "saved_patch:"+rel)
	return patchOutcome{Status: "saved", SavedRel: rel}
}

// reportSharedOutcome prints the outcomes common to every proposal kind.
func (s *repoSandbox) reportSharedOutcome(ui *agentUI, set *patchSet, out patchOutcome) {
	label := patchSetLabel(set)
	switch out.Status {
	case "saved":
		ui.PrintLocalToolSuccess("saved patch", fmt.Sprintf("%s (apply later: git apply %s)", out.SavedRel, out.SavedRel))
	case "declined":
		ui.PrintLocalToolMuted("declined", label)
	case "error":
		ui.PrintLocalTool("patch", fmt.Sprintf("%s (%s)", label, truncateRunes(out.Err.Error(), 48)), false)
	}
}

func patchSetLabel(set *patchSet) string {
	if len(set.Files) == 1 {
		return set.Files[0].RelPath
	}
	return fmt.Sprintf("%d files", len(set.Files))
}

func patchSetPaths(set *patchSet) []string {
	paths := make([]string, 0, len(set.Files))
	for _, f := range set.Files {
		paths = append(paths, f.RelPath)
	}
	return paths
}

// --- propose_code_change ---

func codeChangeResponse(set *patchSet, out patchOutcome) map[string]any {
	resp := map[string]any{
		"ok":          out.Status != "error" && out.Status != "cancelled",
		"written":     out.Status == "applied",
		"total_hunks": set.editCount(),
	}
	if len(set.Files) == 1 {
		resp["path"] = set.Files[0].RelPath
	} else {
		resp["paths"] = patchSetPaths(set)
		resp["files"] = len(set.Files)
	}
	switch out.Status {
	case "applied":
		resp["applied_hunks"] = set.editCount()
	case "saved":
		resp["reason"], resp["saved_patch"] = "saved_patch", out.SavedRel
	case "declined":
		resp["reason"] = "user_declined"
	case "cancelled":
		resp["reason"] = "cancelled"
	case "pending":
		resp["reason"] = "confirmation_required"
	case "error":
		resp["error"] = out.Err.Error()
	}
	return resp
}

func (s *repoSandbox) toolProposeCodeChange(ctx context.Context, args map[string]any) map[string]any {
	ui := s.activeUI()
	ui.StopSpinner()

	set, err := s.preparePatchSet(ctx, args)
	if err != nil {
		ui.PrintLocalTool("patch", fmt.Sprintf("(patch) (%s)", truncateRunes(err.Error(), 56)), false)
		return map[string]any{"ok": false, "written": false, "error": err.Error()}
	}
	ui.PrintLocalTool("patch", fmt.Sprintf("%s (%s)", patchSetLabel(set), countOf(set.editCount(), "hunk")), true)
	if !s.jsonOut && s.out != nil {
		ui.PrintProposedPatchSet(s.out, set)
	}
	out := s.reviewPatchSet(ctx, ui, set, func(hasPatch bool) {
		ui.PrintConfirmPrompt(s.out, "Apply patch to", patchSetLabel(set), hasPatch)
	})
	s.reportSharedOutcome(ui, set, out)
	if out.Status == "applied" {
		ui.PrintLocalToolSuccess("applied", fmt.Sprintf("%s (%s — /undo to revert)", patchSetLabel(set), countOf(set.editCount(), "hunk")))
	}
	return codeChangeResponse(set, out)
}
