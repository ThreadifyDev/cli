package cli

// House style for everything the CLI prints:
//   - Lead with the outcome in one line; details go underneath, indented.
//   - At most one "Next:" hint, only when there is an obvious next command.
//   - Housekeeping (editor types, tsconfig files) stays silent unless --verbose.
//   - Tables fit 80 columns: short IDs, no repeated columns. --json has full data.
//   - Errors say what failed and why, with a hint when the fix is known.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

// inFolderSync is true while a folder sync runs its files one by one, so the
// per-file "Next:" hints are left out (the folder summary covers them).
var inFolderSync bool

// verbose turns on housekeeping messages. It is set by the global --verbose flag.
var verbose bool

// stripGlobalFlags removes flags that apply to every command (--verbose, -v)
// and records them, so individual commands never see them.
func stripGlobalFlags(args []string) []string {
	out := args[:0:0]
	for _, a := range args {
		switch a {
		case "--verbose", "-verbose", "-v":
			verbose = true
			continue
		}
		out = append(out, a)
	}
	return out
}

// logf prints a housekeeping line to w only with --verbose.
func logf(w io.Writer, format string, args ...any) {
	if verbose {
		fmt.Fprintf(w, format, args...)
	}
}

// nextStep prints the single "Next:" hint: what to do, then the command to
// run on its own indented line so it can be copied whole.
func nextStep(w io.Writer, what, command string) {
	fmt.Fprintf(w, "Next: %s\n", what)
	if command != "" {
		fmt.Fprintf(w, "  %s\n", command)
	}
}

// shortID keeps the first 8 characters of a UUID-like ID for tables.
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	if id == "" {
		return "-"
	}
	return id
}

// writeTable prints aligned columns with two spaces between them.
func writeTable(w io.Writer, headers []string, rows [][]string) {
	var buf strings.Builder
	tw := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
	if len(headers) > 0 {
		fmt.Fprintln(tw, strings.Join(headers, "\t"))
	}
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	tw.Flush()
	for _, line := range strings.Split(strings.TrimRight(buf.String(), "\n"), "\n") {
		if line == "" && len(rows) == 0 && len(headers) == 0 {
			continue
		}
		fmt.Fprintln(w, strings.TrimRight(line, " "))
	}
}

// encodeJSON writes v as indented JSON.
func encodeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// refsText renders thread refs ("{\"order_id\":\"1\"}" or a map) as "order_id=1, ...".
func refsText(v any) string {
	m := map[string]any{}
	switch t := v.(type) {
	case string:
		if strings.TrimSpace(t) == "" {
			return "-"
		}
		if json.Unmarshal([]byte(t), &m) != nil {
			return t
		}
	case map[string]any:
		m = t
	default:
		return "-"
	}
	if len(m) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, m[k]))
	}
	return strings.Join(parts, ", ")
}

// whenText renders an RFC 3339 timestamp compactly in local time:
// "15:04" today, "Jan 2 15:04" this year, otherwise "2006-01-02".
func whenText(v any) string {
	s, _ := v.(string)
	if s == "" {
		return "-"
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	t = t.Local()
	now := time.Now()
	switch {
	case t.Year() == now.Year() && t.YearDay() == now.YearDay():
		return t.Format("15:04")
	case t.Year() == now.Year():
		return t.Format("Jan 2 15:04")
	default:
		return t.Format("2006-01-02")
	}
}

// str returns m[key] as a string ("" when missing or null).
func str(m map[string]any, key string) string {
	switch v := m[key].(type) {
	case string:
		return v
	case nil:
		return ""
	case float64:
		if v == float64(int64(v)) {
			return fmt.Sprintf("%d", int64(v))
		}
		return fmt.Sprintf("%g", v)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// obj returns m[key] as an object (nil when missing).
func obj(m map[string]any, key string) map[string]any {
	o, _ := m[key].(map[string]any)
	return o
}

// list returns m[key] as a list of objects.
func list(m map[string]any, key string) []map[string]any {
	raw, _ := m[key].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		if o, ok := r.(map[string]any); ok {
			out = append(out, o)
		}
	}
	return out
}

// countOf returns "1 thread" / "2 threads".
func countOf(n int, noun string) string {
	if n != 1 && strings.HasSuffix(noun, "y") && !strings.HasSuffix(noun, "ey") {
		return fmt.Sprintf("%d %sies", n, strings.TrimSuffix(noun, "y"))
	}
	return fmt.Sprintf("%d %s%s", n, noun, plural(n))
}

// DescribeError turns an error into what a person should read: the Engine's
// own message instead of raw HTTP or GraphQL envelopes, plus a hint when the
// fix is known. The first line says what failed.
func DescribeError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	status := outputErrorStatus(err, msg)
	msg = outputCleanEngineError(msg, status)
	hint := outputErrorHint(err, msg, status)
	msg = outputFormatErrorHeadline(msg)

	out := "Error: " + msg
	if hint != "" {
		out += "\n  " + hint
	}
	return out
}

func outputErrorStatus(err error, msg string) int {
	var httpErr *httpError
	if errors.As(err, &httpErr) {
		return httpErr.Status
	}
	if i := strings.Index(msg, "Engine HTTP "); i >= 0 {
		var status int
		fmt.Sscanf(msg[i:], "Engine HTTP %d:", &status)
		return status
	}
	return 0
}

func outputCleanEngineError(msg string, status int) string {
	if i := strings.Index(msg, "Engine HTTP "); i >= 0 {
		prefix := msg[:i]
		body := msg[i:]
		if j := strings.Index(body, ": "); j >= 0 {
			body = body[j+2:]
		}
		msg = prefix + engineMessage(body, status)
	}
	msg = strings.TrimPrefix(msg, "GraphQL: ")
	if status == 404 && !strings.Contains(strings.ToLower(msg), "not found") {
		msg += " (not found)"
	}
	return msg
}

func outputErrorHint(err error, msg string, status int) string {
	hint := ""
	switch status {
	case 401:
		hint = "Sign in with `threadify login`, or check THREADIFY_API_KEY."
	case 403:
		hint = "Your key is signed in but lacks permission for this. Ask an admin, or use a key with the right role."
	case 429:
		hint = "The Engine is rate limiting this key. Wait a moment and try again."
	}
	var opErr *net.OpError
	var urlErr *url.Error
	if errors.As(err, &opErr) || (errors.As(err, &urlErr) && strings.Contains(msg, "connection refused")) {
		hint = "Can't reach the Engine. Check the URL with `threadify config show`, or pass --api-url."
	}
	return hint
}

func outputFormatErrorHeadline(msg string) string {
	msg = strings.TrimSpace(msg)
	// Engine error codes such as "authentication_required" read as words.
	if !strings.ContainsAny(msg, " \n") && strings.Contains(msg, "_") && strings.ToLower(msg) == msg {
		msg = strings.ReplaceAll(msg, "_", " ")
	}
	if msg != "" {
		msg = strings.ToUpper(msg[:1]) + msg[1:]
	}
	return msg
}

// engineMessage pulls a readable message out of an Engine error body such as
// {"message":"Rulebook is not valid","errors":["TypeError: ..."]}.
func engineMessage(body string, status int) string {
	body = strings.TrimSpace(body)
	var env struct {
		Message string            `json:"message"`
		Error   string            `json:"error"`
		Errors  []json.RawMessage `json:"errors"`
	}
	if json.Unmarshal([]byte(body), &env) != nil {
		if body == "" {
			return fmt.Sprintf("Engine returned HTTP %d", status)
		}
		return body
	}
	main := env.Message
	if main == "" {
		main = env.Error
	}
	details := outputEngineErrorDetails(env.Errors)
	switch {
	case main != "" && len(details) > 0:
		return main + "\n  " + strings.Join(details, "\n  ")
	case main != "":
		return main
	case len(details) > 0:
		return strings.Join(details, "\n  ")
	default:
		return fmt.Sprintf("Engine returned HTTP %d", status)
	}
}

func outputEngineErrorDetails(rawErrors []json.RawMessage) []string {
	var details []string
	for _, raw := range rawErrors {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			details = append(details, cleanEngineDetail(s))
			continue
		}
		var o struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &o) == nil && o.Message != "" {
			details = append(details, cleanEngineDetail(o.Message))
		}
	}
	return details
}

// cleanEngineDetail drops JavaScript exception prefixes like "TypeError: ".
func cleanEngineDetail(s string) string {
	for _, p := range []string{"TypeError: ", "Error: ", "ReferenceError: ", "SyntaxError: ", "RangeError: "} {
		s = strings.TrimPrefix(s, p)
	}
	return strings.TrimSpace(s)
}

// relPath shows p relative to the working directory when it is inside it.
func relPath(p string) string {
	if p == "" {
		return p
	}
	wd, err := os.Getwd()
	if err != nil {
		return p
	}
	if r, err := filepath.Rel(wd, p); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return p
}

// editorFile is one line of an editor-setup summary.
type editorFile struct {
	path, note string
}

// printEditorSetup prints the outcome of an explicit `setup` / types refresh.
func printEditorSetup(w io.Writer, pkg string, files []editorFile) {
	fmt.Fprintf(w, "Editor types ready for %s\n", pkg)
	rows := make([][]string, 0, len(files))
	for _, f := range files {
		if f.path == "" {
			continue
		}
		rows = append(rows, []string{"  " + relPath(f.path), f.note})
	}
	writeTable(w, nil, rows)
}

// shellArg quotes s only when a shell would need it.
func shellArg(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t'\"$`\\!*?[]{}()<>|&;#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// errorText is DescribeError without the leading "Error: ", for errors shown
// inline next to the item they belong to.
func errorText(err error) string {
	return strings.TrimPrefix(DescribeError(err), "Error: ")
}

// syncPreviewRow is one file in a folder-sync preview.
type syncPreviewRow struct {
	name, action, status, note string
	from, to                   int
}

// printSyncPreview lists what a folder sync would do, one line per file:
//
//	refunds    new: v1 as draft
//	payments   v3 → v4 (draft)
//	fraud      up to date (v2 live)
func printSyncPreview(out io.Writer, noun, dir, engine string, rows []syncPreviewRow) {
	header := fmt.Sprintf("%s in %s", countOf(len(rows), noun), relPath(dir))
	if engine != "" {
		header += ", syncing to " + engine
	}
	fmt.Fprintln(out, header)
	table := make([][]string, 0, len(rows))
	for _, r := range rows {
		table = append(table, []string{"  " + r.name, outputSyncPreviewChange(r)})
	}
	writeTable(out, nil, table)
}

func outputSyncPreviewChange(r syncPreviewRow) string {
	var change string
	switch r.action {
	case syncNew:
		change = fmt.Sprintf("new: v%d as %s", r.to, r.status)
	case syncUpdate:
		change = fmt.Sprintf("v%d → v%d (%s)", r.from, r.to, r.status)
	case syncPublish:
		change = fmt.Sprintf("publish v%d", r.to)
	case syncUnchanged:
		change = fmt.Sprintf("up to date (v%d %s)", r.to, r.status)
	case syncConflict:
		if r.note != "" {
			return "conflict: " + r.note
		}
		return fmt.Sprintf("conflict: changed on the Engine (v%d → v%d)", r.from, r.to)
	}
	if r.note != "" {
		change += " (" + r.note + ")"
	}
	return change
}
