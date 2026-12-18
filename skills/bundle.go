// Package skillbundle exposes the portable Threadify Agent Skills embedded
// in every threadify-cli binary (synced from ThreadifyEngine/threadify-go/skills).
package skillbundle

import (
	"embed"
	"io/fs"
	"sort"
	"strings"
)

// Files contains the complete set of canonical Threadify Agent Skill directories.
//
//go:embed */SKILL.md */references/*.md */references/*.d.ts */references/*.pyi */references/*.txt
var Files embed.FS

// SkillNames returns the sorted list of bundled skill directory names.
func SkillNames() []string {
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") && !strings.HasPrefix(entry.Name(), "_") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names
}
