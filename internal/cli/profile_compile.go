package cli

import (
	"fmt"
	"os"
	"strings"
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
	compiled, err := bundleDefinition(source, filePath, "profiles", importPolicy{
		blocked: []string{"sdk", "rules"},
		message: forbiddenProfileImportMessage,
	})
	if err != nil {
		return compiledProfile{}, err
	}
	meta := profileMetadata(source, compiled)
	return compiledProfile{
		File:       filePath,
		Slug:       meta.slug,
		Source:     source,
		Compiled:   compiled,
		Refs:       meta.refs,
		MetricKeys: meta.keys,
	}, nil
}

func forbiddenProfileImportMessage(pkg string) string {
	return fmt.Sprintf(`profile definitions cannot import %q; use "@threadify/profiles" instead (keep @threadify/sdk for runtime capture and @threadify/rules for rulebooks)`, pkg)
}
