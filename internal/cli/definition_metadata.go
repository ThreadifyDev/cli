package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/tdewolff/parse/v2/js"
)

type ruleInfo struct {
	name     string
	rules    []string
	imports  []rulebookImportSpec
	warnings []string
}

func ruleMetadata(source, compiled string) ruleInfo {
	d := parseDefinition(source, compiled, "rulebook")
	return ruleInfo{
		name:     d.name,
		rules:    defCollectRuleNames(d),
		imports:  defCollectRulebookImports(d),
		warnings: defCollectRuleWarnings(d),
	}
}

func defCollectRuleNames(d *definitionAST) []string {
	var names []string
	seen := map[string]bool{}
	for _, call := range d.calls {
		if d.path(call.X) != "buildRule" {
			continue
		}
		name := d.text(arg(call, 0))
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

func defCollectRuleWarnings(d *definitionAST) []string {
	var warnings []string
	for _, call := range d.calls {
		if d.path(call.X) != "buildRule" {
			continue
		}
		if msg := defCheckRuleFailedOnly(d, call); msg != "" {
			warnings = append(warnings, msg)
		}
	}
	return warnings
}

func defCheckRuleFailedOnly(d *definitionAST, call *js.CallExpr) string {
	name := d.text(arg(call, 0))
	opts := arg(call, 1)
	if after := d.field(opts, "after"); after != nil {
		if d.text(d.field(after, "status")) == "failed" {
			return fmt.Sprintf(
				`Rule %q waits on step status "failed" only; returned Go errors and thrown exceptions record status "error". Use status: "*" and check step?.status === "failed" || step?.status === "error" in check() to catch both.`,
				name,
			)
		}
	}
	if defIsJobOnlyRule(d, opts) {
		return ""
	}
	checkFn := d.resolve(d.field(opts, "check"))
	if checkFn != nil && defCheckInspectsStepFailedOnly(checkFn) {
		return fmt.Sprintf(
			`Rule %q checks step status "failed" only; returned Go errors and thrown exceptions record status "error". Check both "failed" and "error" to catch runtime errors too.`,
			name,
		)
	}
	return ""
}

func defIsJobOnlyRule(d *definitionAST, opts js.IExpr) bool {
	if d.field(opts, "before") != nil || d.field(opts, "after") != nil {
		return false
	}
	on := d.resolve(d.field(opts, "on"))
	if on == nil {
		return false
	}
	if arr, ok := on.(*js.ArrayExpr); ok {
		return defAllJobTriggers(d, arr)
	}
	return strings.HasPrefix(d.text(on), "$job.")
}

func defAllJobTriggers(d *definitionAST, arr *js.ArrayExpr) bool {
	if len(arr.List) == 0 {
		return false
	}
	for _, item := range arr.List {
		if item.Spread || !strings.HasPrefix(d.text(item.Value), "$job.") {
			return false
		}
	}
	return true
}

func defCheckInspectsStepFailedOnly(checkNode js.INode) bool {
	checksFailed, mentionsError := false, false
	js.Walk(jsVisitor(func(n js.INode) {
		if s := jsString(nodeAsExpr(n)); s == "error" {
			mentionsError = true
		}
		if bin, ok := n.(*js.BinaryExpr); ok && isStepFailedComparison(bin) {
			checksFailed = true
		}
	}), checkNode)
	return checksFailed && !mentionsError
}

func nodeAsExpr(n js.INode) js.IExpr {
	expr, _ := n.(js.IExpr)
	return expr
}

func isStepFailedComparison(bin *js.BinaryExpr) bool {
	switch bin.Op {
	case js.EqEqToken, js.EqEqEqToken, js.NotEqToken, js.NotEqEqToken:
	default:
		return false
	}
	return (isStepStatusAccess(bin.X) && jsString(bin.Y) == "failed") ||
		(isStepStatusAccess(bin.Y) && jsString(bin.X) == "failed")
}

func isStepStatusAccess(expr js.IExpr) bool {
	dot, ok := ungroup(expr).(*js.DotExpr)
	if !ok || dot.Y.String() != "status" {
		return false
	}
	if id, ok := ungroup(dot.X).(*js.Var); ok {
		name := string(id.Name())
		if name == "job" || name == "thread" {
			return false
		}
	}
	return true
}

func defParseRulebookImport(d *definitionAST, expr js.IExpr) (string, string) {
	name, version, _ := strings.Cut(d.text(expr), "@")
	if obj, ok := d.resolve(expr).(*js.ObjectExpr); ok {
		name = d.text(d.field(obj, "name"))
		if v, ok := d.field(obj, "version").(*js.LiteralExpr); ok {
			version = string(v.Data)
		}
	}
	return strings.TrimSpace(name), version
}

func defCollectRulebookImports(d *definitionAST) []rulebookImportSpec {
	imports, ok := d.field(d.options, "imports").(*js.ArrayExpr)
	if !ok {
		return nil
	}
	var result []rulebookImportSpec
	seen := map[string]bool{}
	for _, item := range imports.List {
		if item.Spread {
			continue
		}
		name, version := defParseRulebookImport(d, item.Value)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		spec := rulebookImportSpec{Name: name}
		if v, err := strconv.Atoi(strings.TrimSpace(version)); err == nil && v > 0 {
			spec.Version = &v
		}
		result = append(result, spec)
	}
	return result
}

type profileInfo struct {
	slug, name, overview string
	refs, keys           []string
	metrics              map[string]string
	eligible             []profileMetricTypeSummary
}

func profileMetadata(source, compiled string) profileInfo {
	d := parseDefinition(source, compiled, "profile")
	result := profileInfo{
		slug:     d.name,
		name:     d.text(d.field(d.options, "name")),
		refs:     defCollectProfileRefs(d),
		overview: expressionText(d.field(d.options, "overview")),
		metrics:  map[string]string{},
	}
	defCollectProfileMetrics(d, &result)
	return result
}

func defCollectProfileRefs(d *definitionAST) []string {
	refs, ok := d.field(d.options, "refs").(*js.ArrayExpr)
	if !ok {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, item := range refs.List {
		ref := d.text(item.Value)
		if !item.Spread && ref != "" && !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	return out
}

func defUnwrapSectionObject(d *definitionAST, expr js.IExpr) *js.ObjectExpr {
	resolved := d.resolve(expr)
	if call, ok := resolved.(*js.CallExpr); ok && len(call.Args.List) > 0 && !call.Args.List[0].Rest {
		resolved = d.resolve(call.Args.List[0].Value)
	}
	obj, _ := resolved.(*js.ObjectExpr)
	return obj
}

func defCollectFieldMap(d *definitionAST, fieldsObj *js.ObjectExpr, result *profileInfo) {
	if fieldsObj == nil {
		return
	}
	for _, prop := range fieldsObj.List {
		key := propertyName(prop.Name)
		if key == "" {
			continue
		}
		metric := d.resolve(prop.Value)
		query := d.field(metric, "query")
		if _, seen := result.metrics[key]; !seen {
			result.keys = append(result.keys, key)
		}
		// Also compare the resolved query when the definition uses a named constant.
		result.metrics[key] = expressionText(metric) + "\x00" + expressionText(query)
		if d.decisionQuery(query) {
			result.eligible = append(result.eligible, profileMetricTypeSummary{
				Key: key, Label: d.text(d.field(metric, "label")), Unit: d.text(d.field(metric, "unit")),
			})
		}
	}
}

func defCollectProfileMetrics(d *definitionAST, result *profileInfo) {
	if sections, ok := d.field(d.options, "sections").(*js.ObjectExpr); ok {
		for _, secProp := range sections.List {
			if propertyName(secProp.Name) == "" {
				continue
			}
			secObj := defUnwrapSectionObject(d, secProp.Value)
			fieldsObj, _ := d.field(secObj, "fields").(*js.ObjectExpr)
			defCollectFieldMap(d, fieldsObj, result)
		}
	}
	if metrics, ok := d.field(d.options, "metrics").(*js.ObjectExpr); ok {
		defCollectFieldMap(d, metrics, result)
	}
}

func expressionText(value js.IExpr) string {
	if value == nil {
		return ""
	}
	var s strings.Builder
	value.JS(&s)
	return s.String()
}

// Local profile completion mirrors the v1 remote scalar-count filter.
// Only a steps query with one selected count is a candidate.
func (d *definitionAST) decisionQuery(query js.IExpr) bool {
	steps, selection := false, false
	for depth := 0; depth < 16; depth++ {
		call, ok := d.resolve(query).(*js.CallExpr)
		if !ok {
			return false
		}
		if d.path(call.X) == "query.steps" {
			steps = true
			break
		}
		method, ok := ungroup(call.X).(*js.DotExpr)
		if !ok {
			return false
		}
		if !d.defApplyDecisionClause(method.Y.String(), call, &selection) {
			return false
		}
		query = method.X
	}
	return steps && selection
}

func (d *definitionAST) defApplyDecisionClause(methodName string, call *js.CallExpr, selection *bool) bool {
	switch methodName {
	case "select":
		if *selection || !d.defIsDecisionSelect(call) {
			return false
		}
		*selection = true
		return true
	case "where":
		return d.decisionFields(arg(call, 0))
	default:
		return false
	}
}

func (d *definitionAST) defIsDecisionSelect(call *js.CallExpr) bool {
	obj, ok := d.resolve(arg(call, 0)).(*js.ObjectExpr)
	if !ok || len(obj.List) != 1 || obj.List[0].Spread {
		return false
	}
	agg, ok := d.resolve(obj.List[0].Value).(*js.CallExpr)
	if !ok {
		return false
	}
	fn := d.path(agg.X)
	return (fn == "agg.count" || fn == "agg.countDistinct") && d.decisionFields(agg)
}

func (d *definitionAST) decisionFields(expr js.IExpr) bool {
	ok := true
	visited := map[*js.Var]bool{}
	var walk jsVisitor
	walk = func(n js.INode) {
		e, isExpr := n.(js.IExpr)
		if !ok || !isExpr {
			return
		}
		if id, yes := e.(*js.Var); yes {
			key := symbol(id)
			if init := d.values[key]; init != nil && !visited[key] {
				visited[key] = true
				js.Walk(walk, init)
			}
		}
		switch d.path(e) {
		case "col.context", "col.contextNumber", "col.contextBool", "col.payload", "col.payloadNumber", "col.payloadBool",
			"col.service", "col.startedAt", "col.finishedAt", "col.durationMs", "hasViolation", "agg.sum", "agg.avg", "agg.min", "agg.max", "agg.rate", "agg.percentile":
			ok = false
		}
	}
	js.Walk(walk, expr)
	return ok
}
