package cli

import (
	"strconv"
	"strings"

	"github.com/tdewolff/parse/v2/js"
)

type ruleInfo struct {
	name    string
	rules   []string
	imports []rulebookImportSpec
}

func ruleMetadata(source, compiled string) ruleInfo {
	d := parseDefinition(source, compiled, "rulebook")
	result := ruleInfo{name: d.name}
	rules := map[string]bool{}
	for _, call := range d.calls {
		if d.path(call.X) != "buildRule" {
			continue
		}
		name := d.text(arg(call, 0))
		if name != "" && !rules[name] {
			rules[name] = true
			result.rules = append(result.rules, name)
		}
	}
	imports, ok := d.field(d.options, "imports").(*js.ArrayExpr)
	if !ok {
		return result
	}
	seen := map[string]bool{}
	for _, item := range imports.List {
		if item.Spread {
			continue
		}
		name, version, _ := strings.Cut(d.text(item.Value), "@")
		if obj, ok := d.resolve(item.Value).(*js.ObjectExpr); ok {
			name = d.text(d.field(obj, "name"))
			if v, ok := d.field(obj, "version").(*js.LiteralExpr); ok {
				version = string(v.Data)
			}
		}
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		spec := rulebookImportSpec{Name: name}
		if v, err := strconv.Atoi(strings.TrimSpace(version)); err == nil && v > 0 {
			spec.Version = &v
		}
		result.imports = append(result.imports, spec)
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
	result := profileInfo{slug: d.name, name: d.text(d.field(d.options, "name")), metrics: map[string]string{}}
	if refs, ok := d.field(d.options, "refs").(*js.ArrayExpr); ok {
		seen := map[string]bool{}
		for _, item := range refs.List {
			ref := d.text(item.Value)
			if !item.Spread && ref != "" && !seen[ref] {
				seen[ref] = true
				result.refs = append(result.refs, ref)
			}
		}
	}
	result.overview = expressionText(d.field(d.options, "overview"))
	metrics, ok := d.field(d.options, "metrics").(*js.ObjectExpr)
	if !ok {
		return result
	}
	for _, prop := range metrics.List {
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
	return result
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
		switch method.Y.String() {
		case "select":
			if selection {
				return false
			}
			obj, ok := d.resolve(arg(call, 0)).(*js.ObjectExpr)
			if !ok || len(obj.List) != 1 || obj.List[0].Spread {
				return false
			}
			agg, ok := d.resolve(obj.List[0].Value).(*js.CallExpr)
			if !ok {
				return false
			}
			fn := d.path(agg.X)
			if fn != "agg.count" && fn != "agg.countDistinct" || !d.decisionFields(agg) {
				return false
			}
			selection = true
		case "where":
			if !d.decisionFields(arg(call, 0)) {
				return false
			}
		default:
			return false
		}
		query = method.X
	}
	return steps && selection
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
