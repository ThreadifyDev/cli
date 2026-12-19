package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// profileInit creates a local starter <slug>.profile.ts without requiring an
// Engine login and never overwrites an existing file.
func profileInit(slug, dir string, jsonOut bool, out io.Writer) error {
	if !scaffoldName.MatchString(slug) {
		return fmt.Errorf("use a profile slug starting with a letter or number and containing only letters, numbers, underscores or hyphens")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	target := filepath.Join(dir, slug+".profile.ts")
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if os.IsExist(err) {
		return fmt.Errorf("%s already exists; choose another slug or edit the existing file", target)
	}
	if err != nil {
		return err
	}
	displayName := titleFromSlug(slug)
	defaultRef := defaultRefFromSlug(slug)
	source := fmt.Sprintf(`import { profile, section, query, agg, col, view } from "@threadify/profiles";

const totalThreads = query
  .threads()
  .select({ value: agg.count() });

export default profile(%q, {
  name: %q,
  description: "%s entity profile",
  refs: [%q],
  sections: {
    summary: section({
      label: "Summary",
      fields: {
        total_threads: {
          label: "Total threads",
          query: totalThreads,
        },
      },
    }),
  },
  overview: view({
    title: "%s Overview",
    range: "30d",
    columns: 2,
    blocks: [
      { field: "total_threads", display: "stat" },
      { source: "details", title: "Profile details" },
    ],
  }),
});
`, slug, displayName, displayName, defaultRef, displayName)

	_, writeErr := io.WriteString(file, source)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"slug": slug, "file": target, "created": true})
	}
	fmt.Fprintf(out, "Created %s\n", relPath(target))
	nextStep(out, "edit its refs and metrics, then backtest it against real threads", "threadify profile test "+shellArg(relPath(target)))
	return nil
}

func titleFromSlug(slug string) string {
	parts := strings.FieldsFunc(slug, func(r rune) bool { return r == '-' || r == '_' })
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	if len(parts) == 0 {
		return slug
	}
	return strings.Join(parts, " ")
}

func defaultRefFromSlug(slug string) string {
	base := strings.ReplaceAll(strings.ToLower(slug), "-", "_")
	if len(base) > 3 && strings.HasSuffix(base, "s") && !strings.HasSuffix(base, "ss") && !strings.HasSuffix(base, "us") {
		base = strings.TrimSuffix(base, "s")
	}
	return base + "_id"
}
