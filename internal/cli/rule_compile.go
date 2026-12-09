package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	esbuild "github.com/evanw/esbuild/pkg/api"
)

type rulebookImportSpec struct {
	Name    string `json:"name"`
	Version *int   `json:"version,omitempty"`
}

type compiledRulebook struct {
	File     string
	Name     string
	Source   string
	Compiled string
	Rules    []string
	Imports  []rulebookImportSpec
}

// compileRulebookFile reads and compiles a TypeScript .rulebook.ts file into
// CommonJS JavaScript in-process using embedded esbuild (no Node.js required).
func compileRulebookFile(filePath string) (compiledRulebook, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return compiledRulebook{}, fmt.Errorf("read rulebook %q: %w", filePath, err)
	}
	if len(data) > 4<<20 {
		return compiledRulebook{}, fmt.Errorf("rulebook %q exceeds 4 MiB", filePath)
	}
	return compileRulebookSource(string(data), filePath)
}

func compileRulebookSource(source, filePath string) (compiledRulebook, error) {
	if strings.TrimSpace(source) == "" {
		return compiledRulebook{}, fmt.Errorf("rulebook %q is empty", filePath)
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
		External: []string{"@threadify/rules"},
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
		return compiledRulebook{}, fmt.Errorf("couldn't compile %s\n%s", relPath(filePath), strings.Join(msgs, "\n"))
	}
	if len(res.OutputFiles) == 0 {
		return compiledRulebook{}, fmt.Errorf("compile %s: esbuild produced no output", filePath)
	}
	compiled := string(res.OutputFiles[0].Contents)
	name := extractRulebookName(source, compiled)
	rules := extractRuleNames(compiled)
	imports := extractRulebookImports(compiled)
	return compiledRulebook{
		File:     filePath,
		Name:     name,
		Source:   source,
		Compiled: compiled,
		Rules:    rules,
		Imports:  imports,
	}, nil
}

var (
	reRulebookName  = regexp.MustCompile(`rulebook\s*\)?\s*\(\s*["']([^"']+)["']`)
	reBuildRuleName = regexp.MustCompile(`buildRule\s*\)?\s*\(\s*["']([^"']+)["']`)
	reImportsBlock  = regexp.MustCompile(`(?s)imports\s*:\s*\[([^\]]*)\]`)
	reImportStr     = regexp.MustCompile(`["']([^"']+)["']`)
	reImportObj     = regexp.MustCompile(`(?s)\{\s*name\s*:\s*["']([^"']+)["'](?:\s*,\s*version\s*:\s*([0-9]+))?\s*,?\s*\}`)
)

func extractRulebookName(source, compiled string) string {
	if m := reRulebookName.FindStringSubmatch(compiled); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	if m := reRulebookName.FindStringSubmatch(source); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func extractRuleNames(code string) []string {
	matches := reBuildRuleName.FindAllStringSubmatch(code, -1)
	seen := map[string]bool{}
	var out []string
	for _, m := range matches {
		if len(m) == 2 && !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

func extractRulebookImports(code string) []rulebookImportSpec {
	block := reImportsBlock.FindStringSubmatch(code)
	if len(block) < 2 {
		return nil
	}
	body := block[1]
	seen := map[string]bool{}
	var out []rulebookImportSpec

	// First match object entries { name: "...", version: N } and strip them before matching bare strings.
	for _, m := range reImportObj.FindAllStringSubmatch(body, -1) {
		name := strings.TrimSpace(m[1])
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		spec := rulebookImportSpec{Name: name}
		if len(m) > 2 && m[2] != "" {
			if v, err := strconv.Atoi(m[2]); err == nil && v > 0 {
				spec.Version = &v
			}
		}
		out = append(out, spec)
	}
	cleaned := reImportObj.ReplaceAllString(body, "")
	for _, m := range reImportStr.FindAllStringSubmatch(cleaned, -1) {
		raw := strings.TrimSpace(m[1])
		if raw == "" {
			continue
		}
		name := raw
		var ver *int
		if idx := strings.Index(raw, "@"); idx >= 0 {
			name = strings.TrimSpace(raw[:idx])
			if v, err := strconv.Atoi(strings.TrimSpace(raw[idx+1:])); err == nil && v > 0 {
				ver = &v
			}
		}
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, rulebookImportSpec{Name: name, Version: ver})
	}
	return out
}
