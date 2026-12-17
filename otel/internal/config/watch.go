package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Fingerprint returns a lightweight metadata signature (paths, sizes, modtimes)
// for the configured TOML file/directory and any included files. Used to detect
// config edits, additions, or removals without external filesystem watcher deps.
func Fingerprint(cfgPath string, includes []string) string {
	paths := watchedPaths(cfgPath, includes)
	sort.Strings(paths)
	var b strings.Builder
	prev := ""
	for _, p := range paths {
		if p == prev {
			continue
		}
		prev = p
		writeStatEntry(&b, p)
	}
	return b.String()
}

func watchedPaths(cfgPath string, includes []string) []string {
	p := strings.TrimSpace(cfgPath)
	if p == "" {
		return defaultWatchedPaths(includes)
	}
	info, err := os.Stat(p)
	if err != nil {
		return []string{canonicalPath(p)}
	}
	if info.IsDir() {
		files, _ := listTOMLFiles(p)
		return canonicalizePaths(files)
	}
	out := []string{canonicalPath(p)}
	return append(out, expandIncludesBestEffort(filepath.Dir(p), includes)...)
}

func defaultWatchedPaths(includes []string) []string {
	out := []string{canonicalPath(DefaultConfigFile)}
	if files, err := listTOMLFiles(DefaultConfigDir); err == nil {
		out = append(out, canonicalizePaths(files)...)
	}
	return append(out, expandIncludesBestEffort(".", includes)...)
}

func expandIncludesBestEffort(baseDir string, patterns []string) []string {
	var out []string
	for _, raw := range patterns {
		files, err := expandIncludePattern(baseDir, raw)
		if err == nil {
			out = append(out, canonicalizePaths(files)...)
		}
	}
	return out
}

func canonicalizePaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, canonicalPath(p))
	}
	return out
}

func writeStatEntry(b *strings.Builder, p string) {
	info, err := os.Stat(p)
	if err != nil {
		b.WriteString(p)
		b.WriteString("=<missing>\n")
		return
	}
	_, _ = fmt.Fprintf(b, "%s=%d:%d\n", p, info.Size(), info.ModTime().UnixNano())
}
