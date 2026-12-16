package cli

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxCodeChangeHunks     = 32
	maxCodeChangeHunkBytes = 512 << 10 // 512 KiB per hunk
	maxReviewDecisionBytes = 64 << 10  // 64 KiB POST body cap
)

var errFileChangedOnDisk = errors.New("file changed on disk since this diff was generated; nothing was overwritten")

// --- Single-goroutine cancellable line reader ---

type sessionLine struct {
	line string
	err  error
}

// sessionLineReader owns a single goroutine reading lines from an io.Reader into
// an unbuffered channel so interactive prompts can select between stdin input,
// localhost browser review decisions, and context cancellation without ever
// leaking goroutines or swallowing subsequent REPL lines.
type sessionLineReader struct {
	br   *bufio.Reader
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
	r.end.Do(func() {
		close(r.stop)
	})
}

func (r *sessionLineReader) ReadLine(ctx context.Context) (string, error) {
	if r == nil {
		return "", io.EOF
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

// --- Surgical code change types & validation ---

type codeEditHunk struct {
	ID          string `json:"id"`
	Description string `json:"description,omitempty"`
	OldText     string `json:"oldText"`
	NewText     string `json:"newText"`
	StartByte   int    `json:"-"`
	EndByte     int    `json:"-"`
	StartLine   int    `json:"startLine"`
	EndLine     int    `json:"endLine"`
	Diff        string `json:"diff"`
}

type stagedFileChange struct {
	ID           string
	Kind         string // "code" or "rulebook"
	RulebookName string
	Rules        []string
	AbsPath      string
	RelPath      string
	Summary      string
	FileExists   bool
	UsesCRLF     bool
	OrigPerm     os.FileMode
	OrigSHA256   string
	OrigLF       string
	NewContentLF string // set when !FileExists or Kind == "rulebook"
	Hunks        []codeEditHunk
	FullDiff     string
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func normalizeLF(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func restoreLineEndings(lf string, useCRLF bool) string {
	if !useCRLF {
		return lf
	}
	return strings.ReplaceAll(lf, "\n", "\r\n")
}

func lineNumberAtByte(text string, byteOffset int) int {
	if byteOffset <= 0 {
		return 1
	}
	if byteOffset > len(text) {
		byteOffset = len(text)
	}
	return 1 + strings.Count(text[:byteOffset], "\n")
}

func parseCodeEditHunks(raw any) ([]codeEditHunk, error) {
	if raw == nil {
		return nil, nil
	}
	slice, ok := raw.([]any)
	if !ok {
		return nil, errors.New("edits must be an array of {old_text, new_text, description?} objects")
	}
	if len(slice) > maxCodeChangeHunks {
		return nil, fmt.Errorf("too many edits (%d); maximum is %d hunks per file", len(slice), maxCodeChangeHunks)
	}
	hunks := make([]codeEditHunk, 0, len(slice))
	for i, item := range slice {
		hunk, err := parseCodeEditHunk(i+1, item)
		if err != nil {
			return nil, err
		}
		hunks = append(hunks, hunk)
	}
	return hunks, nil
}

func parseCodeEditHunk(num int, item any) (codeEditHunk, error) {
	m, ok := item.(map[string]any)
	if !ok {
		return codeEditHunk{}, fmt.Errorf("edit %d must be an object with old_text and new_text", num)
	}
	oldText, hasOld := m["old_text"].(string)
	newText, hasNew := m["new_text"].(string)
	if !hasOld || !hasNew {
		return codeEditHunk{}, fmt.Errorf("edit %d requires string fields old_text and new_text", num)
	}
	if oldText == "" {
		return codeEditHunk{}, fmt.Errorf("edit %d: old_text must be non-empty (use new_content for brand-new files)", num)
	}
	if len(oldText) > maxCodeChangeHunkBytes || len(newText) > maxCodeChangeHunkBytes {
		return codeEditHunk{}, fmt.Errorf("edit %d exceeds 512 KiB hunk size limit", num)
	}
	desc := strings.TrimSpace(argString(m, "description"))
	oldLF := normalizeLF(oldText)
	newLF := normalizeLF(newText)
	if oldLF == newLF {
		return codeEditHunk{}, fmt.Errorf("edit %d: new_text is identical to old_text", num)
	}
	return codeEditHunk{
		Description: desc,
		OldText:     oldLF,
		NewText:     newLF,
	}, nil
}

// resolveWritableRepoFile validates a propose_code_change destination inside
// repoRoot while blocking traversal, symlinks, mounted read-only dirs,
// .rulebook.ts files, skipped directories (.git, node_modules, etc.), and secrets.
func (s *repoSandbox) resolveWritableRepoFile(rawPath string) (absTarget, relFromRepo string, err error) {
	rawPath = strings.TrimSpace(rawPath)
	if err := validateRawWritablePath(rawPath); err != nil {
		return "", "", err
	}

	absTarget, relFromRepo, err = resolvePathWithinRoot(s.repoRoot, rawPath, s.repoRoot)
	if err != nil {
		return "", "", err
	}
	if err := validateResolvedWritablePath(s.repoRoot, absTarget, relFromRepo); err != nil {
		return "", "", err
	}
	if err := validateWritableTargetEntry(absTarget, relFromRepo); err != nil {
		return "", "", err
	}
	return absTarget, relFromRepo, nil
}

func validateRawWritablePath(rawPath string) error {
	if rawPath == "" {
		return errors.New("path is required")
	}
	if isMountedSkillPath(rawPath) || isMountedDocPath(rawPath) {
		return fmt.Errorf("mounted read-only path %q cannot be modified", rawPath)
	}
	if hasParentSegment(rawPath) {
		return fmt.Errorf("path %q must stay inside the repository root", rawPath)
	}
	if strings.HasSuffix(strings.ToLower(rawPath), ".rulebook.ts") {
		return errors.New("use propose_rulebook for .rulebook.ts files so TypeScript compilation and rule validation run")
	}
	return nil
}

func validateResolvedWritablePath(repoRoot, absTarget, relFromRepo string) error {
	if relFromRepo == "" || absTarget == repoRoot {
		return errors.New("path must name a file inside the repository root")
	}
	if strings.HasSuffix(strings.ToLower(absTarget), ".rulebook.ts") {
		return errors.New("use propose_rulebook for .rulebook.ts files so TypeScript compilation and rule validation run")
	}
	if hasSkippedDirSegment(relFromRepo) || isExcludedSkillPath(relFromRepo) {
		return fmt.Errorf("path %q is inside a restricted directory", relFromRepo)
	}
	if isSecretFile(absTarget) {
		return fmt.Errorf("path %q is blocked by the secret file policy", relFromRepo)
	}
	return nil
}

func validateWritableTargetEntry(absTarget, relFromRepo string) error {
	st, statErr := os.Lstat(absTarget)
	if statErr != nil {
		return nil
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return errors.New("refusing to modify a symbolic link")
	}
	if st.IsDir() {
		return fmt.Errorf("%q is a directory", relFromRepo)
	}
	return nil
}

type editableRepoFile struct {
	rawBytes []byte
	usesCRLF bool
	origLF   string
	perm     os.FileMode
}

func (s *repoSandbox) prepareCodeChange(rawPath, summary string, rawEdits any, newContent string) (*stagedFileChange, error) {
	absTarget, relFromRepo, err := s.resolveWritableRepoFile(rawPath)
	if err != nil {
		return nil, err
	}
	hunks, err := parseCodeEditHunks(rawEdits)
	if err != nil {
		return nil, err
	}

	st, statErr := os.Lstat(absTarget)
	if statErr != nil && !os.IsNotExist(statErr) {
		return nil, statErr
	}
	if os.IsNotExist(statErr) {
		return prepareNewCodeFile(absTarget, relFromRepo, summary, len(hunks) > 0, newContent)
	}
	return prepareExistingCodeFile(absTarget, relFromRepo, summary, st, hunks)
}

func prepareNewCodeFile(absTarget, relFromRepo, summary string, hasHunks bool, newContent string) (*stagedFileChange, error) {
	if hasHunks && newContent == "" {
		return nil, fmt.Errorf("file %q does not exist; supply new_content to create a new file", relFromRepo)
	}
	if newContent == "" {
		return nil, fmt.Errorf("file %q does not exist; new_content is required", relFromRepo)
	}
	if len(newContent) > maxRepoFileSize {
		return nil, fmt.Errorf("new_content for %q exceeds 1 MiB limit", relFromRepo)
	}
	if strings.IndexByte(newContent, 0) >= 0 {
		return nil, fmt.Errorf("new_content for %q appears to be binary", relFromRepo)
	}
	norm := normalizeLF(newContent)
	if !strings.HasSuffix(norm, "\n") {
		norm += "\n"
	}
	lineCount := len(splitFileLines(norm))
	if lineCount == 0 {
		lineCount = 1
	}
	diff := unifiedDiff("/dev/null", relFromRepo+" (new file)", "", norm)
	singleHunk := codeEditHunk{
		ID:          "h1",
		Description: "Create new file",
		OldText:     "",
		NewText:     norm,
		StartLine:   1,
		EndLine:     lineCount,
		Diff:        diff,
	}
	return &stagedFileChange{
		Kind:         "code",
		AbsPath:      absTarget,
		RelPath:      relFromRepo,
		Summary:      summary,
		FileExists:   false,
		OrigPerm:     0644,
		NewContentLF: norm,
		Hunks:        []codeEditHunk{singleHunk},
		FullDiff:     diff,
	}, nil
}

func prepareExistingCodeFile(absTarget, relFromRepo, summary string, st os.FileInfo, hunks []codeEditHunk) (*stagedFileChange, error) {
	if len(hunks) == 0 {
		return nil, fmt.Errorf("file %q already exists; supply surgical edits hunks (old_text -> new_text) instead of replacing the entire file", relFromRepo)
	}
	file, err := readEditableRepoFile(absTarget, relFromRepo, st)
	if err != nil {
		return nil, err
	}
	if err := locateAndDiffHunks(file.origLF, relFromRepo, hunks); err != nil {
		return nil, err
	}
	allApplied := spliceHunks(file.origLF, hunks, nil)
	fullDiff := unifiedDiff(relFromRepo+" (current)", relFromRepo+" (proposed)", file.origLF, allApplied)
	return &stagedFileChange{
		Kind:       "code",
		AbsPath:    absTarget,
		RelPath:    relFromRepo,
		Summary:    summary,
		FileExists: true,
		UsesCRLF:   file.usesCRLF,
		OrigPerm:   file.perm,
		OrigSHA256: sha256Hex(file.rawBytes),
		OrigLF:     file.origLF,
		Hunks:      hunks,
		FullDiff:   fullDiff,
	}, nil
}

func readEditableRepoFile(absTarget, relFromRepo string, st os.FileInfo) (editableRepoFile, error) {
	if st.Size() > maxRepoFileSize {
		return editableRepoFile{}, fmt.Errorf("file %q exceeds 1 MiB limit", relFromRepo)
	}
	bin, err := isBinaryFile(absTarget)
	if err != nil {
		return editableRepoFile{}, err
	}
	if bin {
		return editableRepoFile{}, fmt.Errorf("file %q appears to be binary", relFromRepo)
	}
	rawBytes, err := os.ReadFile(absTarget)
	if err != nil {
		return editableRepoFile{}, err
	}
	rawText := string(rawBytes)
	perm := st.Mode().Perm()
	if perm == 0 {
		perm = 0644
	}
	return editableRepoFile{
		rawBytes: rawBytes,
		usesCRLF: strings.Contains(rawText, "\r\n"),
		origLF:   normalizeLF(rawText),
		perm:     perm,
	}, nil
}

func locateAndDiffHunks(origLF, relFromRepo string, hunks []codeEditHunk) error {
	for i := range hunks {
		if err := locateSingleCodeEditHunk(origLF, relFromRepo, i+1, &hunks[i]); err != nil {
			return err
		}
	}
	sort.Slice(hunks, func(i, j int) bool {
		return hunks[i].StartByte < hunks[j].StartByte
	})
	for i := 1; i < len(hunks); i++ {
		if hunks[i].StartByte < hunks[i-1].EndByte {
			return fmt.Errorf("edits overlap around line %d in %s; merge overlapping edits into one hunk", hunks[i].StartLine, relFromRepo)
		}
	}
	for i := range hunks {
		hunks[i].ID = fmt.Sprintf("h%d", i+1)
		singleApplied := origLF[:hunks[i].StartByte] + hunks[i].NewText + origLF[hunks[i].EndByte:]
		hunks[i].Diff = unifiedDiff(relFromRepo+" (current)", relFromRepo+" (proposed)", origLF, singleApplied)
	}
	return nil
}

func locateSingleCodeEditHunk(origLF, relFromRepo string, num int, h *codeEditHunk) error {
	idx := strings.Index(origLF, h.OldText)
	if idx < 0 {
		return fmt.Errorf("edit %d: old_text not found in %s (re-read the file with repo_read_file and match exact lines)", num, relFromRepo)
	}
	if strings.Index(origLF[idx+1:], h.OldText) >= 0 {
		return fmt.Errorf("edit %d: old_text matches multiple locations in %s (include more surrounding context lines)", num, relFromRepo)
	}
	h.StartByte = idx
	h.EndByte = idx + len(h.OldText)
	h.StartLine = lineNumberAtByte(origLF, h.StartByte)
	endOffset := h.EndByte
	if endOffset > h.StartByte && origLF[endOffset-1] == '\n' {
		endOffset--
	}
	h.EndLine = lineNumberAtByte(origLF, endOffset)
	return nil
}

// spliceHunks applies selected hunks (or all hunks when selected is nil) onto
// origLF. Hunks must be sorted ascending and non-overlapping.
func spliceHunks(origLF string, hunks []codeEditHunk, selected map[string]bool) string {
	var b strings.Builder
	cursor := 0
	for _, h := range hunks {
		if selected != nil && !selected[h.ID] {
			continue
		}
		b.WriteString(origLF[cursor:h.StartByte])
		b.WriteString(h.NewText)
		cursor = h.EndByte
	}
	b.WriteString(origLF[cursor:])
	return b.String()
}

// applyStagedChange verifies the file on disk has not changed since staging,
// splices only the approved hunk IDs (or all hunks when selectedIDs is nil),
// and writes the result atomically.
func applyStagedChange(ch *stagedFileChange, selectedIDs []string) (appliedCount int, err error) {
	if ch == nil {
		return 0, errors.New("missing staged change")
	}
	selected := buildSelectedHunkSet(selectedIDs)
	if err := verifyStagedTargetOnDisk(ch); err != nil {
		return 0, err
	}
	finalLF, appliedCount := renderStagedContent(ch, selected)
	if appliedCount == 0 {
		return 0, nil
	}

	finalData := []byte(restoreLineEndings(finalLF, ch.UsesCRLF))
	perm := ch.OrigPerm
	if perm == 0 {
		perm = 0644
	}
	if err := writeFileAtomic(ch.AbsPath, finalData, perm); err != nil {
		return 0, err
	}
	return appliedCount, nil
}

func buildSelectedHunkSet(selectedIDs []string) map[string]bool {
	if selectedIDs == nil {
		return nil
	}
	selected := make(map[string]bool, len(selectedIDs))
	for _, id := range selectedIDs {
		selected[id] = true
	}
	return selected
}

func verifyStagedTargetOnDisk(ch *stagedFileChange) error {
	st, statErr := os.Lstat(ch.AbsPath)
	if !ch.FileExists {
		if statErr == nil {
			return errFileChangedOnDisk
		}
		if !os.IsNotExist(statErr) {
			return statErr
		}
		return nil
	}
	return verifyExistingTargetUnchanged(ch, st, statErr)
}

func verifyExistingTargetUnchanged(ch *stagedFileChange, st os.FileInfo, statErr error) error {
	if statErr != nil {
		return errFileChangedOnDisk
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return errors.New("refusing to overwrite a symbolic link")
	}
	if st.IsDir() {
		return fmt.Errorf("%q is a directory", ch.RelPath)
	}
	curBytes, readErr := os.ReadFile(ch.AbsPath)
	if readErr != nil {
		return readErr
	}
	if sha256Hex(curBytes) != ch.OrigSHA256 {
		return errFileChangedOnDisk
	}
	return nil
}

func renderStagedContent(ch *stagedFileChange, selected map[string]bool) (string, int) {
	if !ch.FileExists || ch.Kind == "rulebook" {
		if selected != nil && len(ch.Hunks) > 0 && !selected[ch.Hunks[0].ID] {
			return "", 0
		}
		return ch.NewContentLF, 1
	}
	appliedCount := countSelectedHunks(ch.Hunks, selected)
	if appliedCount == 0 {
		return "", 0
	}
	return spliceHunks(ch.OrigLF, ch.Hunks, selected), appliedCount
}

func countSelectedHunks(hunks []codeEditHunk, selected map[string]bool) int {
	if selected == nil {
		return len(hunks)
	}
	count := 0
	for _, h := range hunks {
		if selected[h.ID] {
			count++
		}
	}
	return count
}

// --- Localhost Review HTTP Server ---

type reviewDecision struct {
	Approved     bool
	AppliedHunks int
	TotalHunks   int
	Source       string // "browser" or "terminal"
	Err          error
}

type reviewItem struct {
	mu           sync.Mutex
	Change       *stagedFileChange
	Status       string // "pending", "applied", "rejected", "error"
	AppliedHunks int
	TotalHunks   int
	ResolvedBy   string
	ErrorMsg     string
	CreatedAt    time.Time
	doneCh       chan reviewDecision
	doneOnce     sync.Once
	onApply      func(appliedCount int)
}

func (ri *reviewItem) finish(dec reviewDecision) {
	ri.doneOnce.Do(func() {
		ri.doneCh <- dec
		close(ri.doneCh)
	})
}

type agentReviewServer struct {
	mu       sync.Mutex
	repoName string
	token    string
	csrf     string
	hostAddr string // "127.0.0.1:<port>"
	listener net.Listener
	server   *http.Server
	items    map[string]*reviewItem
	order    []string
	nextID   int
}

func randomURLToken(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func newAgentReviewServer(repoName string) (*agentReviewServer, error) {
	token, err := randomURLToken(24)
	if err != nil {
		return nil, err
	}
	csrf, err := randomURLToken(24)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}

	rs := &agentReviewServer{
		repoName: repoName,
		token:    token,
		csrf:     csrf,
		hostAddr: ln.Addr().String(),
		listener: ln,
		items:    map[string]*reviewItem{},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", rs.handleHTTP)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
	}
	rs.server = srv
	go func() {
		_ = srv.Serve(ln)
	}()
	return rs, nil
}

func (rs *agentReviewServer) Close() {
	if rs == nil {
		return
	}
	rs.mu.Lock()
	srv := rs.server
	rs.server = nil
	rs.mu.Unlock()
	if srv != nil {
		// Close immediately so lingering browser keep-alive or polling sockets
		// never stall CLI shutdown or Ctrl+C exit.
		_ = srv.Close()
	}
}

func (rs *agentReviewServer) BaseURL() string {
	return "http://" + rs.hostAddr + "/review/" + rs.token + "/"
}

func (rs *agentReviewServer) Register(ch *stagedFileChange, onApply func(appliedCount int)) (*reviewItem, string) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.nextID++
	id := strconv.Itoa(rs.nextID)
	ch.ID = id
	item := &reviewItem{
		Change:     ch,
		Status:     "pending",
		TotalHunks: len(ch.Hunks),
		CreatedAt:  time.Now(),
		doneCh:     make(chan reviewDecision, 1),
		onApply:    onApply,
	}
	rs.items[id] = item
	rs.order = append(rs.order, id)
	return item, "http://" + rs.hostAddr + "/review/" + rs.token + "/" + id
}

func (rs *agentReviewServer) getItem(id string) *reviewItem {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return rs.items[id]
}

// ResolveFromTerminal marks a pending review item as applied or rejected from
// the terminal prompt so any open browser tab immediately reflects the outcome.
func (rs *agentReviewServer) ResolveFromTerminal(item *reviewItem, status string, applied int, errMsg string) {
	if item == nil {
		return
	}
	item.mu.Lock()
	if item.Status == "pending" {
		item.Status = status
		item.AppliedHunks = applied
		item.ResolvedBy = "terminal"
		item.ErrorMsg = errMsg
	}
	item.mu.Unlock()
}

func (rs *agentReviewServer) setSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
}

func (rs *agentReviewServer) validHost(host string) bool {
	_, port, err := net.SplitHostPort(rs.hostAddr)
	if err != nil {
		return false
	}
	return host == "127.0.0.1:"+port || host == "localhost:"+port
}

func (rs *agentReviewServer) validOrigin(origin string) bool {
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.Path != "" {
		return false
	}
	return rs.validHost(u.Host)
}

func (rs *agentReviewServer) tokenMatches(candidate string) bool {
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(rs.token)) == 1
}

func (rs *agentReviewServer) csrfMatches(candidate string) bool {
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(rs.csrf)) == 1
}

func (rs *agentReviewServer) handleHTTP(w http.ResponseWriter, r *http.Request) {
	rs.setSecurityHeaders(w)
	if !rs.validHost(r.Host) {
		http.Error(w, "invalid host", http.StatusForbidden)
		return
	}

	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/review/"):
		rs.handleReviewPage(w, r)
	case strings.HasPrefix(p, "/api/review/"):
		rs.handleReviewAPI(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (rs *agentReviewServer) handleReviewPage(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/review/")
	parts := strings.Split(rest, "/")
	if len(parts) < 1 || !rs.tokenMatches(parts[0]) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if len(parts) == 1 || parts[1] == "" {
		rs.serveDashboard(w)
		return
	}
	if len(parts) == 2 {
		rs.serveItemPage(w, r, parts[1])
		return
	}
	http.NotFound(w, r)
}

func (rs *agentReviewServer) handleReviewAPI(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/review/")
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || !rs.tokenMatches(parts[0]) {
		http.NotFound(w, r)
		return
	}
	id, action := parts[1], parts[2]
	switch action {
	case "status":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		rs.serveItemStatus(w, r, id)
	case "decide":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !rs.validOrigin(r.Header.Get("Origin")) {
			http.Error(w, "invalid origin", http.StatusForbidden)
			return
		}
		rs.handleDecide(w, r, id)
	default:
		http.NotFound(w, r)
	}
}

func writeReviewJSON(w http.ResponseWriter, statusCode int, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	if statusCode != http.StatusOK {
		w.WriteHeader(statusCode)
	}
	_ = json.NewEncoder(w).Encode(payload)
}

func (rs *agentReviewServer) serveItemStatus(w http.ResponseWriter, r *http.Request, id string) {
	item := rs.getItem(id)
	if item == nil {
		http.NotFound(w, r)
		return
	}
	item.mu.Lock()
	payload := map[string]any{
		"id":           id,
		"status":       item.Status,
		"appliedHunks": item.AppliedHunks,
		"totalHunks":   item.TotalHunks,
		"resolvedBy":   item.ResolvedBy,
		"error":        item.ErrorMsg,
	}
	item.mu.Unlock()
	writeReviewJSON(w, http.StatusOK, payload)
}

type reviewDecideRequest struct {
	Action  string   `json:"action"`
	HunkIDs []string `json:"hunkIds"`
	CSRF    string   `json:"csrf"`
}

func (rs *agentReviewServer) parseDecideRequest(r *http.Request) (reviewDecideRequest, int, string) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxReviewDecisionBytes+1))
	if err != nil || len(body) > maxReviewDecisionBytes {
		return reviewDecideRequest{}, http.StatusBadRequest, "invalid request body"
	}
	var req reviewDecideRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return reviewDecideRequest{}, http.StatusBadRequest, "invalid JSON"
	}
	if !rs.csrfMatches(req.CSRF) {
		return reviewDecideRequest{}, http.StatusForbidden, "invalid csrf token"
	}
	if req.Action != "apply" && req.Action != "reject" {
		return reviewDecideRequest{}, http.StatusBadRequest, "action must be apply or reject"
	}
	return req, 0, ""
}

func validateSelectedHunkIDs(hunks []codeEditHunk, selected []string) error {
	if len(selected) == 0 {
		return errors.New("select at least one hunk to apply, or click Reject")
	}
	known := make(map[string]bool, len(hunks))
	for _, h := range hunks {
		known[h.ID] = true
	}
	for _, hid := range selected {
		if !known[hid] {
			return fmt.Errorf("unknown hunk id %q", hid)
		}
	}
	return nil
}

func (rs *agentReviewServer) handleDecide(w http.ResponseWriter, r *http.Request, id string) {
	item := rs.getItem(id)
	if item == nil {
		http.Error(w, "change not found", http.StatusNotFound)
		return
	}
	req, statusCode, errMsg := rs.parseDecideRequest(r)
	if statusCode != 0 {
		http.Error(w, errMsg, statusCode)
		return
	}

	item.mu.Lock()
	if item.Status != "pending" {
		status := item.Status
		resolvedBy := item.ResolvedBy
		item.mu.Unlock()
		writeReviewJSON(w, http.StatusConflict, map[string]any{
			"ok":         false,
			"status":     status,
			"resolvedBy": resolvedBy,
			"error":      fmt.Sprintf("already %s (%s)", status, resolvedBy),
		})
		return
	}
	if req.Action == "reject" {
		rs.rejectItemLocked(w, item)
		return
	}
	rs.applyItemLocked(w, item, req.HunkIDs)
}

// rejectItemLocked completes a browser rejection. Caller must hold item.mu,
// which is released before finishing or writing the HTTP response.
func (rs *agentReviewServer) rejectItemLocked(w http.ResponseWriter, item *reviewItem) {
	item.Status = "rejected"
	item.ResolvedBy = "browser"
	total := item.TotalHunks
	item.mu.Unlock()
	item.finish(reviewDecision{Approved: false, TotalHunks: total, Source: "browser"})
	writeReviewJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "rejected"})
}

// applyItemLocked validates requested hunk IDs and applies the staged change.
// Caller must hold item.mu, which is released on all paths.
func (rs *agentReviewServer) applyItemLocked(w http.ResponseWriter, item *reviewItem, selected []string) {
	if err := validateSelectedHunkIDs(item.Change.Hunks, selected); err != nil {
		item.mu.Unlock()
		writeReviewJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	applied, applyErr := applyStagedChange(item.Change, selected)
	if applyErr != nil {
		rs.failItemApplyLocked(w, item, applyErr)
		return
	}

	item.Status = "applied"
	item.AppliedHunks = applied
	item.ResolvedBy = "browser"
	onApply := item.onApply
	total := item.TotalHunks
	item.mu.Unlock()

	if onApply != nil {
		onApply(applied)
	}
	item.finish(reviewDecision{
		Approved:     true,
		AppliedHunks: applied,
		TotalHunks:   total,
		Source:       "browser",
	})
	writeReviewJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"status":       "applied",
		"appliedHunks": applied,
		"totalHunks":   total,
	})
}

// failItemApplyLocked records an apply error, releases item.mu, and responds.
func (rs *agentReviewServer) failItemApplyLocked(w http.ResponseWriter, item *reviewItem, applyErr error) {
	item.ErrorMsg = applyErr.Error()
	statusCode := http.StatusInternalServerError
	if errors.Is(applyErr, errFileChangedOnDisk) {
		item.Status = "error"
		item.ResolvedBy = "browser"
		statusCode = http.StatusConflict
		total := item.TotalHunks
		item.mu.Unlock()
		item.finish(reviewDecision{Approved: false, TotalHunks: total, Source: "browser", Err: applyErr})
	} else {
		item.mu.Unlock()
	}
	writeReviewJSON(w, statusCode, map[string]any{"ok": false, "error": applyErr.Error()})
}

func safeEmbeddedJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	s := string(b)
	s = strings.ReplaceAll(s, "&", `\u0026`)
	s = strings.ReplaceAll(s, "<", `\u003c`)
	s = strings.ReplaceAll(s, ">", `\u003e`)
	s = strings.ReplaceAll(s, "\u2028", `\u2028`)
	s = strings.ReplaceAll(s, "\u2029", `\u2029`)
	return s
}

func escapedFileURLPath(absPath string) string {
	slash := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	segs := strings.Split(slash, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return strings.Join(segs, "/")
}

func fileURI(absPath string) string {
	return "file://" + escapedFileURLPath(absPath)
}

func editorURI(scheme, absPath string, line int) string {
	if line < 1 {
		line = 1
	}
	return fmt.Sprintf("%s://file%s:%d", scheme, escapedFileURLPath(absPath), line)
}

func (rs *agentReviewServer) serveItemPage(w http.ResponseWriter, r *http.Request, id string) {
	item := rs.getItem(id)
	if item == nil {
		http.NotFound(w, r)
		return
	}
	item.mu.Lock()
	ch := item.Change
	firstLine := firstHunkLine(ch.Hunks)
	payload := map[string]any{
		"mode":         "item",
		"id":           id,
		"repoName":     rs.repoName,
		"kind":         ch.Kind,
		"rulebookName": ch.RulebookName,
		"rules":        ch.Rules,
		"relPath":      ch.RelPath,
		"summary":      ch.Summary,
		"fileExists":   ch.FileExists,
		"status":       item.Status,
		"appliedHunks": item.AppliedHunks,
		"totalHunks":   item.TotalHunks,
		"resolvedBy":   item.ResolvedBy,
		"error":        item.ErrorMsg,
		"hunks":        ch.Hunks,
		"vscodeUrl":    editorURI("vscode", ch.AbsPath, firstLine),
		"cursorUrl":    editorURI("cursor", ch.AbsPath, firstLine),
		"decideUrl":    "/api/review/" + rs.token + "/" + id + "/decide",
		"statusUrl":    "/api/review/" + rs.token + "/" + id + "/status",
		"dashboardUrl": "/review/" + rs.token + "/",
		"csrf":         rs.csrf,
	}
	item.mu.Unlock()

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, strings.Replace(reviewPageHTMLTemplate, "__REVIEW_JSON__", safeEmbeddedJSON(payload), 1))
}

func (rs *agentReviewServer) serveDashboard(w http.ResponseWriter) {
	rs.mu.Lock()
	ids := append([]string(nil), rs.order...)
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		it := rs.items[id]
		if it == nil {
			continue
		}
		it.mu.Lock()
		items = append(items, map[string]any{
			"id":           id,
			"kind":         it.Change.Kind,
			"relPath":      it.Change.RelPath,
			"summary":      it.Change.Summary,
			"fileExists":   it.Change.FileExists,
			"status":       it.Status,
			"appliedHunks": it.AppliedHunks,
			"totalHunks":   it.TotalHunks,
			"resolvedBy":   it.ResolvedBy,
			"url":          "/review/" + rs.token + "/" + id,
		})
		it.mu.Unlock()
	}
	rs.mu.Unlock()

	payload := map[string]any{
		"mode":     "dashboard",
		"repoName": rs.repoName,
		"items":    items,
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, strings.Replace(reviewPageHTMLTemplate, "__REVIEW_JSON__", safeEmbeddedJSON(payload), 1))
}

// --- Tool handler for propose_code_change ---

func (s *repoSandbox) currentReviewServer() *agentReviewServer {
	if s == nil {
		return nil
	}
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	return s.reviewServer
}

func (s *repoSandbox) ensureReviewServer() (*agentReviewServer, error) {
	s.reviewMu.Lock()
	defer s.reviewMu.Unlock()
	if s.reviewServer != nil {
		return s.reviewServer, nil
	}
	srv, err := newAgentReviewServer(s.rootName)
	if err != nil {
		return nil, err
	}
	s.reviewServer = srv
	return srv, nil
}

func (s *repoSandbox) close() {
	if s == nil {
		return
	}
	s.reviewMu.Lock()
	srv := s.reviewServer
	s.reviewServer = nil
	s.reviewMu.Unlock()
	if srv != nil {
		srv.Close()
	}
	if s.lineReader != nil {
		s.lineReader.Close()
	}
}

func (s *repoSandbox) reviewDashboardURL() string {
	srv := s.currentReviewServer()
	if srv == nil {
		return ""
	}
	return srv.BaseURL()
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

func firstHunkLine(hunks []codeEditHunk) int {
	if len(hunks) > 0 && hunks[0].StartLine > 0 {
		return hunks[0].StartLine
	}
	return 1
}

func reviewDecisionChannels(lr *sessionLineReader, item *reviewItem) (<-chan sessionLine, <-chan reviewDecision) {
	var lineCh <-chan sessionLine
	if lr != nil {
		lineCh = lr.ch
	}
	var doneCh <-chan reviewDecision
	if item != nil {
		doneCh = item.doneCh
	}
	return lineCh, doneCh
}

func waitForBrowserDecision(ctx context.Context, doneCh <-chan reviewDecision) (string, *reviewDecision) {
	if doneCh == nil {
		return "decline", nil
	}
	select {
	case <-ctx.Done():
		return "cancel", nil
	case dec, ok := <-doneCh:
		if ok {
			return "browser", &dec
		}
		return "decline", nil
	}
}

func (s *repoSandbox) waitForDecision(ctx context.Context, item *reviewItem, reviewURL string, promptFn func()) (action string, browserDec *reviewDecision) {
	lr := s.activeLineReader()
	lr.start()
	lineCh, doneCh := reviewDecisionChannels(lr, item)

	promptFn()

	for {
		select {
		case <-ctx.Done():
			return "cancel", nil
		case dec, ok := <-doneCh:
			if ok {
				return "browser", &dec
			}
			return "decline", nil
		case res, ok := <-lineCh:
			if !ok {
				return "decline", nil
			}
			act, dec, reprompt := s.handleDecisionLine(ctx, res, reviewURL, doneCh)
			if !reprompt {
				return act, dec
			}
			promptFn()
		}
	}
}

func (s *repoSandbox) handleDecisionLine(ctx context.Context, res sessionLine, reviewURL string, doneCh <-chan reviewDecision) (string, *reviewDecision, bool) {
	ans := strings.ToLower(strings.TrimSpace(res.line))
	if res.err == io.EOF && ans == "" {
		return "decline", nil, false
	}
	switch ans {
	case "y", "yes":
		return "apply_all", nil, false
	case "o", "open":
		return s.handleOpenReviewDecision(ctx, res.err, reviewURL, doneCh)
	default:
		return "decline", nil, false
	}
}

func (s *repoSandbox) handleOpenReviewDecision(ctx context.Context, readErr error, reviewURL string, doneCh <-chan reviewDecision) (string, *reviewDecision, bool) {
	if reviewURL == "" {
		return "decline", nil, false
	}
	if err := openBrowser(ctx, reviewURL); err != nil {
		s.activeUI().PrintWarning("Could not open browser automatically; open the link above.")
	} else {
		s.activeUI().PrintStatusNote("  Opened review UI in browser — approve/reject there, or type y/n here.")
	}
	if readErr == io.EOF {
		// No more stdin; wait for browser decision or context cancel.
		act, dec := waitForBrowserDecision(ctx, doneCh)
		return act, dec, false
	}
	return "", nil, true
}

func (s *repoSandbox) recordProposedCodeChange(change *stagedFileChange, written bool, hunks int, reason string) {
	s.proposed = append(s.proposed, agentProposedFile{
		Path:    change.RelPath,
		Kind:    "code",
		Summary: change.Summary,
		Written: written,
		Reason:  reason,
		Hunks:   hunks,
	})
}

func (s *repoSandbox) resolveReviewItem(item *reviewItem, status string, applied int, errMsg string) {
	if item == nil {
		return
	}
	if srv := s.currentReviewServer(); srv != nil {
		srv.ResolveFromTerminal(item, status, applied, errMsg)
	}
}

func (s *repoSandbox) registerCodeChangeReview(ui *agentUI, change *stagedFileChange) (*reviewItem, string) {
	srv, srvErr := s.ensureReviewServer()
	if srvErr != nil {
		return nil, ""
	}
	item, reviewURL := srv.Register(change, nil)
	if s.out != nil {
		ui.PrintReviewLink(s.out, reviewURL)
	}
	return item, reviewURL
}

func (s *repoSandbox) applyCodeChangeNow(ui *agentUI, change *stagedFileChange, item *reviewItem) map[string]any {
	applied, applyErr := applyStagedChange(change, nil)
	if applyErr != nil {
		s.resolveReviewItem(item, "error", 0, applyErr.Error())
		ui.PrintLocalTool("change", fmt.Sprintf("%s (%s)", change.RelPath, truncateRunes(applyErr.Error(), 48)), false)
		return map[string]any{
			"ok":      false,
			"written": false,
			"path":    change.RelPath,
			"error":   applyErr.Error(),
		}
	}
	s.resolveReviewItem(item, "applied", applied, "")
	ui.PrintLocalToolSuccess("applied", fmt.Sprintf("%s (%s)", change.RelPath, countOf(applied, "hunk")))
	s.recordProposedCodeChange(change, true, applied, "")
	return map[string]any{
		"ok":            true,
		"written":       true,
		"path":          change.RelPath,
		"applied_hunks": applied,
		"total_hunks":   len(change.Hunks),
	}
}

func (s *repoSandbox) finishBrowserCodeChange(ui *agentUI, change *stagedFileChange, browserDec *reviewDecision) map[string]any {
	if browserDec != nil && browserDec.Err != nil {
		ui.PrintLocalTool("change", fmt.Sprintf("%s (%s)", change.RelPath, truncateRunes(browserDec.Err.Error(), 48)), false)
		s.recordProposedCodeChange(change, false, len(change.Hunks), "conflict")
		return map[string]any{
			"ok":      false,
			"written": false,
			"path":    change.RelPath,
			"error":   browserDec.Err.Error(),
		}
	}
	if s.out != nil {
		fmt.Fprintln(s.out)
	}
	if browserDec != nil && browserDec.Approved {
		ui.PrintLocalToolSuccess("applied", fmt.Sprintf("%s (%d/%d hunks via review UI)", change.RelPath, browserDec.AppliedHunks, browserDec.TotalHunks))
		s.recordProposedCodeChange(change, true, browserDec.AppliedHunks, "")
		return map[string]any{
			"ok":            true,
			"written":       true,
			"path":          change.RelPath,
			"applied_hunks": browserDec.AppliedHunks,
			"total_hunks":   browserDec.TotalHunks,
			"via":           "review_ui",
		}
	}
	ui.PrintLocalToolMuted("declined", change.RelPath+" (via review UI)")
	s.recordProposedCodeChange(change, false, len(change.Hunks), "user_declined")
	return map[string]any{
		"ok":      true,
		"written": false,
		"path":    change.RelPath,
		"reason":  "user_declined",
	}
}

func (s *repoSandbox) finishCodeChangeDecision(ui *agentUI, change *stagedFileChange, item *reviewItem, action string, browserDec *reviewDecision) map[string]any {
	switch action {
	case "browser":
		return s.finishBrowserCodeChange(ui, change, browserDec)
	case "apply_all":
		return s.applyCodeChangeNow(ui, change, item)
	case "cancel":
		s.resolveReviewItem(item, "cancelled", 0, "")
		return map[string]any{
			"ok":      false,
			"written": false,
			"path":    change.RelPath,
			"reason":  "cancelled",
		}
	default:
		s.resolveReviewItem(item, "rejected", 0, "")
		ui.PrintLocalToolMuted("declined", change.RelPath)
		s.recordProposedCodeChange(change, false, len(change.Hunks), "user_declined")
		return map[string]any{
			"ok":      true,
			"written": false,
			"path":    change.RelPath,
			"reason":  "user_declined",
		}
	}
}

func (s *repoSandbox) toolProposeCodeChange(ctx context.Context, args map[string]any) map[string]any {
	rawPath := strings.TrimSpace(argString(args, "path"))
	summary := strings.TrimSpace(argString(args, "summary"))
	newContent := argString(args, "new_content")
	rawEdits := args["edits"]

	ui := s.activeUI()
	ui.StopSpinner()

	change, err := s.prepareCodeChange(rawPath, summary, rawEdits, newContent)
	if err != nil {
		label := fallbackLabel(rawPath, "(missing path)")
		ui.PrintLocalTool("change", fmt.Sprintf("%s (%s)", label, truncateRunes(err.Error(), 56)), false)
		return map[string]any{
			"ok":      false,
			"written": false,
			"path":    rawPath,
			"error":   err.Error(),
		}
	}

	ui.PrintLocalTool("change", fmt.Sprintf("%s (%s)", change.RelPath, countOf(len(change.Hunks), "hunk")), true)
	if !s.jsonOut && s.out != nil {
		ui.PrintProposedCodeChange(s.out, change.RelPath, change.AbsPath, firstHunkLine(change.Hunks), change.Summary, change.FileExists, change.Hunks, change.FullDiff)
	}
	if s.autoYes {
		return s.applyCodeChangeNow(ui, change, nil)
	}
	if s.jsonOut {
		s.recordProposedCodeChange(change, false, len(change.Hunks), "confirmation_required")
		return map[string]any{
			"ok":          true,
			"written":     false,
			"path":        change.RelPath,
			"total_hunks": len(change.Hunks),
			"reason":      "confirmation_required",
		}
	}

	item, reviewURL := s.registerCodeChangeReview(ui, change)
	promptFn := func() {
		if s.out != nil {
			ui.PrintApplyConfirmPrompt(s.out, change.RelPath, reviewURL != "")
		}
	}
	action, browserDec := s.waitForDecision(ctx, item, reviewURL, promptFn)
	return s.finishCodeChangeDecision(ui, change, item, action, browserDec)
}

const reviewPageHTMLTemplate = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>Threadify Change Review</title>
<style>
  :root {
    --bg: #0f1117;
    --panel: #171b24;
    --panel-2: #1e2430;
    --border: #2c3445;
    --text: #e6ebf4;
    --muted: #9aa6bc;
    --accent: #38bdf8;
    --green: #22c55e;
    --green-bg: rgba(34, 197, 94, 0.14);
    --red: #f87171;
    --red-bg: rgba(248, 113, 113, 0.14);
    --amber: #f59e0b;
    --amber-bg: rgba(245, 158, 11, 0.14);
    --mono: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
    --sans: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
  }
  @media (prefers-color-scheme: light) {
    :root {
      --bg: #f6f8fb;
      --panel: #ffffff;
      --panel-2: #f1f5f9;
      --border: #d8e0ec;
      --text: #111827;
      --muted: #5b667a;
      --accent: #0284c7;
      --green: #15803d;
      --green-bg: rgba(22, 163, 74, 0.12);
      --red: #b91c1c;
      --red-bg: rgba(220, 38, 38, 0.10);
      --amber: #b45309;
      --amber-bg: rgba(217, 119, 6, 0.12);
    }
  }
  * { box-sizing: border-box; }
  body {
    margin: 0;
    background: var(--bg);
    color: var(--text);
    font-family: var(--sans);
    line-height: 1.5;
  }
  .wrap { max-width: 1080px; margin: 0 auto; padding: 24px 20px 80px; }
  .topbar {
    display: flex; align-items: center; justify-content: space-between;
    gap: 12px; flex-wrap: wrap; margin-bottom: 18px;
  }
  .brand { font-weight: 700; font-size: 16px; display: flex; align-items: center; gap: 8px; }
  .brand-dot { color: var(--accent); }
  .pill {
    display: inline-flex; align-items: center; padding: 2px 10px;
    border-radius: 999px; font-size: 12px; font-weight: 600;
    border: 1px solid var(--border); background: var(--panel-2); color: var(--muted);
  }
  .pill.applied { color: var(--green); background: var(--green-bg); border-color: var(--green); }
  .pill.rejected { color: var(--amber); background: var(--amber-bg); border-color: var(--amber); }
  .pill.error { color: var(--red); background: var(--red-bg); border-color: var(--red); }
  .pill.pending { color: var(--accent); border-color: var(--accent); }
  .card {
    background: var(--panel); border: 1px solid var(--border);
    border-radius: 10px; margin-bottom: 16px; overflow: hidden;
  }
  .card-hd {
    display: flex; align-items: center; justify-content: space-between; gap: 12px;
    padding: 12px 16px; background: var(--panel-2); border-bottom: 1px solid var(--border);
    flex-wrap: wrap;
  }
  .file-path { font-family: var(--mono); font-size: 14px; font-weight: 600; word-break: break-all; }
  .summary { padding: 12px 16px; color: var(--text); font-size: 14px; border-bottom: 1px solid var(--border); }
  .editor-links { display: flex; gap: 8px; flex-wrap: wrap; }
  a.btn, button.btn {
    display: inline-flex; align-items: center; gap: 6px;
    padding: 7px 14px; border-radius: 7px; font-size: 13px; font-weight: 600;
    border: 1px solid var(--border); background: var(--panel); color: var(--text);
    text-decoration: none; cursor: pointer;
  }
  a.btn:hover, button.btn:hover { border-color: var(--accent); }
  button.btn-primary { background: var(--green); border-color: var(--green); color: #ffffff; }
  button.btn-primary:hover { filter: brightness(1.06); }
  button.btn-danger { color: var(--red); border-color: var(--red); background: transparent; }
  button.btn-danger:hover { background: var(--red-bg); }
  button:disabled { opacity: 0.45; cursor: not-allowed; }
  .hunk-label { display: flex; align-items: center; gap: 10px; cursor: pointer; font-size: 13px; font-weight: 600; }
  .hunk-meta { font-family: var(--mono); font-size: 12px; color: var(--muted); font-weight: 400; }
  .diff {
    margin: 0; padding: 10px 0; overflow-x: auto;
    font-family: var(--mono); font-size: 12.5px; line-height: 1.5;
  }
  .diff-line { padding: 0 16px; white-space: pre; }
  .diff-add { background: var(--green-bg); color: var(--green); }
  .diff-del { background: var(--red-bg); color: var(--red); }
  .diff-hdr { color: var(--accent); font-weight: 600; padding-top: 4px; padding-bottom: 2px; }
  .diff-meta { color: var(--muted); }
  .actionbar {
    position: sticky; bottom: 0; left: 0; right: 0;
    background: var(--panel); border-top: 1px solid var(--border);
    padding: 12px 20px; display: flex; align-items: center; justify-content: space-between;
    gap: 12px; flex-wrap: wrap;
  }
  .banner {
    padding: 12px 16px; border-radius: 8px; margin-bottom: 16px; font-size: 14px; font-weight: 500;
    border: 1px solid var(--border);
  }
  .banner.applied { background: var(--green-bg); border-color: var(--green); color: var(--green); }
  .banner.rejected { background: var(--amber-bg); border-color: var(--amber); color: var(--amber); }
  .banner.error { background: var(--red-bg); border-color: var(--red); color: var(--red); }
  .dash-row {
    display: flex; align-items: center; justify-content: space-between; gap: 12px;
    padding: 12px 16px; border-bottom: 1px solid var(--border); flex-wrap: wrap;
  }
  .dash-row:last-child { border-bottom: none; }
</style>
</head>
<body>
<div class="wrap" id="app"></div>
<script id="review-data" type="application/json">__REVIEW_JSON__</script>
<script>
(function () {
  var data = JSON.parse(document.getElementById("review-data").textContent);
  var app = document.getElementById("app");

  function el(tag, cls, text) {
    var node = document.createElement(tag);
    if (cls) node.className = cls;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function renderDiffLines(diffText) {
    var box = el("div", "diff");
    var lines = String(diffText || "").split("\n");
    for (var i = 0; i < lines.length; i++) {
      var line = lines[i];
      if (i === lines.length - 1 && line === "") continue;
      var cls = "diff-line";
      if (line.indexOf("+++ ") === 0 || line.indexOf("--- ") === 0) cls += " diff-meta";
      else if (line.indexOf("@@ ") === 0) cls += " diff-hdr";
      else if (line.indexOf("+") === 0) cls += " diff-add";
      else if (line.indexOf("-") === 0) cls += " diff-del";
      box.appendChild(el("div", cls, line));
    }
    return box;
  }

  function renderTopbar(titleRight) {
    var bar = el("div", "topbar");
    var left = el("div", "brand");
    left.appendChild(el("span", "brand-dot", "◆"));
    left.appendChild(el("span", "", "Threadify Change Review"));
    if (data.repoName) left.appendChild(el("span", "pill", data.repoName));
    bar.appendChild(left);
    if (titleRight) bar.appendChild(titleRight);
    return bar;
  }

  if (data.mode === "dashboard") {
    app.appendChild(renderTopbar(null));
    var card = el("div", "card");
    var hd = el("div", "card-hd");
    hd.appendChild(el("div", "file-path", "Session Proposed Changes"));
    card.appendChild(hd);
    var items = data.items || [];
    if (!items.length) {
      card.appendChild(el("div", "summary", "No changes have been proposed in this session yet."));
    } else {
      items.forEach(function (it) {
        var row = el("div", "dash-row");
        var info = el("div", "");
        info.appendChild(el("div", "file-path", it.relPath));
        if (it.summary) info.appendChild(el("div", "hunk-meta", it.summary));
        row.appendChild(info);
        var right = el("div", "editor-links");
        right.appendChild(el("span", "pill " + it.status, it.status));
        var link = el("a", "btn", "Inspect");
        link.href = it.url;
        right.appendChild(link);
        row.appendChild(right);
        card.appendChild(row);
      });
    }
    app.appendChild(card);
    return;
  }

  var state = {
    status: data.status || "pending",
    appliedHunks: data.appliedHunks || 0,
    totalHunks: data.totalHunks || (data.hunks || []).length,
    resolvedBy: data.resolvedBy || "",
    error: data.error || "",
    busy: false,
    selected: {}
  };
  (data.hunks || []).forEach(function (h) { state.selected[h.id] = true; });

  var statusPill = el("span", "pill");
  var bannerSlot = el("div", "");
  var actionSlot = el("div", "");

  function selectedIDs() {
    var ids = [];
    (data.hunks || []).forEach(function (h) {
      if (state.selected[h.id]) ids.push(h.id);
    });
    return ids;
  }

  function updateStatusUI() {
    statusPill.className = "pill " + state.status;
    statusPill.textContent = state.status;
    bannerSlot.textContent = "";
    if (state.status === "applied") {
      bannerSlot.appendChild(el(
        "div", "banner applied",
        "✓ Applied " + state.appliedHunks + " of " + state.totalHunks + " hunk(s) to " + data.relPath +
        (state.resolvedBy ? " (" + state.resolvedBy + ")" : "") + " — you can return to your terminal."
      ));
    } else if (state.status === "rejected") {
      bannerSlot.appendChild(el(
        "div", "banner rejected",
        "Declined — no files were modified. You can return to your terminal."
      ));
    } else if (state.status === "cancelled") {
      bannerSlot.appendChild(el(
        "div", "banner rejected",
        "Cancelled from terminal — no files were modified."
      ));
    } else if (state.error) {
      bannerSlot.appendChild(el("div", "banner error", state.error));
    }

    actionSlot.textContent = "";
    if (state.status === "pending") {
      var bar = el("div", "actionbar");
      var ids = selectedIDs();
      bar.appendChild(el("div", "hunk-meta", ids.length + " of " + state.totalHunks + " hunk(s) selected"));
      var btns = el("div", "editor-links");
      var rejectBtn = el("button", "btn btn-danger", "Reject");
      rejectBtn.disabled = state.busy;
      rejectBtn.addEventListener("click", function () { submitDecision("reject"); });
      var applyBtn = el("button", "btn btn-primary", data.fileExists ? "Approve & Apply Selected" : "Approve & Create File");
      applyBtn.disabled = state.busy || ids.length === 0;
      applyBtn.addEventListener("click", function () { submitDecision("apply"); });
      btns.appendChild(rejectBtn);
      btns.appendChild(applyBtn);
      bar.appendChild(btns);
      actionSlot.appendChild(bar);
    }

    var boxes = document.querySelectorAll("input[data-hunk-id]");
    for (var i = 0; i < boxes.length; i++) {
      boxes[i].disabled = state.status !== "pending" || state.busy;
    }
  }

  function submitDecision(action) {
    state.busy = true;
    state.error = "";
    updateStatusUI();
    fetch(data.decideUrl, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        action: action,
        hunkIds: action === "apply" ? selectedIDs() : [],
        csrf: data.csrf
      })
    }).then(function (resp) {
      return resp.text().then(function (txt) {
        var body = null;
        try { body = JSON.parse(txt); } catch (_) { body = { ok: false, error: (txt && txt.trim()) || ("HTTP " + resp.status) }; }
        return { ok: resp.ok, body: body };
      });
    }).then(function (res) {
      state.busy = false;
      if (res.ok && res.body && res.body.ok) {
        state.status = res.body.status;
        state.appliedHunks = res.body.appliedHunks || 0;
        state.resolvedBy = "browser";
      } else {
        if (res.body && res.body.status) state.status = res.body.status;
        state.error = (res.body && res.body.error) || "Request failed";
      }
      updateStatusUI();
    }).catch(function (err) {
      state.busy = false;
      state.error = "Could not reach Threadify CLI: " + (err && err.message ? err.message : String(err));
      updateStatusUI();
    });
  }

  var topRight = el("div", "editor-links");
  topRight.appendChild(statusPill);
  var dashLink = el("a", "btn", "All Session Changes");
  dashLink.href = data.dashboardUrl;
  topRight.appendChild(dashLink);
  app.appendChild(renderTopbar(topRight));
  app.appendChild(bannerSlot);

  var headerCard = el("div", "card");
  var hd = el("div", "card-hd");
  var titleBox = el("div", "editor-links");
  titleBox.appendChild(el("span", "file-path", data.relPath));
  titleBox.appendChild(el("span", "pill", data.kind === "rulebook" ? "rulebook" : (data.fileExists ? "modified" : "new file")));
  hd.appendChild(titleBox);

  var editors = el("div", "editor-links");
  if (data.fileExists) {
    var vs = el("a", "btn", "Open in VS Code");
    vs.href = data.vscodeUrl;
    editors.appendChild(vs);
    var cur = el("a", "btn", "Open in Cursor");
    cur.href = data.cursorUrl;
    editors.appendChild(cur);
  }
  hd.appendChild(editors);
  headerCard.appendChild(hd);
  if (data.summary) {
    headerCard.appendChild(el("div", "summary", data.summary));
  }
  app.appendChild(headerCard);

  (data.hunks || []).forEach(function (h, idx) {
    var card = el("div", "card");
    var chd = el("div", "card-hd");
    var label = el("label", "hunk-label");
    var cb = document.createElement("input");
    cb.type = "checkbox";
    cb.checked = true;
    cb.setAttribute("data-hunk-id", h.id);
    cb.addEventListener("change", function () {
      state.selected[h.id] = cb.checked;
      updateStatusUI();
    });
    label.appendChild(cb);
    var desc = h.description ? ("Hunk " + (idx + 1) + " — " + h.description) : ("Hunk " + (idx + 1));
    label.appendChild(el("span", "", desc));
    chd.appendChild(label);
    chd.appendChild(el("span", "hunk-meta", "lines " + h.startLine + "–" + h.endLine));
    card.appendChild(chd);
    card.appendChild(renderDiffLines(h.diff));
    app.appendChild(card);
  });

  document.body.appendChild(actionSlot);
  updateStatusUI();

  // Lightly poll so resolving from the terminal updates an already-open tab.
  if (state.status === "pending") {
    var poll = setInterval(function () {
      if (state.status !== "pending") { clearInterval(poll); return; }
      fetch(data.statusUrl).then(function (r) { return r.json(); }).then(function (s) {
        if (s && s.status && s.status !== "pending") {
          state.status = s.status;
          state.appliedHunks = s.appliedHunks || 0;
          state.resolvedBy = s.resolvedBy || "";
          state.error = s.error || "";
          clearInterval(poll);
          updateStatusUI();
        }
      }).catch(function () {});
    }, 1500);
  }
})();
</script>
</body>
</html>
`
