package cli

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ledongthuc/pdf"
)

const (
	maxBPMNFileSize        = 16 << 20 // 16 MiB raw XML before stripping visual diagram coords
	defaultPDFReadPages    = 5
	maxPDFReadPages        = 10
	pdfReadTimeout         = 10 * time.Second
	pdfSearchTimeout       = 6 * time.Second
	maxPDFReadAtBytes      = 512 << 20 // guard against cyclic xref loops, not file size
	maxPDFStreamBytes      = 4 << 20
	maxPDFCallDecodedBytes = 32 << 20
	maxPDFContentStreams   = 256
	maxPDFPageFonts        = 256
	maxPDFToUnicodeBytes   = 512 << 10

	mountedDocsPrefix = "@docs"
)

var (
	errPDFInvalid = errors.New("invalid or unsupported PDF file")
	errPDFTimeout = errors.New("PDF reading exceeded its time or resource limit")
)

func isPDFFile(p string) bool {
	return strings.EqualFold(filepath.Ext(p), ".pdf")
}

func isBPMNFile(p string) bool {
	ext := strings.ToLower(filepath.Ext(p))
	return ext == ".bpmn" || ext == ".bpmn2"
}

// fileSizeAllowedForWalk allows PDFs of any size (opened via io.ReaderAt so
// embedded images are never loaded into RAM), BPMN files up to 16 MiB (before
// stripping visual BPMNDiagram coordinates), and normal files up to 1 MiB.
func fileSizeAllowedForWalk(p string, size int64) bool {
	if isPDFFile(p) {
		return size > 0
	}
	if isBPMNFile(p) {
		return size <= maxBPMNFileSize
	}
	return size <= maxRepoFileSize
}

type budgetFileReader struct {
	file      *os.File
	remaining int64
	deadline  time.Time
}

func (r *budgetFileReader) ReadAt(p []byte, off int64) (int, error) {
	if int64(len(p)) > r.remaining || time.Now().After(r.deadline) {
		panic(errPDFTimeout)
	}
	r.remaining -= int64(len(p))
	return r.file.ReadAt(p, off)
}

func hasPDFHeader(f *os.File) bool {
	var header [5]byte
	n, err := f.ReadAt(header[:], 0)
	return (err == nil || errors.Is(err, io.EOF)) && n == 5 && bytes.Equal(header[:], []byte("%PDF-"))
}

// withOpenedPDF opens absPath, verifies the PDF header, guarantees file close
// even on parser panic, and passes the streaming pdf.Reader to fn.
func withOpenedPDF(absPath string, timeout time.Duration, fn func(*pdf.Reader) error) (err error) {
	f, err := os.Open(absPath)
	if err != nil {
		return err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !hasPDFHeader(f) {
		return errPDFInvalid
	}

	defer func() {
		if recovered := recover(); recovered != nil {
			err = recoverPDFError(recovered)
		}
	}()

	br := &budgetFileReader{
		file:      f,
		remaining: maxPDFReadAtBytes,
		deadline:  time.Now().Add(timeout),
	}
	reader, err := pdf.NewReader(br, info.Size())
	if err != nil {
		return errPDFInvalid
	}
	return fn(reader)
}

func checkPDFPageStreams(page pdf.Page, total *int64) error {
	if err := checkPDFContentsValue(page.V.Key("Contents"), total); err != nil {
		return err
	}
	return checkPDFFontMaps(page, total)
}

func checkPDFContentsValue(contents pdf.Value, total *int64) error {
	if contents.IsNull() {
		return nil
	}
	if contents.Kind() != pdf.Array {
		return checkPDFStream(contents, maxPDFStreamBytes, total)
	}
	if contents.Len() > maxPDFContentStreams {
		return errPDFTimeout
	}
	for i := 0; i < contents.Len(); i++ {
		if err := checkPDFStream(contents.Index(i), maxPDFStreamBytes, total); err != nil {
			return err
		}
	}
	return nil
}

func checkPDFFontMaps(page pdf.Page, total *int64) error {
	fonts := page.Fonts()
	if len(fonts) > maxPDFPageFonts {
		return errPDFTimeout
	}
	for _, name := range fonts {
		toUnicode := page.Font(name).V.Key("ToUnicode")
		if !toUnicode.IsNull() {
			if err := checkPDFStream(toUnicode, maxPDFToUnicodeBytes, total); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkPDFStream(value pdf.Value, limit int64, total *int64) error {
	if value.Kind() == pdf.Null {
		return nil
	}
	if value.Kind() != pdf.Stream {
		return errPDFInvalid
	}
	stream := value.Reader()
	defer stream.Close()
	n, err := io.Copy(io.Discard, io.LimitReader(stream, limit+1))
	if err != nil {
		return errPDFInvalid
	}
	*total += n
	if n > limit || *total > maxPDFCallDecodedBytes {
		return errPDFTimeout
	}
	return nil
}

func recoverPDFError(recovered any) error {
	if err, ok := recovered.(error); ok && errors.Is(err, errPDFTimeout) {
		return errPDFTimeout
	}
	return errPDFInvalid
}

type pdfReadResult struct {
	TotalPages int
	StartPage  int
	EndPage    int
	Content    string
	Truncated  bool
	Warnings   []string
}

func clampPDFPageRange(startPage, endPage, maxPages, totalPages int) (int, int) {
	if startPage < 1 {
		startPage = 1
	}
	if maxPages < 1 {
		maxPages = defaultPDFReadPages
	}
	if endPage < startPage {
		endPage = startPage + defaultPDFReadPages - 1
	}
	if endPage-startPage+1 > maxPages {
		endPage = startPage + maxPages - 1
	}
	if endPage > totalPages {
		endPage = totalPages
	}
	return startPage, endPage
}

func extractPDFPageText(reader *pdf.Reader, pageNum int, decodedBytes *int64) (text, warning string, err error) {
	page := reader.Page(pageNum)
	if page.V.IsNull() {
		return "", fmt.Sprintf("Page %d could not be read.", pageNum), nil
	}
	if err := checkPDFPageStreams(page, decodedBytes); err != nil {
		return "", "", err
	}
	raw, pageErr := page.GetPlainText(nil)
	if pageErr != nil {
		return "", fmt.Sprintf("Page %d text could not be extracted.", pageNum), nil
	}
	clean := normalizeExtractedPDFText(raw)
	if clean == "" {
		return "", fmt.Sprintf("Page %d has no extractable text (may be scanned or image-only).", pageNum), nil
	}
	return clean, "", nil
}

func appendPDFPageBlock(buf *strings.Builder, pageNum int, clean string, maxBytes int) (wrote, hitCap bool) {
	block := fmt.Sprintf("--- Page %d ---\n%s", pageNum, clean)
	if buf.Len() > 0 {
		block = "\n\n" + block
	}
	if buf.Len()+len(block) <= maxBytes {
		buf.WriteString(block)
		return true, false
	}
	if buf.Len() == 0 {
		buf.WriteString(truncateBytesUTF8(block, maxBytes))
		return true, true
	}
	return false, true
}

func readPDFPages(absPath string, startPage, endPage, maxPages, maxBytes int) (pdfReadResult, error) {
	if maxBytes < 1 {
		maxBytes = maxReadBytes
	}
	var res pdfReadResult
	err := withOpenedPDF(absPath, pdfReadTimeout, func(reader *pdf.Reader) error {
		totalPages := reader.NumPage()
		if totalPages < 1 {
			return errors.New("PDF contains no readable pages")
		}
		sp, ep := clampPDFPageRange(startPage, endPage, maxPages, totalPages)
		if sp > totalPages {
			res = pdfReadResult{TotalPages: totalPages, StartPage: sp, EndPage: totalPages}
			return nil
		}
		var err error
		res, err = collectPDFPages(reader, totalPages, sp, ep, maxBytes)
		return err
	})
	return res, err
}

func collectPDFPages(reader *pdf.Reader, totalPages, startPage, endPage, maxBytes int) (pdfReadResult, error) {
	var (
		buf          strings.Builder
		warnings     []string
		decodedBytes int64
		hitByteCap   bool
	)
	actualEnd := startPage - 1

	for pageNum := startPage; pageNum <= endPage; pageNum++ {
		clean, warn, err := extractPDFPageText(reader, pageNum, &decodedBytes)
		if err != nil {
			if buf.Len() == 0 {
				return pdfReadResult{}, err
			}
			hitByteCap = true
			warnings = append(warnings, fmt.Sprintf("Stopped before page %d: %v", pageNum, err))
			break
		}
		if warn != "" {
			warnings = append(warnings, warn)
			actualEnd = pageNum
			continue
		}
		wrote, capped := appendPDFPageBlock(&buf, pageNum, clean, maxBytes)
		if wrote {
			actualEnd = pageNum
		}
		if capped {
			hitByteCap = true
			break
		}
	}
	if buf.Len() == 0 && len(warnings) == 0 {
		warnings = append(warnings, "No extractable text found in the requested page range.")
	}
	return pdfReadResult{
		TotalPages: totalPages,
		StartPage:  startPage,
		EndPage:    actualEnd,
		Content:    buf.String(),
		Truncated:  hitByteCap || actualEnd < totalPages,
		Warnings:   warnings,
	}, nil
}

type pdfSearchMatch struct {
	Path string
	Page int
	Line int
	Text string
}

type lineMatcher struct {
	lowerQuery string
	re         *regexp.Regexp
}

func (m lineMatcher) matches(line string) bool {
	if m.re != nil {
		return m.re.MatchString(line)
	}
	return strings.Contains(strings.ToLower(line), m.lowerQuery)
}

func searchPDFFile(absPath, displayPath, lowerQuery string, re *regexp.Regexp, maxMatches, maxBytes int) ([]pdfSearchMatch, int, bool, error) {
	matcher := lineMatcher{lowerQuery: lowerQuery, re: re}
	var (
		matches   []pdfSearchMatch
		usedBytes int
		truncated bool
	)
	err := withOpenedPDF(absPath, pdfSearchTimeout, func(reader *pdf.Reader) error {
		totalPages := reader.NumPage()
		var decodedBytes int64
		for pageNum := 1; pageNum <= totalPages; pageNum++ {
			clean, _, pageErr := extractPDFPageText(reader, pageNum, &decodedBytes)
			if pageErr != nil {
				if len(matches) > 0 {
					truncated = true
					return nil
				}
				return pageErr
			}
			if clean == "" {
				continue
			}
			if scanPDFPageLines(clean, displayPath, pageNum, matcher, maxMatches, maxBytes, &matches, &usedBytes) {
				truncated = true
				return nil
			}
		}
		return nil
	})
	if err != nil && len(matches) > 0 {
		return matches, usedBytes, true, nil
	}
	return matches, usedBytes, truncated, err
}

func scanPDFPageLines(clean, displayPath string, pageNum int, matcher lineMatcher, maxMatches, maxBytes int, matches *[]pdfSearchMatch, usedBytes *int) bool {
	for idx, line := range splitFileLines(clean) {
		if !matcher.matches(line) {
			continue
		}
		if len(*matches) >= maxMatches {
			return true
		}
		clipped := truncateRunes(line, maxSearchLineChars)
		entryBytes := len(displayPath) + len(clipped) + 24
		if *usedBytes+entryBytes > maxBytes {
			return true
		}
		*usedBytes += entryBytes
		*matches = append(*matches, pdfSearchMatch{
			Path: displayPath,
			Page: pageNum,
			Line: idx + 1,
			Text: clipped,
		})
	}
	return false
}

func normalizeExtractedPDFText(raw string) string {
	s := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	var out []string
	blankStreak := 0
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimRight(line, " \t")
		if strings.TrimSpace(trimmed) == "" {
			blankStreak++
			if blankStreak == 1 && len(out) > 0 {
				out = append(out, "")
			}
			continue
		}
		blankStreak = 0
		out = append(out, trimmed)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// stripBPMNDiagram removes <*BPMNDiagram>...</*BPMNDiagram> visual layout XML
// blocks so BPMN process semantics fit cleanly in the agent's read/search budget.
func stripBPMNDiagram(data []byte) (string, bool) {
	raw, stripped, ok := filterBPMNXMLTokens(data)
	if !ok || !stripped {
		return string(data), false
	}
	return compactNonEmptyLines(raw), true
}

func filterBPMNXMLTokens(data []byte) (string, bool, bool) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var out bytes.Buffer
	enc := xml.NewEncoder(&out)
	skipDepth := 0
	stripped := false

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", false, false
		}
		skipDepth, stripped, err = processBPMNToken(enc, tok, skipDepth, stripped)
		if err != nil {
			return "", false, false
		}
	}
	if err := enc.Flush(); err != nil {
		return "", false, false
	}
	return out.String(), stripped, true
}

func processBPMNToken(enc *xml.Encoder, tok xml.Token, skipDepth int, stripped bool) (int, bool, error) {
	switch t := tok.(type) {
	case xml.StartElement:
		if skipDepth > 0 {
			return skipDepth + 1, stripped, nil
		}
		if strings.EqualFold(t.Name.Local, "BPMNDiagram") {
			return 1, true, nil
		}
		return 0, stripped, enc.EncodeToken(t)
	case xml.EndElement:
		if skipDepth > 0 {
			return skipDepth - 1, stripped, nil
		}
		return 0, stripped, enc.EncodeToken(t)
	default:
		if skipDepth > 0 {
			return skipDepth, stripped, nil
		}
		return 0, stripped, enc.EncodeToken(tok)
	}
}

func compactNonEmptyLines(text string) string {
	rawLines := splitFileLines(text)
	compact := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		if strings.TrimSpace(line) != "" {
			compact = append(compact, line)
		}
	}
	return strings.Join(compact, "\n")
}

// --- Unified Read-Only External Mounts (@skills and @docs) ---

type mountSpec struct {
	prefix              string
	flagName            string
	label               string
	excludeBundledSkill bool
}

var (
	skillsMountSpec = mountSpec{prefix: mountedSkillsPrefix, flagName: "--skill", label: "skill", excludeBundledSkill: true}
	docsMountSpec   = mountSpec{prefix: mountedDocsPrefix, flagName: "--doc", label: "doc", excludeBundledSkill: false}
)

func (s *repoSandbox) docSlugs() []string {
	return mountSlugs(s.docs)
}

func mountSlugs(mounts []mountedSkill) []string {
	if len(mounts) == 0 {
		return nil
	}
	slugs := make([]string, len(mounts))
	for i, m := range mounts {
		slugs[i] = m.slug
	}
	return slugs
}

func findMountBySlug(mounts []mountedSkill, slug string) (mountedSkill, bool) {
	for _, m := range mounts {
		if m.slug == slug {
			return m, true
		}
	}
	return mountedSkill{}, false
}

func findSingleFileMountByName(mounts []mountedSkill, fileName string) (mountedSkill, bool) {
	for _, m := range mounts {
		if m.isFile && m.fileName != "" && m.fileName == fileName {
			return m, true
		}
	}
	return mountedSkill{}, false
}

func (s *repoSandbox) mountDocs(rawPaths []string) error {
	docs, err := resolveMountedDocs(rawPaths)
	if err != nil {
		return err
	}
	s.docs = docs
	return nil
}

func resolveMountedDocs(rawPaths []string) ([]mountedSkill, error) {
	return resolveMounts(rawPaths, docsMountSpec.flagName)
}

func resolveMounts(rawPaths []string, flagName string) ([]mountedSkill, error) {
	if len(rawPaths) == 0 {
		return nil, nil
	}
	usedSlugs := make(map[string]bool, len(rawPaths))
	mounts := make([]mountedSkill, 0, len(rawPaths))
	for _, raw := range rawPaths {
		resolved, info, err := validateMountSource(raw, flagName)
		if err != nil {
			return nil, err
		}
		isFile := !info.IsDir()
		slug := uniqueMountSlug(deriveSkillSlug(resolved, isFile), usedSlugs)
		m := mountedSkill{slug: slug, root: resolved, isFile: isFile}
		if isFile {
			m.fileName = filepath.Base(resolved)
		}
		mounts = append(mounts, m)
	}
	return mounts, nil
}

func validateMountSource(raw, flagName string) (string, os.FileInfo, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", nil, fmt.Errorf("%s path cannot be empty", flagName)
	}
	expanded, err := expandHomePath(p)
	if err != nil {
		return "", nil, fmt.Errorf("%s %q: %w", flagName, raw, err)
	}
	if strings.ContainsRune(expanded, '\x00') {
		return "", nil, fmt.Errorf("%s %q contains NUL byte", flagName, raw)
	}
	absPath, err := filepath.Abs(expanded)
	if err != nil {
		return "", nil, fmt.Errorf("%s %q: %w", flagName, raw, err)
	}
	resolved, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return "", nil, fmt.Errorf("%s %q: %w", flagName, raw, err)
	}
	resolved = filepath.Clean(resolved)
	info, err := os.Stat(resolved)
	if err != nil {
		return "", nil, fmt.Errorf("%s %q: %w", flagName, raw, err)
	}
	if err := checkMountAllowed(raw, flagName, absPath, resolved, info); err != nil {
		return "", nil, err
	}
	return resolved, info, nil
}

func checkMountAllowed(raw, flagName, absPath, resolved string, info os.FileInfo) error {
	if !info.IsDir() && !info.Mode().IsRegular() {
		return fmt.Errorf("%s %q must be a directory or regular file", flagName, raw)
	}
	if filepath.Dir(resolved) == resolved {
		return fmt.Errorf("%s %q cannot mount filesystem root", flagName, raw)
	}
	if isHomeDir(resolved, info) {
		return fmt.Errorf("%s %q cannot mount home directory", flagName, raw)
	}
	if !info.IsDir() && (isSecretFile(absPath) || isSecretFile(resolved)) {
		return fmt.Errorf("%s %q: access to sensitive file is blocked", flagName, raw)
	}
	return nil
}

func uniqueMountSlug(baseSlug string, used map[string]bool) string {
	slug := baseSlug
	for n := 2; used[slug]; n++ {
		slug = fmt.Sprintf("%s-%d", baseSlug, n)
	}
	used[slug] = true
	return slug
}

func isMountedPrefix(raw, prefix string) bool {
	slash := filepath.ToSlash(strings.TrimSpace(raw))
	return slash == prefix || strings.HasPrefix(slash, prefix+"/")
}

func isMountedDocPath(raw string) bool {
	return isMountedPrefix(raw, mountedDocsPrefix)
}

func parseMountedPath(raw, prefix, label string) (slug, subRel string, err error) {
	trimmed := strings.TrimSpace(raw)
	if hasParentSegment(trimmed) {
		return "", "", fmt.Errorf("path %q must not traverse parent directories", raw)
	}
	slash := strings.TrimRight(filepath.ToSlash(trimmed), "/")
	if slash == prefix {
		return "", "", nil
	}
	rest, ok := strings.CutPrefix(slash, prefix+"/")
	if !ok {
		return "", "", fmt.Errorf("invalid mounted %s path %q", label, raw)
	}
	rest = strings.TrimLeft(rest, "/")
	if rest == "" {
		return "", "", nil
	}
	slug, sub, _ := strings.Cut(rest, "/")
	return slug, cleanMountSubPath(sub), nil
}

func cleanMountSubPath(sub string) string {
	sub = strings.TrimLeft(sub, "/")
	if sub == "" {
		return ""
	}
	cleaned := strings.TrimPrefix(path.Clean("/"+sub), "/")
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func resolveMountedTarget(raw string, mounts []mountedSkill, spec mountSpec) (resolvedSkillTarget, error) {
	slug, subRel, err := parseMountedPath(raw, spec.prefix, spec.label)
	if err != nil {
		return resolvedSkillTarget{}, err
	}
	if slug == "" {
		return resolvedSkillTarget{allSkills: true, virtPath: spec.prefix, isDir: true}, nil
	}
	m, ok := findMountBySlug(mounts, slug)
	if !ok {
		if subRel == "" {
			if fm, found := findSingleFileMountByName(mounts, slug); found {
				return resolveSingleFileMountTarget(fm, fm.fileName, spec.prefix+"/"+fm.slug, spec.label)
			}
		}
		return resolvedSkillTarget{}, fmt.Errorf("mounted %s %q not found", spec.label, slug)
	}
	baseVirt := spec.prefix + "/" + m.slug
	if m.isFile {
		return resolveSingleFileMountTarget(m, subRel, baseVirt, spec.label)
	}
	return resolveDirMountTarget(m, subRel, baseVirt, spec)
}

func resolveSingleFileMountTarget(m mountedSkill, subRel, baseVirt, label string) (resolvedSkillTarget, error) {
	if subRel == "" {
		return resolvedSkillTarget{skill: m, absPath: m.root, virtPath: baseVirt, isDir: true}, nil
	}
	if subRel != m.fileName {
		return resolvedSkillTarget{}, fmt.Errorf("path %q not found in mounted %s %q", subRel, label, m.slug)
	}
	virtPath := baseVirt + "/" + m.fileName
	if isSecretFile(m.root) {
		return resolvedSkillTarget{}, fmt.Errorf("access to sensitive file %q is blocked", virtPath)
	}
	info, err := os.Stat(m.root)
	if err != nil {
		return resolvedSkillTarget{}, err
	}
	return resolvedSkillTarget{skill: m, absPath: m.root, virtPath: virtPath, isDir: false, info: info}, nil
}

func resolveDirMountTarget(m mountedSkill, subRel, baseVirt string, spec mountSpec) (resolvedSkillTarget, error) {
	if subRel == "" {
		info, err := os.Stat(m.root)
		if err != nil {
			return resolvedSkillTarget{}, err
		}
		return resolvedSkillTarget{skill: m, absPath: m.root, virtPath: baseVirt, isDir: true, info: info}, nil
	}
	if err := checkMountSubRelAccess(m.root, subRel, baseVirt+"/"+subRel, spec); err != nil {
		return resolvedSkillTarget{}, err
	}
	absPath, relInside, err := resolvePathWithinRoot(m.root, subRel, m.root)
	if err != nil {
		return resolvedSkillTarget{}, err
	}
	virtPath := joinMountVirtPath(baseVirt, relInside)
	if err := checkMountSubRelAccess(m.root, relInside, virtPath, spec); err != nil {
		return resolvedSkillTarget{}, err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return resolvedSkillTarget{}, err
	}
	if !info.IsDir() && isSecretFile(absPath) {
		return resolvedSkillTarget{}, fmt.Errorf("access to sensitive file %q is blocked", virtPath)
	}
	return resolvedSkillTarget{skill: m, absPath: absPath, virtPath: virtPath, isDir: info.IsDir(), info: info}, nil
}

func joinMountVirtPath(baseVirt, relInside string) string {
	if relInside == "" {
		return baseVirt
	}
	return baseVirt + "/" + relInside
}

func checkMountSubRelAccess(root, relSlash, virtPath string, spec mountSpec) error {
	if spec.excludeBundledSkill && isExcludedSkillInMount(root, relSlash) {
		return fmt.Errorf("access to excluded skill path %q is blocked", virtPath)
	}
	if hasSkippedDirSegment(relSlash) {
		return fmt.Errorf("access to restricted path %q is blocked", virtPath)
	}
	if isSecretFile(relSlash) {
		return fmt.Errorf("access to sensitive file %q is blocked", virtPath)
	}
	return nil
}

func walkMountedEntry(m mountedSkill, startAbs string, spec mountSpec, fn func(absPath, virtPath string) error) error {
	if m.isFile {
		return walkSingleFileMount(m, spec.prefix, fn)
	}
	if startAbs == "" {
		startAbs = m.root
	}
	return filepath.WalkDir(startAbs, func(p string, d fs.DirEntry, walkErr error) error {
		return visitMountedWalkEntry(m, p, d, walkErr, spec, fn)
	})
}

func walkSingleFileMount(m mountedSkill, prefix string, fn func(absPath, virtPath string) error) error {
	if isSecretFile(m.root) {
		return nil
	}
	st, err := os.Stat(m.root)
	if err != nil || !st.Mode().IsRegular() || !fileSizeAllowedForWalk(m.root, st.Size()) {
		return nil
	}
	return fn(m.root, prefix+"/"+m.slug+"/"+m.fileName)
}

func visitMountedWalkEntry(m mountedSkill, p string, d fs.DirEntry, walkErr error, spec mountSpec, fn func(absPath, virtPath string) error) error {
	if walkErr != nil || p == m.root {
		return nil
	}
	rel, err := filepath.Rel(m.root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	}
	relSlash := filepath.ToSlash(rel)
	if d.IsDir() {
		if shouldSkipMountDir(m.root, d.Name(), relSlash, spec) {
			return filepath.SkipDir
		}
		return nil
	}
	resolved, ok := resolveMountedRegularFile(m.root, p, d, relSlash, spec)
	if !ok {
		return nil
	}
	return fn(resolved, spec.prefix+"/"+m.slug+"/"+relSlash)
}

func shouldSkipMountDir(root, dirName, relSlash string, spec mountSpec) bool {
	if agentSkippedDirs[dirName] || hasSkippedDirSegment(relSlash) {
		return true
	}
	return spec.excludeBundledSkill && isExcludedSkillInMount(root, relSlash)
}

func resolveMountedRegularFile(root, p string, d fs.DirEntry, relSlash string, spec mountSpec) (string, bool) {
	if checkMountSubRelAccess(root, relSlash, relSlash, spec) != nil {
		return "", false
	}
	if d.Type()&os.ModeSymlink != 0 {
		return resolveMountedSymlinkFile(root, p, spec)
	}
	if !d.Type().IsRegular() {
		return "", false
	}
	info, err := d.Info()
	if err != nil || !fileSizeAllowedForWalk(p, info.Size()) || isSecretFile(p) {
		return "", false
	}
	return p, true
}

func resolveMountedSymlinkFile(root, p string, spec mountSpec) (string, bool) {
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", false
	}
	r = filepath.Clean(r)
	if !isWithinDir(root, r) {
		return "", false
	}
	targetRel, err := filepath.Rel(root, r)
	if err != nil {
		return "", false
	}
	if checkMountSubRelAccess(root, filepath.ToSlash(targetRel), r, spec) != nil || isSecretFile(r) {
		return "", false
	}
	st, err := os.Stat(r)
	if err != nil || !st.Mode().IsRegular() || !fileSizeAllowedForWalk(r, st.Size()) {
		return "", false
	}
	return r, true
}

func walkMountedGroup(mounts []mountedSkill, spec mountSpec, fn func(absPath, virtPath string) error) error {
	for _, m := range mounts {
		if err := walkMountedEntry(m, m.root, spec, fn); err != nil {
			return err
		}
	}
	return nil
}

func (s *repoSandbox) resolveAnyReadableFile(reqPath string) (absPath, displayPath string, info os.FileInfo, err error) {
	if mounts, spec, ok := s.mountGroupForPath(reqPath); ok {
		target, mErr := resolveMountedTarget(reqPath, mounts, spec)
		if mErr != nil {
			return "", "", nil, mErr
		}
		if target.isDir {
			return "", target.virtPath, nil, fmt.Errorf("%q is a directory", target.virtPath)
		}
		return target.absPath, target.virtPath, target.info, nil
	}
	abs, rel, st, repoErr := s.resolveReadablePath(reqPath)
	if repoErr != nil {
		return "", "", nil, repoErr
	}
	if st.IsDir() {
		return "", rel, nil, fmt.Errorf("%q is a directory", rel)
	}
	return abs, rel, st, nil
}

func (s *repoSandbox) mountGroupForPath(reqPath string) ([]mountedSkill, mountSpec, bool) {
	if isMountedSkillPath(reqPath) {
		return s.skills, skillsMountSpec, true
	}
	if isMountedDocPath(reqPath) {
		return s.docs, docsMountSpec, true
	}
	return nil, mountSpec{}, false
}

func (s *repoSandbox) toolReadPDF(args map[string]any) map[string]any {
	ui := s.activeUI()
	reqPath := strings.TrimSpace(argString(args, "path"))
	if reqPath == "" {
		ui.PrintLocalTool("read_pdf", "(path is required)", false)
		return map[string]any{"ok": false, "error": "path is required"}
	}
	absPath, displayPath, _, err := s.resolveAnyReadableFile(reqPath)
	if err != nil {
		ui.PrintLocalTool("read_pdf", fmt.Sprintf("%s (%s)", fallbackLabel(displayPath, reqPath), truncateRunes(err.Error(), 48)), false)
		return map[string]any{"ok": false, "error": err.Error()}
	}
	if !isPDFFile(absPath) {
		msg := fmt.Sprintf("%q is not a PDF file; use repo_read_file instead", displayPath)
		ui.PrintLocalTool("read_pdf", fmt.Sprintf("%s (not a PDF)", displayPath), false)
		return map[string]any{"ok": false, "error": msg}
	}

	startPage := argIntClamped(args, "start_page", 1, 1, 1<<30)
	endPage := argIntClamped(args, "end_page", startPage+defaultPDFReadPages-1, startPage, startPage+maxPDFReadPages-1)

	res, err := readPDFPages(absPath, startPage, endPage, maxPDFReadPages, maxReadBytes)
	if err != nil {
		ui.PrintLocalTool("read_pdf", fmt.Sprintf("%s (%s)", displayPath, truncateRunes(err.Error(), 48)), false)
		return map[string]any{"ok": false, "error": err.Error()}
	}

	ui.PrintLocalTool("read_pdf", fmt.Sprintf("%s p.%d-%d/%d", displayPath, res.StartPage, res.EndPage, res.TotalPages), true)
	return formatPDFReadResponse(displayPath, res)
}

func formatPDFReadResponse(displayPath string, res pdfReadResult) map[string]any {
	out := map[string]any{
		"ok":          true,
		"path":        displayPath,
		"total_pages": res.TotalPages,
		"start_page":  res.StartPage,
		"end_page":    res.EndPage,
		"content":     res.Content,
		"truncated":   res.Truncated,
	}
	if len(res.Warnings) > 0 {
		out["warnings"] = res.Warnings
	}
	return out
}

func fallbackLabel(primary, fallback string) string {
	if primary != "" {
		return primary
	}
	return fallback
}
