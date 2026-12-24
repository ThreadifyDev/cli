package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
)

var renderGenericHandlers = map[string]func(io.Writer, map[string]any) error{
	"whoami ":          renderWhoami,
	"threads list":     func(w io.Writer, m map[string]any) error { return renderThreadList(w, obj(m, "threads")) },
	"threads find":     func(w io.Writer, m map[string]any) error { return renderThreadList(w, obj(m, "threadsByRef")) },
	"threads get":      func(w io.Writer, m map[string]any) error { return renderThread(w, obj(m, "thread")) },
	"threads verify":   func(w io.Writer, m map[string]any) error { return renderVerify(w, obj(m, "verifyThreadIntegrity")) },
	"threads resolve":  renderThreadResolve,
	"threads start":           renderThreadStart,
	"threads add-refs":        renderThreadAddRefs,
	"threads attach-rulebook": renderThreadAttachRulebook,
	"threads close":           renderThreadClose,
	"rulebooks list":   func(w io.Writer, m map[string]any) error { return renderRulebookList(w, obj(m, "rulebooks")) },
	"rulebooks get":    func(w io.Writer, m map[string]any) error { return renderRulebook(w, obj(m, "rulebook")) },
	"rulebooks versions": func(w io.Writer, m map[string]any) error {
		return renderRulebookVersions(w, obj(m, "rulebookVersions"))
	},
	"profiles list":    func(w io.Writer, m map[string]any) error { return renderProfileList(w, obj(m, "entityProfilesByType")) },
	"profiles get":     func(w io.Writer, m map[string]any) error { return renderProfile(w, obj(m, "entityProfile")) },
	"profiles history": renderProfileHistory,
}

// renderGeneric prints the readable form of a generic command's result.
// --json prints the raw result instead (see Run).
func renderGeneric(w io.Writer, group, action string, raw json.RawMessage) error {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		_, err := w.Write(append(raw, '\n'))
		return err
	}
	if fn, ok := renderGenericHandlers[group+" "+action]; ok {
		return fn(w, m)
	}
	return renderFallback(w, m)
}

func renderThreadResolve(w io.Writer, m map[string]any) error {
	line := "Thread " + str(m, "threadId")
	if label := str(m, "label"); label != "" {
		line += "  " + label
	}
	fmt.Fprintln(w, line)
	if refs := refsText(m["refs"]); refs != "-" {
		fmt.Fprintf(w, "  refs  %s\n", refs)
	}
	return nil
}

func renderThreadStart(w io.Writer, m map[string]any) error {
	fmt.Fprintf(w, "Started thread %s\n", str(m, "threadId"))
	return nil
}

func renderThreadAddRefs(w io.Writer, m map[string]any) error {
	fmt.Fprintf(w, "%s on thread %s\n", strings.TrimSpace(str(m, "message")), shortID(str(m, "threadId")))
	return nil
}

func renderThreadAttachRulebook(w io.Writer, m map[string]any) error {
	if msg := strings.TrimSpace(str(m, "message")); msg != "" {
		fmt.Fprintf(w, "%s on thread %s\n", msg, shortID(str(m, "threadId")))
		return nil
	}
	fmt.Fprintf(w, "Attached rulebook %s@%v on thread %s\n", str(m, "rulebookName"), m["rulebookVersion"], shortID(str(m, "threadId")))
	return nil
}

func renderThreadClose(w io.Writer, m map[string]any) error {
	// The gRPC CloseThread fallback replies with status "success" instead of the thread status.
	if s := str(m, "status"); s != "" && s != "success" {
		fmt.Fprintf(w, "Closed thread %s as %s\n", str(m, "threadId"), s)
	} else {
		fmt.Fprintf(w, "Closed thread %s\n", str(m, "threadId"))
	}
	return nil
}

func renderProfileHistory(w io.Writer, m map[string]any) error {
	h := obj(m, "entityProfileHistory")
	fmt.Fprintln(w, countOf(int(num(h, "totalCount")), "thread"))
	return writeThreadRows(w, list(h, "threads"), false)
}

func num(m map[string]any, key string) float64 {
	f, _ := m[key].(float64)
	return f
}

func renderWhoami(w io.Writer, m map[string]any) error {
	u := obj(m, "user")
	name, kind := renderWhoamiIdentity(u)
	fmt.Fprintf(w, "Signed in as %s (%s)\n", name, kind)
	rows := [][]string{}
	if team := obj(u, "team"); team != nil {
		rows = append(rows, []string{"  Team", fmt.Sprintf("%s (%s)", str(team, "slug"), str(team, "name"))})
	}
	if roles := renderWhoamiRoles(u); roles != "" {
		rows = append(rows, []string{"  Roles", roles})
	}
	rows = append(rows, []string{"  Engine", str(m, "api_url")})
	if src := str(m, "local_credential_source"); src != "" {
		rows = append(rows, []string{"  Key from", src})
	}
	exp := "never"
	if e := str(m, "expires_at"); e != "" {
		exp = whenText(e)
	}
	rows = append(rows, []string{"  Expires", exp})
	writeTable(w, nil, rows)
	if perms, ok := u["permissions"].([]any); ok {
		fmt.Fprintf(w, "  %s (see --json)\n", countOf(len(perms), "permission"))
	}
	return nil
}

func renderWhoamiIdentity(u map[string]any) (string, string) {
	name := str(u, "full_name")
	if name == "" {
		name = str(u, "email")
	}
	kind := strings.ReplaceAll(str(u, "principal_type"), "_", " ")
	if email := str(u, "email"); email != "" && email != name {
		name += " <" + email + ">"
	}
	return name, kind
}

func renderWhoamiRoles(u map[string]any) string {
	roles, ok := u["roles"].([]any)
	if !ok || len(roles) == 0 {
		return ""
	}
	parts := make([]string, 0, len(roles))
	for _, r := range roles {
		parts = append(parts, fmt.Sprint(r))
	}
	return strings.Join(parts, ", ")
}

func renderThreadList(w io.Writer, page map[string]any) error {
	threads := list(page, "threads")
	total := int(num(page, "totalCount"))
	if total == 0 {
		fmt.Fprintln(w, "No threads found.")
		return nil
	}
	head := countOf(total, "thread")
	if len(threads) < total {
		head += fmt.Sprintf(" (showing %d)", len(threads))
	}
	fmt.Fprintln(w, head)
	return writeThreadRows(w, threads, true)
}

func writeThreadRows(w io.Writer, threads []map[string]any, withRefs bool) error {
	rows := make([][]string, 0, len(threads))
	for _, t := range threads {
		r := []string{"  " + shortID(str(t, "id")), orDash(str(t, "label")), orDash(str(t, "status"))}
		if withRefs {
			r = append(r, refsText(t["refs"]))
		}
		rows = append(rows, r)
	}
	writeTable(w, nil, rows)
	return nil
}

func renderThread(w io.Writer, t map[string]any) error {
	if t == nil {
		fmt.Fprintln(w, "Thread not found.")
		return nil
	}
	fmt.Fprintf(w, "%s  %s\n", orDash(str(t, "label")), str(t, "status"))
	rows := [][]string{{"  ID", str(t, "id")}}
	if rbs := formatThreadRulebooksSummary(list(t, "rulebooks")); rbs != "" {
		rows = append(rows, []string{"  Rulebooks", rbs})
	}
	rows = append(rows, []string{"  Refs", refsText(t["refs"])})
	if tags := tagsText(t["tags"]); tags != "" {
		rows = append(rows, []string{"  Tags", tags})
	}
	rows = append(rows, []string{"  Started", whenText(t["startedAt"])})
	if c := str(t, "completedAt"); c != "" {
		rows = append(rows, []string{"  Ended", whenText(c)})
	}
	writeTable(w, nil, rows)
	return nil
}

func formatThreadRulebooksSummary(items []map[string]any) string {
	if len(items) == 0 {
		return ""
	}
	parts := make([]string, 0, len(items))
	for _, rb := range items {
		label := str(rb, "rulebookName")
		if v := int(num(rb, "rulebookVersion")); v > 0 {
			label = fmt.Sprintf("%s@v%d", label, v)
		}
		stage := str(rb, "stage")
		step := str(rb, "attachedAtStep")
		if stage == "midflight" && step != "" {
			label += fmt.Sprintf(" (from %s)", step)
		} else if stage == "midflight" {
			label += " (midflight)"
		}
		parts = append(parts, label)
	}
	return strings.Join(parts, ", ")
}

func renderVerify(w io.Writer, v map[string]any) error {
	events := int(num(v, "totalEvents"))
	if v["verified"] == true {
		fmt.Fprintf(w, "Verified: the ledger is intact (%s checked)\n", countOf(events, "event"))
		return nil
	}
	fmt.Fprintf(w, "Not verified: the ledger does not match its hashes\n")
	if b := str(v, "brokenAt"); b != "" {
		fmt.Fprintf(w, "  Broken at  %s\n", b)
	}
	if e := str(v, "error"); e != "" {
		fmt.Fprintf(w, "  Reason     %s\n", e)
	}
	return nil
}

func renderRulebookList(w io.Writer, page map[string]any) error {
	items := list(page, "items")
	if len(items) == 0 {
		fmt.Fprintln(w, "No rulebooks yet.")
		return nil
	}
	fmt.Fprintln(w, countOf(int(num(page, "totalCount")), "rulebook"))
	rows := [][]string{}
	for _, c := range items {
		rows = append(rows, []string{"  " + str(c, "name"), versionText(c), whenText(c["updatedAt"]), shortID(str(c, "id"))})
	}
	writeTable(w, nil, rows)
	return nil
}

func versionText(c map[string]any) string {
	live, latest := str(c, "liveVersion"), str(c, "latestVersion")
	switch {
	case live == "" && latest == "":
		return "-"
	case live == "":
		return "v" + latest + " draft"
	case live == latest:
		return "v" + live + " live"
	default:
		return fmt.Sprintf("v%s live, v%s latest", live, latest)
	}
}

func renderRulebook(w io.Writer, m map[string]any) error {
	rb, v := obj(m, "rulebook"), obj(m, "version")
	fmt.Fprintf(w, "%s  %s\n", str(rb, "name"), versionText(rb))
	rows := [][]string{{"  ID", str(rb, "id")}}
	if d := str(rb, "description"); d != "" {
		rows = append(rows, []string{"  About", d})
	}
	if v != nil {
		rows = append(rows, []string{"  Showing", fmt.Sprintf("v%s (%s, from %s)", str(v, "version"), str(v, "status"), orDash(str(v, "origin")))})
		if rules := list(v, "rules"); len(rules) > 0 {
			names := make([]string, 0, len(rules))
			for _, r := range rules {
				names = append(names, str(r, "name"))
			}
			rows = append(rows, []string{"  Rules", strings.Join(names, ", ")})
		}
	}
	rows = append(rows, []string{"  Updated", whenText(rb["updatedAt"])})
	writeTable(w, nil, rows)
	return nil
}

func renderRulebookVersions(w io.Writer, m map[string]any) error {
	rb := obj(m, "rulebook")
	versions := list(m, "versions")
	fmt.Fprintf(w, "%s: %s\n", str(rb, "name"), countOf(len(versions), "version"))
	rows := [][]string{}
	for _, v := range versions {
		rows = append(rows, []string{"  v" + str(v, "version"), str(v, "status"), orDash(str(v, "origin")), whenText(v["createdAt"])})
	}
	writeTable(w, nil, rows)
	return nil
}

func renderProfileList(w io.Writer, page map[string]any) error {
	items := list(page, "items")
	if len(items) == 0 {
		fmt.Fprintln(w, "No profiles found.")
		return nil
	}
	fmt.Fprintln(w, countOf(int(num(page, "totalCount")), "profile"))
	rows := [][]string{}
	for _, p := range items {
		rows = append(rows, []string{"  " + orDash(str(p, "name")), str(p, "refKey"), "active " + whenText(p["lastActiveAt"]), shortID(str(p, "id"))})
	}
	writeTable(w, nil, rows)
	return nil
}

func renderProfile(w io.Writer, p map[string]any) error {
	if p == nil {
		fmt.Fprintln(w, "Profile not found.")
		return nil
	}
	fmt.Fprintf(w, "%s  %s\n", orDash(str(p, "name")), str(p, "refKey"))
	writeTable(w, nil, [][]string{
		{"  ID", str(p, "id")},
		{"  Created", whenText(p["createdAt"])},
		{"  Last active", whenText(p["lastActiveAt"])},
	})
	return nil
}

// renderFallback prints top-level scalar fields as "key  value" lines for
// results without a dedicated layout.
func renderFallback(w io.Writer, m map[string]any) error {
	keys := make([]string, 0, len(m))
	for k, v := range m {
		switch v.(type) {
		case map[string]any, []any:
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if msg := str(m, "message"); msg != "" {
		fmt.Fprintln(w, msg)
	}
	rows := [][]string{}
	for _, k := range keys {
		if k == "message" || str(m, k) == "" {
			continue
		}
		rows = append(rows, []string{"  " + k, str(m, k)})
	}
	if len(rows) == 0 && str(m, "message") == "" {
		fmt.Fprintln(w, "Done.")
		return nil
	}
	writeTable(w, nil, rows)
	return nil
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func tagsText(v any) string {
	raw, _ := v.([]any)
	parts := make([]string, 0, len(raw))
	for _, t := range raw {
		parts = append(parts, fmt.Sprint(t))
	}
	return strings.Join(parts, ", ")
}

// renderConfig prints the saved CLI config and what commands will actually use.
func renderConfig(w io.Writer, cfg configuration) {
	url, urlFrom := cfg.EngineURL, "saved"
	for _, env := range []string{"THREADIFY_ENGINE_URL", "THREADIFY_API_URL"} {
		if v := os.Getenv(env); v != "" {
			url, urlFrom = v, env
		}
	}
	keyText := "not set"
	switch {
	case os.Getenv("THREADIFY_API_KEY") != "":
		keyText = "from THREADIFY_API_KEY"
	case cfg.CredentialID != "":
		keyText = "saved login"
	case cfg.APIKey != "":
		keyText = "saved key (hidden)"
	}
	if url == "" {
		url, urlFrom = "not set", ""
	}
	if urlFrom != "" && urlFrom != "saved" {
		url += "  (from " + urlFrom + ")"
	}
	rows := [][]string{{"Engine URL", url}, {"API key", keyText}}
	if !cfg.ExpiresAt.IsZero() {
		rows = append(rows, []string{"Login expires", cfg.ExpiresAt.Local().Format(time.DateTime)})
	}
	rows = append(rows, []string{"Config file", configPath()})
	writeTable(w, nil, rows)
}

var agentNames = map[string]string{"claude": "Claude Code", "codex": "Codex", "copilot": "GitHub Copilot", "cursor": "Cursor"}

func renderSkillInstall(w io.Writer, r skillInstallResult) {
	fmt.Fprintf(w, "Installed %d Threadify skills (%s scope)\n", len(r.Skills), r.Scope)
	rows := [][]string{}
	for _, i := range r.Installations {
		name := agentNames[i.Agent]
		if name == "" {
			name = i.Agent
		}
		rows = append(rows, []string{"  " + name, i.Skill, i.Status, relPath(i.Path)})
	}
	writeTable(w, nil, rows)
}
