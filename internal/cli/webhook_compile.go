package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	esbuild "github.com/evanw/esbuild/pkg/api"
)

type compiledWebhook struct {
	File     string
	Name     string
	Source   string
	Compiled string
}

// compileWebhookFile reads and compiles a TypeScript `.webhook.ts` file into
// CommonJS JavaScript in-process using embedded esbuild (no Node.js required).
func compileWebhookFile(filePath string) (compiledWebhook, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return compiledWebhook{}, fmt.Errorf("read webhook %q: %w", filePath, err)
	}
	if len(data) > 4<<20 {
		return compiledWebhook{}, fmt.Errorf("webhook %q exceeds 4 MiB", filePath)
	}
	return compileWebhookSource(string(data), filePath)
}

func compileWebhookSource(source, filePath string) (compiledWebhook, error) {
	if strings.TrimSpace(source) == "" {
		return compiledWebhook{}, fmt.Errorf("webhook %q is empty", filePath)
	}
	if forbidden := detectForbiddenWebhookImport(source); forbidden != "" {
		return compiledWebhook{}, forbiddenWebhookImportError(filePath, forbidden)
	}
	resolveDir := ""
	sourceFile := filePath
	if filePath != "" && filePath != "-" {
		if abs, err := filepath.Abs(filePath); err == nil {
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
		External: []string{"@threadify/webhooks"},
		Plugins: []esbuild.Plugin{
			{
				Name: "forbid-other-threadify-packages",
				Setup: func(build esbuild.PluginBuild) {
					build.OnResolve(esbuild.OnResolveOptions{Filter: `^@threadify/(sdk|rules|profiles|workflows)(/.*)?$`}, func(args esbuild.OnResolveArgs) (esbuild.OnResolveResult, error) {
						return esbuild.OnResolveResult{
							Errors: []esbuild.Message{{
								Text: forbiddenWebhookImportMessage(args.Path),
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
		return compiledWebhook{}, fmt.Errorf("compile %s:\n%s", filePath, strings.Join(msgs, "\n"))
	}
	if len(res.OutputFiles) == 0 {
		return compiledWebhook{}, fmt.Errorf("compile %s: esbuild produced no output", filePath)
	}
	compiled := string(res.OutputFiles[0].Contents)
	name := extractWebhookName(source, compiled)
	return compiledWebhook{
		File:     filePath,
		Name:     name,
		Source:   source,
		Compiled: compiled,
	}, nil
}

func forbiddenWebhookImportMessage(pkg string) string {
	return fmt.Sprintf(`webhooks cannot import %q; use "@threadify/webhooks" instead`, pkg)
}

func forbiddenWebhookImportError(filePath, pkg string) error {
	return fmt.Errorf("compile %s: %s", filePath, forbiddenWebhookImportMessage(pkg))
}

var (
	reWhForbiddenImportFrom    = regexp.MustCompile(`(?:^|[\s;}])from\s*["'](@threadify/(?:sdk|rules|profiles|workflows)(?:/[^"']*)?)["']`)
	reWhForbiddenBareImport    = regexp.MustCompile(`(?:^|[\s;])import\s*["'](@threadify/(?:sdk|rules|profiles|workflows)(?:/[^"']*)?)["']`)
	reWhForbiddenRequireImport = regexp.MustCompile(`require\s*\(\s*["'](@threadify/(?:sdk|rules|profiles|workflows)(?:/[^"']*)?)["']\s*\)`)
	reWebhookName              = regexp.MustCompile(`(?:^|[^\w$])webhook\s*\)?\s*\(\s*["']([^"']+)["']`)
)

func detectForbiddenWebhookImport(source string) string {
	stripped := stripJSComments(source)
	for _, re := range []*regexp.Regexp{reWhForbiddenImportFrom, reWhForbiddenBareImport, reWhForbiddenRequireImport} {
		if m := re.FindStringSubmatch(stripped); len(m) == 2 {
			return m[1]
		}
	}
	return ""
}

func extractWebhookName(source, compiled string) string {
	if m := reWebhookName.FindStringSubmatch(compiled); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	if m := reWebhookName.FindStringSubmatch(stripJSComments(source)); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}
