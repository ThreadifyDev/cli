package cli

import (
	"fmt"
	"os"
	"strings"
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
	Warnings []string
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
	compiled, err := bundleDefinition(source, filePath, "rules", importPolicy{})
	if err != nil {
		return compiledRulebook{}, err
	}
	meta := ruleMetadata(source, compiled)
	return compiledRulebook{
		File:     filePath,
		Name:     meta.name,
		Source:   source,
		Compiled: compiled,
		Rules:    meta.rules,
		Imports:  meta.imports,
		Warnings: meta.warnings,
	}, nil
}
