package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type profileMetricTypeSummary struct {
	Key, Label, Unit string
}

type profileTypeSummary struct {
	Slug, Name  string
	Refs        []string
	LiveVersion *int
	Metrics     []profileMetricTypeSummary
}

var (
	reProfileNameField     = regexp.MustCompile(`(?:^|[^\w$])name\s*:\s*["']([^"']+)["']`)
	reMetricLabelField     = regexp.MustCompile(`(?:^|[^\w$])label\s*:\s*["']([^"']+)["']`)
	reMetricUnitField      = regexp.MustCompile(`(?:^|[^\w$])unit\s*:\s*["']([^"']+)["']`)
	reUnsupportedDecisionM = regexp.MustCompile(`(?:\bquery\.(?:threads|violations|substeps)\s*\(|\bagg\.(?:sum|avg|min|max|rate|percentile)\s*\(|\.(?:groupBy|having|orderBy|limit)\s*\(|\bcol\.(?:context|contextNumber|contextBool|payload|payloadNumber|payloadBool|service|startedAt|finishedAt|durationMs)\b|\bhasViolation\s*\()`)
	reDecisionStepCount    = regexp.MustCompile(`\bquery\.steps\s*\(.*\bagg\.(?:count|countDistinct)\s*\(`)
)

func (c client) listProfileTypeSummaries(ctx context.Context) ([]profileTypeSummary, error) {
	const page = 200
	var defs []profileDefinitionDTO
	for offset := 0; ; offset += page {
		list, err := c.profileDefinitions(ctx, "", "", page, offset)
		if err != nil {
			return nil, err
		}
		defs = append(defs, list.Items...)
		if len(list.Items) < page || len(defs) >= list.TotalCount {
			break
		}
	}

	var out []profileTypeSummary
	for _, def := range defs {
		slug := strings.TrimSpace(def.Slug)
		if slug == "" {
			continue
		}
		status := ""
		if def.LiveVersion != nil && *def.LiveVersion > 0 {
			status = "live"
		}
		detail, err := c.profileDefinition(ctx, slug, 0, status)
		if err != nil {
			continue
		}
		var metrics []profileMetricTypeSummary
		for _, m := range detail.Version.Metrics {
			if k := strings.TrimSpace(m.Key); k != "" && isDecisionEligibleQueryAST(m.QueryAst) {
				metrics = append(metrics, profileMetricTypeSummary{Key: k, Label: strings.TrimSpace(m.Label), Unit: strings.TrimSpace(m.Unit)})
			}
		}
		if len(metrics) == 0 {
			continue
		}
		refs := detail.Version.Refs
		if len(refs) == 0 {
			refs = def.Refs
		}
		out = append(out, profileTypeSummary{Slug: slug, Name: strings.TrimSpace(def.Name), Refs: refs, LiveVersion: def.LiveVersion, Metrics: metrics})
	}
	return out, nil
}

// isDecisionEligibleQueryAST filters remote profile metrics to v1 decision-compatible
// scalar step counts (query.steps + single count/countDistinct without groupBy/JSONB).
func isDecisionEligibleQueryAST(raw json.RawMessage) bool {
	var ast map[string]any
	if json.Unmarshal(raw, &ast) != nil {
		return false
	}
	if v, _ := ast["version"].(float64); v != 1 || ast["from"] != "steps" || ast["substepName"] != nil && ast["substepName"] != "" {
		return false
	}
	if gb, _ := ast["groupBy"].([]any); len(gb) > 0 || ast["having"] != nil {
		return false
	}
	if ob, _ := ast["orderBy"].([]any); len(ob) > 0 {
		return false
	}
	if lim, _ := ast["limit"].(float64); lim != 0 {
		return false
	}
	sels, _ := ast["select"].([]any)
	if len(sels) != 1 {
		return false
	}
	sel, _ := sels[0].(map[string]any)
	expr, _ := sel["expr"].(map[string]any)
	fn, _ := expr["fn"].(string)
	if expr["kind"] != "agg" || (fn != "count" && fn != "countDistinct") {
		return false
	}
	return astNodeDecisionOK(expr) && (ast["where"] == nil || astNodeDecisionOK(ast["where"]))
}

func astNodeDecisionOK(node any) bool {
	m, ok := node.(map[string]any)
	if !ok {
		return true
	}
	switch m["kind"] {
	case "context", "payload", "bucket", "arith":
		return false
	case "col":
		switch m["name"] {
		case "service", "startedAt", "finishedAt", "durationMs":
			return false
		}
	case "agg":
		if m["fn"] != "count" && m["fn"] != "countDistinct" {
			return false
		}
	}
	if m["op"] == "hasViolation" {
		return false
	}
	for _, k := range []string{"arg", "expr", "predicate", "left", "right"} {
		if ch := m[k]; ch != nil && !astNodeDecisionOK(ch) {
			return false
		}
	}
	if children, ok := m["children"].([]any); ok {
		for _, ch := range children {
			if !astNodeDecisionOK(ch) {
				return false
			}
		}
	}
	return true
}

func discoverLocalProfileSummaries(projectDir string) []profileTypeSummary {
	profRoot := filepath.Join(projectDir, defaultProfilesDir)
	if info, err := os.Stat(profRoot); err != nil || !info.IsDir() {
		return nil
	}
	var out []profileTypeSummary
	_ = filepath.WalkDir(profRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".profile.ts") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		src := string(raw)
		slug := extractProfileSlug(src, "")
		if slug == "" {
			return nil
		}
		stripped := stripJSComments(src)
		name := firstSubmatch(reProfileNameField, stripped)
		keys, vals := extractProfileMetricsMap(src)
		var metrics []profileMetricTypeSummary
		for _, k := range keys {
			body := vals[k]
			if !reUnsupportedDecisionM.MatchString(body) && reDecisionStepCount.MatchString(body) {
				metrics = append(metrics, profileMetricTypeSummary{
					Key:   k,
					Label: firstSubmatch(reMetricLabelField, body),
					Unit:  firstSubmatch(reMetricUnitField, body),
				})
			}
		}
		if len(metrics) > 0 {
			out = append(out, profileTypeSummary{Slug: slug, Name: name, Refs: extractProfileRefs(src), Metrics: metrics})
		}
		return nil
	})
	return out
}

func firstSubmatch(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); len(m) >= 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func generateRulebookProfilesDTS(profiles []profileTypeSummary) string {
	merged := map[string]profileTypeSummary{}
	for _, p := range profiles {
		slug := strings.TrimSpace(p.Slug)
		if slug == "" || len(p.Metrics) == 0 {
			continue
		}
		ex := merged[slug]
		ex.Slug = slug
		if ex.Name == "" {
			ex.Name = p.Name
		}
		if len(ex.Refs) == 0 {
			ex.Refs = p.Refs
		}
		if ex.LiveVersion == nil {
			ex.LiveVersion = p.LiveVersion
		}
		ex.Metrics = append(ex.Metrics, p.Metrics...)
		merged[slug] = ex
	}
	slugs := make([]string, 0, len(merged))
	for s := range merged {
		slugs = append(slugs, s)
	}
	sort.Strings(slugs)

	var b strings.Builder
	b.WriteString("// Auto-generated by Threadify for `ctx.profiles.*` autocomplete in rulebooks.\n")
	b.WriteString("// Refresh anytime with `threadify rule setup` or `threadify profile setup`.\n\n")
	b.WriteString("import \"@threadify/rules\";\n\n")
	b.WriteString("declare module \"@threadify/rules\" {\n")
	if len(slugs) == 0 {
		b.WriteString("  interface ThreadifyProfiles {}\n}\n")
		return b.String()
	}
	b.WriteString("  interface ThreadifyProfiles {\n")
	for _, slug := range slugs {
		p := merged[slug]
		var docParts []string
		if p.Name != "" {
			docParts = append(docParts, sanitizeJSDoc(p.Name))
		}
		if len(p.Refs) > 0 {
			docParts = append(docParts, "refs: "+sanitizeJSDoc(strings.Join(p.Refs, ", ")))
		}
		if p.LiveVersion != nil && *p.LiveVersion > 0 {
			docParts = append(docParts, "live v"+strconv.Itoa(*p.LiveVersion))
		}
		if len(docParts) > 0 {
			b.WriteString("    /** " + strings.Join(docParts, " · ") + " */\n")
		}
		rawSlug, _ := json.Marshal(slug)
		b.WriteString("    " + string(rawSlug) + ": {\n")
		byKey := map[string]profileMetricTypeSummary{}
		for _, m := range p.Metrics {
			if k := strings.TrimSpace(m.Key); k != "" {
				cur := byKey[k]
				cur.Key = k
				if cur.Label == "" {
					cur.Label = strings.TrimSpace(m.Label)
				}
				if cur.Unit == "" {
					cur.Unit = strings.TrimSpace(m.Unit)
				}
				byKey[k] = cur
			}
		}
		mKeys := make([]string, 0, len(byKey))
		for k := range byKey {
			mKeys = append(mKeys, k)
		}
		sort.Strings(mKeys)
		for _, k := range mKeys {
			m := byKey[k]
			if m.Label != "" {
				doc := sanitizeJSDoc(m.Label)
				if m.Unit != "" {
					doc += " (" + sanitizeJSDoc(m.Unit) + ")"
				}
				b.WriteString("      /** " + doc + " */\n")
			}
			rawKey, _ := json.Marshal(k)
			b.WriteString("      " + string(rawKey) + ": ProfileMetricReader;\n")
		}
		b.WriteString("    };\n")
	}
	b.WriteString("  }\n}\n")
	return b.String()
}

func sanitizeJSDoc(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "*/", "* /"), "\n", " "))
}

func syncRulebookProfilesTypes(ctx context.Context, c *client, projectDir string, fetchRemote bool) (string, int, error) {
	typesDir := filepath.Join(projectDir, ".threadify", "types")
	target := filepath.Join(typesDir, "rulebook-profiles.d.ts")
	var all []profileTypeSummary
	if fetchRemote && c != nil && c.base != "" && c.key != "" {
		if remote, err := c.listProfileTypeSummaries(ctx); err == nil {
			all = append(all, remote...)
		}
	}
	all = append(all, discoverLocalProfileSummaries(projectDir)...)

	seen := map[string]struct{}{}
	for _, p := range all {
		if s := strings.TrimSpace(p.Slug); s != "" && len(p.Metrics) > 0 {
			seen[s] = struct{}{}
		}
	}
	dts := generateRulebookProfilesDTS(all)
	if err := os.MkdirAll(typesDir, 0755); err != nil {
		return target, 0, err
	}
	if existing, err := os.ReadFile(target); err != nil || string(existing) != dts {
		if _, err := writeRuleEditorFile(target, []byte(dts), true); err != nil {
			return target, len(seen), err
		}
	}
	return target, len(seen), nil
}
