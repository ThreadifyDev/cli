package cli

import (
	"encoding/json"
	"strconv"
	"strings"

	esbuild "github.com/evanw/esbuild/pkg/api"
	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/js"
)

// definitionAST is a read-only view of a definition for local previews,
// diffs and editor types. It never loads or evaluates a user's module.
type definitionAST struct {
	name    string
	options js.IExpr
	calls   []*js.CallExpr
	values  map[*js.Var]js.IExpr
	paths   map[*js.Var]string
}

type jsVisitor func(js.INode)

func (v jsVisitor) Enter(n js.INode) js.IVisitor { v(n); return v }
func (jsVisitor) Exit(js.INode)                  {}

func parseDefinition(source, compiled, kind string) *definitionAST {
	d := &definitionAST{values: map[*js.Var]js.IExpr{}, paths: map[*js.Var]string{}}
	if compiled == "" {
		res := esbuild.Transform(source, esbuild.TransformOptions{Loader: esbuild.LoaderTS, Target: esbuild.ES2020, Format: esbuild.FormatCommonJS, LogLevel: esbuild.LogLevelSilent})
		if len(res.Errors) != 0 {
			return d
		}
		compiled = string(res.Code)
	}
	ast, err := js.Parse(parse.NewInputString(compiled), js.Options{})
	if err != nil {
		return d
	}
	js.Walk(jsVisitor(func(n js.INode) {
		switch x := n.(type) {
		case *js.VarDecl:
			d.declare(x)
		case *js.FuncDecl:
			if x.Name != nil {
				d.values[symbol(x.Name)] = x
			}
		case *js.CallExpr:
			d.calls = append(d.calls, x)
		}
	}), ast)
	for _, call := range d.calls {
		if d.path(call.X) != kind {
			continue
		}
		d.name = d.text(arg(call, 0))
		if kind == "rulebook" {
			d.options = arg(call, 2)
		} else {
			d.options = arg(call, 1)
		}
		break
	}
	return d
}

func symbol(id *js.Var) *js.Var {
	for id.Link != nil {
		id = id.Link
	}
	return id
}

func ungroup(expr js.IExpr) js.IExpr {
	for {
		g, ok := expr.(*js.GroupExpr)
		if !ok {
			return expr
		}
		expr = g.X
	}
}

func arg(call *js.CallExpr, i int) js.IExpr {
	if i >= len(call.Args.List) || call.Args.List[i].Rest {
		return nil
	}
	return call.Args.List[i].Value
}

func (d *definitionAST) resolve(expr js.IExpr) js.IExpr {
	for range 16 {
		expr = ungroup(expr)
		id, ok := expr.(*js.Var)
		if !ok {
			return expr
		}
		value, ok := d.values[symbol(id)]
		if !ok {
			return expr
		}
		expr = value
	}
	return nil
}

func (d *definitionAST) declare(decl *js.VarDecl) {
	// esbuild lowers module-level constants to var in a bundled file.
	if decl.TokenType != js.ConstToken && (decl.TokenType != js.VarToken || decl.Scope.Parent != nil) {
		return
	}
	for _, item := range decl.List {
		if id, ok := item.Binding.(*js.Var); ok {
			d.values[symbol(id)] = item.Default
		}
		if path := d.path(item.Default); path != "" {
			d.bind(item.Binding, path)
		}
	}
}

func (d *definitionAST) bind(binding js.IBinding, path string) {
	switch b := binding.(type) {
	case *js.Var:
		d.paths[symbol(b)] = path
	case *js.BindingObject:
		for _, item := range b.List {
			key := propertyName(item.Key)
			if item.Key == nil {
				if id, ok := item.Value.Binding.(*js.Var); ok {
					key = string(id.Name())
				}
			}
			if key != "" && !strings.Contains(key, ".") {
				d.bind(item.Value.Binding, memberPath(path, key))
			}
		}
	}
}

func memberPath(path, key string) string {
	if path == "" || key == "" || strings.Contains(key, ".") {
		return ""
	}
	if path == "@threadify" {
		return key
	}
	return path + "." + key
}

// Understand esbuild's (0, import_rules.buildRule) wrapper, namespace
// imports, destructuring and callback aliases by lexical declaration.
func (d *definitionAST) path(expr js.IExpr) string {
	switch x := ungroup(expr).(type) {
	case *js.Var:
		id := symbol(x)
		if name, ok := d.paths[id]; ok {
			return name
		}
		if id.Decl == js.NoDecl {
			return string(id.Name())
		}
	case *js.CommaExpr:
		return d.path(x.List[len(x.List)-1])
	case *js.DotExpr:
		return memberPath(d.path(x.X), x.Y.String())
	case *js.IndexExpr:
		return memberPath(d.path(x.X), jsString(x.Y))
	case *js.CallExpr:
		if id, ok := x.X.(*js.Var); ok && string(id.Name()) == "require" && strings.HasPrefix(jsString(arg(x, 0)), "@threadify/") {
			return "@threadify"
		}
	}
	return ""
}

func jsString(expr js.IExpr) string {
	var raw []byte
	switch x := ungroup(expr).(type) {
	case *js.LiteralExpr:
		if x.TokenType != js.StringToken {
			return ""
		}
		raw = x.Data
	case *js.TemplateExpr:
		if x.Tag != nil || len(x.List) != 0 {
			return ""
		}
		raw = x.Tail
	default:
		return ""
	}
	if len(raw) < 2 {
		return ""
	}
	var value string
	if raw[0] == '"' && json.Unmarshal(raw, &value) == nil {
		return value
	}
	var out strings.Builder
	for body := string(raw[1 : len(raw)-1]); body != ""; {
		r, _, rest, err := strconv.UnquoteChar(body, raw[0])
		if err != nil {
			return ""
		}
		out.WriteRune(r)
		body = rest
	}
	return out.String()
}

func (d *definitionAST) text(expr js.IExpr) string {
	return strings.TrimSpace(jsString(d.resolve(expr)))
}

func propertyName(name *js.PropertyName) string {
	if name == nil {
		return ""
	}
	if name.Computed != nil {
		return jsString(name.Computed)
	}
	if name.Literal.TokenType == js.StringToken {
		return jsString(&name.Literal)
	}
	return string(name.Literal.Data)
}

func (d *definitionAST) field(expr js.IExpr, key string) js.IExpr {
	if obj, ok := d.resolve(expr).(*js.ObjectExpr); ok {
		for i := len(obj.List) - 1; i >= 0; i-- {
			p := obj.List[i]
			name := propertyName(p.Name)
			if m, ok := p.Value.(*js.MethodDecl); ok {
				name = propertyName(&m.Name.PropertyName)
			}
			if name == key {
				return d.resolve(p.Value)
			}
		}
	}
	return nil
}

func (d *definitionAST) callbackNames(expr js.IExpr, method string) []string {
	var params js.Params
	var body *js.BlockStmt
	switch fn := d.resolve(expr).(type) {
	case *js.MethodDecl:
		params, body = fn.Params, &fn.Body
	case *js.FuncDecl:
		params, body = fn.Params, &fn.Body
	case *js.ArrowFunc:
		params, body = fn.Params, &fn.Body
	default:
		return nil
	}
	if len(params.List) > 0 {
		d.bind(params.List[0].Binding, "ctx")
	}
	var names []string
	seen := map[string]bool{}
	js.Walk(jsVisitor(func(n js.INode) {
		switch x := n.(type) {
		case *js.VarDecl:
			d.declare(x)
		case *js.CallExpr:
			if d.path(x.X) == "ctx."+method {
				if name := d.text(arg(x, 0)); name != "" && !seen[name] {
					names = append(names, name)
					seen[name] = true
				}
			}
		}
	}), body)
	return names
}
