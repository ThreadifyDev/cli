package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	esbuild "github.com/evanw/esbuild/pkg/api"
)

type compiledJob struct {
	File          string
	Name          string
	Source        string
	Compiled      string
	DeclaredSteps []string
}

// compileJobFile reads and compiles a TypeScript .job.ts file into
// CommonJS JavaScript in-process using embedded esbuild (no Node.js required).
func compileJobFile(filePath string) (compiledJob, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return compiledJob{}, fmt.Errorf("read job %q: %w", filePath, err)
	}
	if len(data) > 4<<20 {
		return compiledJob{}, fmt.Errorf("job %q exceeds 4 MiB", filePath)
	}
	return compileJobSource(string(data), filePath)
}

func compileJobSource(source, filePath string) (compiledJob, error) {
	if strings.TrimSpace(source) == "" {
		return compiledJob{}, fmt.Errorf("job %q is empty", filePath)
	}
	if forbidden := detectForbiddenJobImport(source); forbidden != "" {
		return compiledJob{}, forbiddenJobImportError(filePath, forbidden)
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
		External: []string{"@threadify/jobs"},
		Plugins: []esbuild.Plugin{
			{
				Name: "forbid-other-threadify-packages",
				Setup: func(build esbuild.PluginBuild) {
					build.OnResolve(esbuild.OnResolveOptions{Filter: `^@threadify/(sdk|rules|profiles|webhooks)(/.*)?$`}, func(args esbuild.OnResolveArgs) (esbuild.OnResolveResult, error) {
						return esbuild.OnResolveResult{
							Errors: []esbuild.Message{{
								Text: forbiddenJobImportMessage(args.Path),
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
		return compiledJob{}, fmt.Errorf("couldn't compile %s\n%s", relPath(filePath), strings.Join(msgs, "\n"))
	}
	if len(res.OutputFiles) == 0 {
		return compiledJob{}, fmt.Errorf("compile %s: esbuild produced no output", filePath)
	}
	compiled := string(res.OutputFiles[0].Contents)
	name := extractJobName(source, compiled)
	steps := extractJobDeclaredSteps(compiled)
	if len(steps) == 0 {
		steps = extractJobDeclaredSteps(source)
	}
	return compiledJob{
		File:          filePath,
		Name:          name,
		Source:        source,
		Compiled:      compiled,
		DeclaredSteps: steps,
	}, nil
}

func forbiddenJobImportMessage(pkg string) string {
	return fmt.Sprintf(`jobs cannot import %q; use "@threadify/jobs" instead (keep @threadify/sdk for apps, @threadify/rules for rulebooks, and @threadify/profiles for entity profiles)`, pkg)
}

func forbiddenJobImportError(filePath, pkg string) error {
	return fmt.Errorf("compile %s: %s", filePath, forbiddenJobImportMessage(pkg))
}

var (
	reWfForbiddenImportFrom    = regexp.MustCompile(`(?:^|[\s;}])from\s*["'](@threadify/(?:sdk|rules|profiles|webhooks)(?:/[^"']*)?)["']`)
	reWfForbiddenBareImport    = regexp.MustCompile(`(?:^|[\s;])import\s*["'](@threadify/(?:sdk|rules|profiles|webhooks)(?:/[^"']*)?)["']`)
	reWfForbiddenRequireImport = regexp.MustCompile(`require\s*\(\s*["'](@threadify/(?:sdk|rules|profiles|webhooks)(?:/[^"']*)?)["']\s*\)`)
)

func detectForbiddenJobImport(source string) string {
	stripped := stripJSComments(source)
	for _, re := range []*regexp.Regexp{reWfForbiddenImportFrom, reWfForbiddenBareImport, reWfForbiddenRequireImport} {
		if m := re.FindStringSubmatch(stripped); len(m) == 2 {
			return m[1]
		}
	}
	return ""
}

var (
	reJobName = regexp.MustCompile(`(?:^|[^\w$])job\s*\)?\s*\(\s*["']([^"']+)["']`)
	reJobStep = regexp.MustCompile(`\.step\s*(?:<[^>{}()]*>)?\s*\(\s*["']([^"']+)["']`)
)

func extractJobName(source, compiled string) string {
	if m := reJobName.FindStringSubmatch(compiled); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	if m := reJobName.FindStringSubmatch(stripJSComments(source)); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func extractJobDeclaredSteps(code string) []string {
	stripped := stripJSComments(code)
	matches := reJobStep.FindAllStringSubmatch(stripped, -1)
	seen := map[string]bool{}
	var out []string
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		name := strings.TrimSpace(m[1])
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}
