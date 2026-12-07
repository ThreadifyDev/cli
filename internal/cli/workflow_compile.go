package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	esbuild "github.com/evanw/esbuild/pkg/api"
)

type compiledWorkflow struct {
	File          string
	Name          string
	Source        string
	Compiled      string
	DeclaredSteps []string
}

// compileWorkflowFile reads and compiles a TypeScript .workflow.ts file into
// CommonJS JavaScript in-process using embedded esbuild (no Node.js required).
func compileWorkflowFile(filePath string) (compiledWorkflow, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return compiledWorkflow{}, fmt.Errorf("read workflow %q: %w", filePath, err)
	}
	if len(data) > 4<<20 {
		return compiledWorkflow{}, fmt.Errorf("workflow %q exceeds 4 MiB", filePath)
	}
	return compileWorkflowSource(string(data), filePath)
}

func compileWorkflowSource(source, filePath string) (compiledWorkflow, error) {
	if strings.TrimSpace(source) == "" {
		return compiledWorkflow{}, fmt.Errorf("workflow %q is empty", filePath)
	}
	if forbidden := detectForbiddenWorkflowImport(source); forbidden != "" {
		return compiledWorkflow{}, forbiddenWorkflowImportError(filePath, forbidden)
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
		External: []string{"@threadify/workflows"},
		Plugins: []esbuild.Plugin{
			{
				Name: "forbid-other-threadify-packages",
				Setup: func(build esbuild.PluginBuild) {
					build.OnResolve(esbuild.OnResolveOptions{Filter: `^@threadify/(sdk|rules|profiles|webhooks)(/.*)?$`}, func(args esbuild.OnResolveArgs) (esbuild.OnResolveResult, error) {
						return esbuild.OnResolveResult{
							Errors: []esbuild.Message{{
								Text: forbiddenWorkflowImportMessage(args.Path),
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
				msgs = append(msgs, fmt.Sprintf("%s:%d:%d: %s", e.Location.File, e.Location.Line, e.Location.Column, e.Text))
			} else {
				msgs = append(msgs, e.Text)
			}
		}
		return compiledWorkflow{}, fmt.Errorf("compile %s:\n%s", filePath, strings.Join(msgs, "\n"))
	}
	if len(res.OutputFiles) == 0 {
		return compiledWorkflow{}, fmt.Errorf("compile %s: esbuild produced no output", filePath)
	}
	compiled := string(res.OutputFiles[0].Contents)
	name := extractWorkflowName(source, compiled)
	steps := extractWorkflowDeclaredSteps(compiled)
	if len(steps) == 0 {
		steps = extractWorkflowDeclaredSteps(source)
	}
	return compiledWorkflow{
		File:          filePath,
		Name:          name,
		Source:        source,
		Compiled:      compiled,
		DeclaredSteps: steps,
	}, nil
}

func forbiddenWorkflowImportMessage(pkg string) string {
	return fmt.Sprintf(`workflows cannot import %q; use "@threadify/workflows" instead (keep @threadify/sdk for apps, @threadify/rules for rulebooks, and @threadify/profiles for entity profiles)`, pkg)
}

func forbiddenWorkflowImportError(filePath, pkg string) error {
	return fmt.Errorf("compile %s: %s", filePath, forbiddenWorkflowImportMessage(pkg))
}

var (
	reWfForbiddenImportFrom    = regexp.MustCompile(`(?:^|[\s;}])from\s*["'](@threadify/(?:sdk|rules|profiles|webhooks)(?:/[^"']*)?)["']`)
	reWfForbiddenBareImport    = regexp.MustCompile(`(?:^|[\s;])import\s*["'](@threadify/(?:sdk|rules|profiles|webhooks)(?:/[^"']*)?)["']`)
	reWfForbiddenRequireImport = regexp.MustCompile(`require\s*\(\s*["'](@threadify/(?:sdk|rules|profiles|webhooks)(?:/[^"']*)?)["']\s*\)`)
)

func detectForbiddenWorkflowImport(source string) string {
	stripped := stripJSComments(source)
	for _, re := range []*regexp.Regexp{reWfForbiddenImportFrom, reWfForbiddenBareImport, reWfForbiddenRequireImport} {
		if m := re.FindStringSubmatch(stripped); len(m) == 2 {
			return m[1]
		}
	}
	return ""
}

var (
	reWorkflowName = regexp.MustCompile(`(?:^|[^\w$])workflow\s*\)?\s*\(\s*["']([^"']+)["']`)
	reWorkflowStep = regexp.MustCompile(`\.step\s*(?:<[^>{}()]*>)?\s*\(\s*["']([^"']+)["']`)
)

func extractWorkflowName(source, compiled string) string {
	if m := reWorkflowName.FindStringSubmatch(compiled); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	if m := reWorkflowName.FindStringSubmatch(stripJSComments(source)); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func extractWorkflowDeclaredSteps(code string) []string {
	stripped := stripJSComments(code)
	matches := reWorkflowStep.FindAllStringSubmatch(stripped, -1)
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
