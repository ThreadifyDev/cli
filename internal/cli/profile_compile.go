package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	esbuild "github.com/evanw/esbuild/pkg/api"
)

type compiledProfile struct {
	File       string
	Slug       string
	Source     string
	Compiled   string
	Refs       []string
	MetricKeys []string
}

// compileProfileFile reads and compiles a TypeScript .profile.ts file into
// CommonJS JavaScript in-process using embedded esbuild (no Node.js required).
func compileProfileFile(filePath string) (compiledProfile, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return compiledProfile{}, fmt.Errorf("read profile %q: %w", filePath, err)
	}
	if len(data) > 4<<20 {
		return compiledProfile{}, fmt.Errorf("profile %q exceeds 4 MiB", filePath)
	}
	return compileProfileSource(string(data), filePath)
}

func compileProfileSource(source, filePath string) (compiledProfile, error) {
	if strings.TrimSpace(source) == "" {
		return compiledProfile{}, fmt.Errorf("profile %q is empty", filePath)
	}
	if forbidden := detectForbiddenProfileImport(source); forbidden != "" {
		return compiledProfile{}, forbiddenProfileImportError(filePath, forbidden)
	}
	resolveDir := ""
	sourceFile := filePath
	if filePath != "" && filePath != "-" {
		abs, err := filepath.Abs(filePath)
		if err == nil {
			resolveDir = filepath.Dir(abs)
			sourceFile = abs
		}
	}
	res := esbuild.Build(esbuild.BuildOptions{
		Stdin: &esbuild.StdinOptions{
			Contents:   source,
			ResolveDir: resolveDir,
			Sourcefile: sourceFile,
			Loader:     esbuild.LoaderTS,
		},
		Bundle:   true,
		Write:    false,
		Format:   esbuild.FormatCommonJS,
		Target:   esbuild.ES2020,
		Platform: esbuild.PlatformNeutral,
		External: []string{"@threadify/profiles"},
		Plugins: []esbuild.Plugin{
			{
				Name: "forbid-other-threadify-packages",
				Setup: func(build esbuild.PluginBuild) {
					build.OnResolve(esbuild.OnResolveOptions{Filter: `^@threadify/(sdk|rules)(/.*)?$`}, func(args esbuild.OnResolveArgs) (esbuild.OnResolveResult, error) {
						return esbuild.OnResolveResult{
							Errors: []esbuild.Message{{
								Text: forbiddenProfileImportMessage(args.Path),
							}},
						}, nil
					})
				},
			},
		},
	})
	if len(res.Errors) > 0 {
		var msgs []string
		for _, e := range res.Errors {
			if e.Location != nil {
				msgs = append(msgs, fmt.Sprintf("  line %d, column %d: %s", e.Location.Line, e.Location.Column, e.Text))
			} else {
				msgs = append(msgs, e.Text)
			}
		}
		return compiledProfile{}, fmt.Errorf("couldn't compile %s\n%s", relPath(filePath), strings.Join(msgs, "\n"))
	}
	if len(res.OutputFiles) == 0 {
		return compiledProfile{}, fmt.Errorf("compile %s: esbuild produced no output", filePath)
	}
	compiled := string(res.OutputFiles[0].Contents)
	slug := extractProfileSlug(source, compiled)
	refs := extractProfileRefs(compiled)
	if len(refs) == 0 {
		refs = extractProfileRefs(source)
	}
	metricKeys := extractProfileMetricKeys(compiled)
	if len(metricKeys) == 0 {
		metricKeys = extractProfileMetricKeys(source)
	}
	return compiledProfile{
		File:       filePath,
		Slug:       slug,
		Source:     source,
		Compiled:   compiled,
		Refs:       refs,
		MetricKeys: metricKeys,
	}, nil
}

func forbiddenProfileImportMessage(pkg string) string {
	return fmt.Sprintf(`profile definitions cannot import %q; use "@threadify/profiles" instead (keep @threadify/sdk for runtime capture and @threadify/rules for rulebooks)`, pkg)
}

func forbiddenProfileImportError(filePath, pkg string) error {
	return fmt.Errorf("compile %s: %s", filePath, forbiddenProfileImportMessage(pkg))
}

var (
	reForbiddenImportFrom    = regexp.MustCompile(`(?:^|[\s;}])from\s*["'](@threadify/(?:sdk|rules)(?:/[^"']*)?)["']`)
	reForbiddenBareImport    = regexp.MustCompile(`(?:^|[\s;])import\s*["'](@threadify/(?:sdk|rules)(?:/[^"']*)?)["']`)
	reForbiddenRequireImport = regexp.MustCompile(`require\s*\(\s*["'](@threadify/(?:sdk|rules)(?:/[^"']*)?)["']\s*\)`)
)

// detectForbiddenProfileImport scans non-comment TypeScript/JS source for imports
// of @threadify/sdk or @threadify/rules, including type-only or unused imports
// that esbuild's TypeScript loader would otherwise elide before OnResolve runs.
func detectForbiddenProfileImport(source string) string {
	stripped := stripJSComments(source)
	for _, re := range []*regexp.Regexp{reForbiddenImportFrom, reForbiddenBareImport, reForbiddenRequireImport} {
		if m := re.FindStringSubmatch(stripped); len(m) == 2 {
			return m[1]
		}
	}
	return ""
}

// stripJSComments removes // line comments and /* ... */ block comments while
// preserving string literals so URLs or examples inside strings stay intact.
func stripJSComments(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	n := len(src)
	for i := 0; i < n; {
		c := src[i]
		if c == '"' || c == '\'' || c == '`' {
			quote := c
			b.WriteByte(c)
			i++
			for i < n {
				ch := src[i]
				b.WriteByte(ch)
				i++
				if ch == '\\' && i < n {
					b.WriteByte(src[i])
					i++
					continue
				}
				if ch == quote {
					break
				}
			}
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			}
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

var (
	reProfileSlug  = regexp.MustCompile(`(?:^|[^\w$])profile\s*\)?\s*\(\s*["']([^"']+)["']`)
	reProfileRefs  = regexp.MustCompile(`(?s)(?:^|[^\w$])refs\s*:\s*\[([^\]]*)\]`)
	reQuotedString = regexp.MustCompile(`["']([^"']+)["']`)
	reMetricsStart = regexp.MustCompile(`(?:^|[^\w$])metrics\s*:\s*\{`)
	reOverviewKey  = regexp.MustCompile(`(?:^|[^\w$])overview\s*:`)
)

func extractProfileSlug(source, compiled string) string {
	if m := reProfileSlug.FindStringSubmatch(compiled); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	if m := reProfileSlug.FindStringSubmatch(stripJSComments(source)); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func extractProfileRefs(code string) []string {
	stripped := stripJSComments(code)
	block := reProfileRefs.FindStringSubmatch(stripped)
	if len(block) < 2 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range reQuotedString.FindAllStringSubmatch(block[1], -1) {
		val := strings.TrimSpace(m[1])
		if val != "" && !seen[val] {
			seen[val] = true
			out = append(out, val)
		}
	}
	return out
}

func extractProfileMetricKeys(code string) []string {
	order, _ := extractProfileMetricsMap(code)
	return order
}

// extractProfileMetricsMap parses top-level property keys and their normalized
// value text inside the profile's `metrics: { ... }` object literal.
func extractProfileMetricsMap(code string) ([]string, map[string]string) {
	stripped := stripJSComments(code)
	loc := reMetricsStart.FindStringIndex(stripped)
	if loc == nil {
		return nil, nil
	}
	openIdx := strings.LastIndexByte(stripped[loc[0]:loc[1]], '{') + loc[0]
	closeIdx := findMatchingDelimiter(stripped, openIdx, '{', '}')
	if closeIdx <= openIdx {
		return nil, nil
	}
	body := stripped[openIdx+1 : closeIdx]
	return parseObjectLiteralProperties(body)
}

// extractProfileOverviewSection returns the normalized value expression of
// `overview: ...` inside a profile definition, or "" if no overview is declared.
func extractProfileOverviewSection(code string) string {
	stripped := stripJSComments(code)
	loc := reOverviewKey.FindStringIndex(stripped)
	if loc == nil {
		return ""
	}
	i := skipWS(stripped, loc[1])
	if i >= len(stripped) {
		return ""
	}
	start := i
	depth := 0
	for i < len(stripped) {
		c := stripped[i]
		if c == '"' || c == '\'' || c == '`' {
			i = skipJSString(stripped, i)
			continue
		}
		switch c {
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			if depth == 0 {
				return normalizeCompact(stripped[start:i])
			}
			depth--
		case ',':
			if depth == 0 {
				return normalizeCompact(stripped[start:i])
			}
		}
		i++
	}
	return normalizeCompact(stripped[start:])
}

func parseObjectLiteralProperties(body string) ([]string, map[string]string) {
	var keys []string
	values := map[string]string{}
	seen := map[string]bool{}
	n := len(body)
	i := 0
	for i < n {
		i = skipWSAndCommas(body, i)
		if i >= n {
			break
		}
		var key string
		if body[i] == '"' || body[i] == '\'' {
			end := skipJSString(body, i)
			if end-i >= 2 {
				key = body[i+1 : end-1]
			}
			i = end
		} else if isJSIdentStart(body[i]) {
			start := i
			for i < n && isJSIdentPart(body[i]) {
				i++
			}
			key = body[start:i]
		} else {
			// Skip unexpected token (e.g., spread) until next top-level comma.
			i = skipToTopLevelComma(body, i)
			continue
		}
		i = skipWS(body, i)
		if i >= n || body[i] != ':' {
			// Shorthand property `foo,`
			if key != "" && !seen[key] {
				seen[key] = true
				keys = append(keys, key)
				values[key] = key
			}
			i = skipToTopLevelComma(body, i)
			continue
		}
		i++ // skip ':'
		valStart := skipWS(body, i)
		valEnd := skipToTopLevelComma(body, valStart)
		if key != "" && !seen[key] {
			seen[key] = true
			keys = append(keys, key)
			values[key] = normalizeCompact(body[valStart:valEnd])
		}
		i = valEnd
	}
	return keys, values
}

func findMatchingDelimiter(s string, openIdx int, openChar, closeChar byte) int {
	depth := 0
	for i := openIdx; i < len(s); i++ {
		c := s[i]
		if c == '"' || c == '\'' || c == '`' {
			i = skipJSString(s, i) - 1
			continue
		}
		if c == openChar {
			depth++
		} else if c == closeChar {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func skipToTopLevelComma(s string, start int) int {
	depth := 0
	for i := start; i < len(s); i++ {
		c := s[i]
		if c == '"' || c == '\'' || c == '`' {
			i = skipJSString(s, i) - 1
			continue
		}
		switch c {
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				return i
			}
		}
	}
	return len(s)
}

func skipJSString(s string, start int) int {
	quote := s[start]
	i := start + 1
	for i < len(s) {
		ch := s[i]
		i++
		if ch == '\\' && i < len(s) {
			i++
			continue
		}
		if ch == quote {
			return i
		}
	}
	return len(s)
}

func skipWS(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	return i
}

func skipWSAndCommas(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r' || s[i] == ',') {
		i++
	}
	return i
}

func isJSIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == '$'
}

func isJSIdentPart(b byte) bool {
	return isJSIdentStart(b) || (b >= '0' && b <= '9')
}

func normalizeCompact(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
