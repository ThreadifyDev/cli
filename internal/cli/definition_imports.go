package cli

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type importPolicy struct {
	blocked []string
	message func(string) string
}

// Check esbuild's input records, including transitive and unused imports.
// Explicit import type and export type declarations are erased by esbuild.
func (p importPolicy) checkMetafile(data string) error {
	var meta struct {
		Inputs map[string]struct {
			Imports []struct {
				Path     string `json:"path"`
				External bool   `json:"external"`
			} `json:"imports"`
		} `json:"inputs"`
	}
	if err := json.Unmarshal([]byte(data), &meta); err != nil {
		return fmt.Errorf("read esbuild import metadata: %w", err)
	}
	for _, file := range slices.Sorted(maps.Keys(meta.Inputs)) {
		for _, dep := range meta.Inputs[file].Imports {
			if !dep.External {
				continue
			}
			rest, ok := strings.CutPrefix(dep.Path, "@threadify/")
			pkg, _, _ := strings.Cut(rest, "/")
			if ok && slices.Contains(p.blocked, pkg) {
				return fmt.Errorf("%s: %s", file, p.message(dep.Path))
			}
		}
	}
	return nil
}
