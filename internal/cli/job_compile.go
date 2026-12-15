package cli

import (
	"fmt"
	"os"
	"strings"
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
	compiled, err := bundleDefinition(source, filePath, "jobs", importPolicy{
		blocked: []string{"sdk", "rules", "profiles", "webhooks"},
		message: forbiddenJobImportMessage,
	})
	if err != nil {
		return compiledJob{}, err
	}
	d := parseDefinition(source, compiled, "job")
	name, steps := d.name, d.callbackNames(d.field(d.options, "run"), "step")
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
