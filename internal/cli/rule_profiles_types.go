package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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

func (c client) ruleListAllProfileDefs(ctx context.Context) ([]profileDefinitionDTO, error) {
	const page = 200
	var defs []profileDefinitionDTO
	for offset := 0; ; offset += page {
		list, err := c.profileDefinitions(ctx, "", "", page, offset)
		if err != nil {
			return nil, err
		}
		defs = append(defs, list.Items...)
		if len(list.Items) < page || len(defs) >= list.TotalCount {
			return defs, nil
		}
	}
}

func ruleExtractEligibleProfileMetrics(defs []profileMetricDefDTO) []profileMetricTypeSummary {
	var metrics []profileMetricTypeSummary
	for _, m := range defs {
		if k := strings.TrimSpace(m.Key); k != "" && isDecisionEligibleQueryAST(m.QueryAst) {
			metrics = append(metrics, profileMetricTypeSummary{Key: k, Label: strings.TrimSpace(m.Label), Unit: strings.TrimSpace(m.Unit)})
		}
	}
	return metrics
}

func (c client) ruleLoadProfileTypeSummary(ctx context.Context, def profileDefinitionDTO) (profileTypeSummary, bool) {
	slug := strings.TrimSpace(def.Slug)
	if slug == "" {
		return profileTypeSummary{}, false
	}
	status := ""
	if def.LiveVersion != nil && *def.LiveVersion > 0 {
		status = "live"
	}
	detail, err := c.profileDefinition(ctx, slug, 0, status)
	if err != nil {
		return profileTypeSummary{}, false
	}
	metrics := ruleExtractEligibleProfileMetrics(detail.Version.Metrics)
	if len(metrics) == 0 {
		return profileTypeSummary{}, false
	}
	refs := detail.Version.Refs
	if len(refs) == 0 {
		refs = def.Refs
	}
	return profileTypeSummary{Slug: slug, Name: strings.TrimSpace(def.Name), Refs: refs, LiveVersion: def.LiveVersion, Metrics: metrics}, true
}

func (c client) listProfileTypeSummaries(ctx context.Context) ([]profileTypeSummary, error) {
	defs, err := c.ruleListAllProfileDefs(ctx)
	if err != nil {
		return nil, err
	}
	var out []profileTypeSummary
	for _, def := range defs {
		if summary, ok := c.ruleLoadProfileTypeSummary(ctx, def); ok {
			out = append(out, summary)
		}
	}
	return out, nil
}

func ruleASTHasSimpleStepSource(ast map[string]any) bool {
	if v, _ := ast["version"].(float64); v != 1 || ast["from"] != "steps" {
		return false
	}
	if ast["substepName"] != nil && ast["substepName"] != "" {
		return false
	}
	return true
}

func ruleASTHasDisallowedClauses(ast map[string]any) bool {
	if gb, _ := ast["groupBy"].([]any); len(gb) > 0 || ast["having"] != nil {
		return true
	}
	if ob, _ := ast["orderBy"].([]any); len(ob) > 0 {
		return true
	}
	if lim, _ := ast["limit"].(float64); lim != 0 {
		return true
	}
	return false
}

func ruleASTSingleCountExpr(ast map[string]any) (map[string]any, bool) {
	sels, _ := ast["select"].([]any)
	if len(sels) != 1 {
		return nil, false
	}
	sel, _ := sels[0].(map[string]any)
	expr, _ := sel["expr"].(map[string]any)
	fn, _ := expr["fn"].(string)
	if expr["kind"] != "agg" || (fn != "count" && fn != "countDistinct") {
		return nil, false
	}
	return expr, true
}

// isDecisionEligibleQueryAST filters remote profile metrics to v1 decision-compatible
// scalar step counts (query.steps + single count/countDistinct without groupBy/JSONB).
func isDecisionEligibleQueryAST(raw json.RawMessage) bool {
	var ast map[string]any
	if json.Unmarshal(raw, &ast) != nil {
		return false
	}
	if !ruleASTHasSimpleStepSource(ast) || ruleASTHasDisallowedClauses(ast) {
		return false
	}
	expr, ok := ruleASTSingleCountExpr(ast)
	if !ok {
		return false
	}
	return astNodeDecisionOK(expr) && (ast["where"] == nil || astNodeDecisionOK(ast["where"]))
}

func ruleASTNodeSelfOK(m map[string]any) bool {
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
	return m["op"] != "hasViolation"
}

func astNodeDecisionOK(node any) bool {
	m, ok := node.(map[string]any)
	if !ok {
		return true
	}
	if !ruleASTNodeSelfOK(m) {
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

func ruleReadLocalProfileSummary(path string) (profileTypeSummary, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return profileTypeSummary{}, false
	}
	profile := profileMetadata(string(raw), "")
	if profile.slug == "" || len(profile.eligible) == 0 {
		return profileTypeSummary{}, false
	}
	return profileTypeSummary{Slug: profile.slug, Name: profile.name, Refs: profile.refs, Metrics: profile.eligible}, true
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
		if summary, ok := ruleReadLocalProfileSummary(path); ok {
			out = append(out, summary)
		}
		return nil
	})
	return out
}

func ruleMergeProfileEntry(ex, p profileTypeSummary, slug string) profileTypeSummary {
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
	return ex
}

func ruleMergeProfileSummaries(profiles []profileTypeSummary) (map[string]profileTypeSummary, []string) {
	merged := map[string]profileTypeSummary{}
	for _, p := range profiles {
		slug := strings.TrimSpace(p.Slug)
		if slug == "" || len(p.Metrics) == 0 {
			continue
		}
		merged[slug] = ruleMergeProfileEntry(merged[slug], p, slug)
	}
	slugs := make([]string, 0, len(merged))
	for s := range merged {
		slugs = append(slugs, s)
	}
	sort.Strings(slugs)
	return merged, slugs
}

func ruleFormatProfileDoc(p profileTypeSummary) string {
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
	if len(docParts) == 0 {
		return ""
	}
	return "    /** " + strings.Join(docParts, " · ") + " */\n"
}

func ruleMergeProfileMetrics(metrics []profileMetricTypeSummary) (map[string]profileMetricTypeSummary, []string) {
	byKey := map[string]profileMetricTypeSummary{}
	for _, m := range metrics {
		k := strings.TrimSpace(m.Key)
		if k == "" {
			continue
		}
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
	mKeys := make([]string, 0, len(byKey))
	for k := range byKey {
		mKeys = append(mKeys, k)
	}
	sort.Strings(mKeys)
	return byKey, mKeys
}

func ruleWriteProfileEntryDTS(b *strings.Builder, slug string, p profileTypeSummary) {
	b.WriteString(ruleFormatProfileDoc(p))
	rawSlug, _ := json.Marshal(slug)
	b.WriteString("    " + string(rawSlug) + ": {\n")
	byKey, mKeys := ruleMergeProfileMetrics(p.Metrics)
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

func generateRulebookProfilesDTS(profiles []profileTypeSummary) string {
	merged, slugs := ruleMergeProfileSummaries(profiles)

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
		ruleWriteProfileEntryDTS(&b, slug, merged[slug])
	}
	b.WriteString("  }\n}\n")
	return b.String()
}

func sanitizeJSDoc(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "*/", "* /"), "\n", " "))
}

func ruleCountDistinctProfileSlugs(all []profileTypeSummary) int {
	seen := map[string]struct{}{}
	for _, p := range all {
		if s := strings.TrimSpace(p.Slug); s != "" && len(p.Metrics) > 0 {
			seen[s] = struct{}{}
		}
	}
	return len(seen)
}

func syncRulebookProfilesTypes(ctx context.Context, c *client, projectDir string, fetchRemote bool) (string, int, error) {
	typesDir := filepath.Join(projectDir, ".threadify", "types")
	target := filepath.Join(typesDir, "rulebook-profiles.d.ts")
	var all []profileTypeSummary
	if fetchRemote && ruleClientConfigured(c) {
		if remote, err := c.listProfileTypeSummaries(ctx); err == nil {
			all = append(all, remote...)
		}
	}
	all = append(all, discoverLocalProfileSummaries(projectDir)...)

	count := ruleCountDistinctProfileSlugs(all)
	dts := generateRulebookProfilesDTS(all)
	if err := os.MkdirAll(typesDir, 0755); err != nil {
		return target, 0, err
	}
	if err := ruleWriteTypesIfChanged(target, dts); err != nil {
		return target, count, err
	}
	return target, count, nil
}
