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
	source := fmt.Sprintf(`import { profile, query, agg, col, and, view } from "@threadify/profiles";

// Example metric query (uncomment and adapt to your steps & context fields):
// const dailyVolume = query
//   .steps("issue_refund")
//   .where(and(col.status.eq("success"), col.context("currency").eq("USD")))
//   .select({
//     period: col.thread.createdAt.bucket("day"),
//     value: agg.sum(col.contextNumber("amount")),
//   })
//   .groupBy("period")
//   .orderBy("period", "asc");

export default profile(%q, {
  name: %q,
  description: "%s entity profile",
  refs: [%q],
  metrics: {
    // daily_volume: {
    //   label: "Daily volume (USD)",
    //   unit: "USD",
    //   query: dailyVolume,
    // },
  },
  overview: view({
    title: "%s Overview",
    range: "30d",
    columns: 2,
    blocks: [
      { source: "totalDeliveries", title: "Total deliveries" },
      // { metric: "daily_volume", display: "line" },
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
	fmt.Fprintf(out, "Created %s (local only).\n", target)
	fmt.Fprintln(out, "Edit refs, metrics, and overview blocks, then backtest against real threads before publishing.")
	fmt.Fprintln(out, "Sign in with `threadify login` to enable testing and syncing — editor types install automatically once logged in.")
	fmt.Fprintf(out, "Backtest with: threadify profile test %q\n", target)
	fmt.Fprintf(out, "Upload a draft with: threadify profile sync %q\n", target)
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
