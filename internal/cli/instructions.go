package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

const instructionsHelp = `Threadify instructions commands

  threadify instructions list [--team <slug>] [--json]
  threadify instructions get <slug-or-id> [--team <slug>] [--json]
  threadify instructions create --name NAME [flags] [--json]
  threadify instructions update <slug-or-id> [flags] [--json]
  threadify instructions run <slug-or-id> [--team <slug>] [--wait] [--json]
  threadify instructions runs [slug-or-id] [--team <slug>] [--status STATUS]
                                           [--limit 20] [--offset 0] [--show-output] [--json]
  threadify instructions pause <slug-or-id> [--team <slug>] [--json]
  threadify instructions resume <slug-or-id> [--team <slug>] [--json]
  threadify instructions delete <slug-or-id> [--team <slug>] [--yes] [--json]

Create/update flags:
  --name NAME               Display name (required for create)
  --slug SLUG               URL-safe slug (lowercase, digits, hyphens)
  --description TEXT        Short description
  --mode deterministic|agent
  --handler HANDLER         review_unused_rules | process_audit | thread_analysis | custom
  --skill SKILL             process-audit | thread-analysis
  --prompt TEXT             Agent instruction prompt (or --prompt-file PATH)
  --rulebook NAME           Target rulebook (repeatable; --clear-rulebooks on update)
  --filters JSON            JSON object merged with --window-days/--min-threads/--ref-key
  --window-days N           Lookback window in days
  --min-threads N           Minimum threads before flagging unused rules
  --ref-key KEY             Cohort ref key filter
  --trigger manual|schedule|event
  --cron EXPR               5-field cron expression (for schedule triggers)
  --timezone TZ             IANA timezone (default UTC)
  --event EVENT             Event name (for event triggers, e.g. job_recovery_exhausted)
  --max-runtime-sec N       Runtime budget in seconds
  --max-turns N             Agent turn budget
  --max-cost-usd USD        Agent cost budget in USD
  --disabled                Create disabled (create only)
  --enabled true|false      Enable or disable (update only)
  --team SLUG               Team slug or ID
`

const instructionFieldsGQL = `id companyId teamId slug name description instructionText mode handler skill
  targetRulebooks filters triggerType scheduleCron timezone eventType
  maxRuntimeSec maxTurns maxCostUsd revision enabled isDefault
  lastRunAt nextRunAt createdBy createdAt updatedAt`

const instructionsListQuery = `query Instructions($team: String) {
  instructions(team: $team) {
    totalCount
    items { ` + instructionFieldsGQL + ` }
  }
}`

const instructionGetQuery = `query Instruction($id: ID, $slug: String, $team: String) {
  instruction(id: $id, slug: $slug, team: $team) { ` + instructionFieldsGQL + ` }
}`

const instructionRunsQuery = `query InstructionRuns($instructionId: ID, $team: String, $status: String, $limit: Int, $offset: Int) {
  instructionRuns(instructionId: $instructionId, team: $team, status: $status, limit: $limit, offset: $offset) {
    totalCount
    items {
      id jobName purpose instructionId instructionRevision status
      triggerType triggerEventId triggerThreadId attemptCount maxAttempts
      error output startedAt completedAt createdAt
    }
  }
}`

type instructionDTO struct {
	ID              string         `json:"id"`
	CompanyID       string         `json:"companyId"`
	TeamID          string         `json:"teamId"`
	Slug            string         `json:"slug"`
	Name            string         `json:"name"`
	Description     string         `json:"description"`
	InstructionText string         `json:"instructionText"`
	Mode            string         `json:"mode"`
	Handler         string         `json:"handler"`
	Skill           string         `json:"skill"`
	TargetRulebooks []string       `json:"targetRulebooks"`
	Filters         map[string]any `json:"filters"`
	TriggerType     string         `json:"triggerType"`
	ScheduleCron    string         `json:"scheduleCron"`
	Timezone        string         `json:"timezone"`
	EventType       string         `json:"eventType"`
	MaxRuntimeSec   int            `json:"maxRuntimeSec"`
	MaxTurns        int            `json:"maxTurns"`
	MaxCostUSD      float64        `json:"maxCostUsd"`
	Revision        int            `json:"revision"`
	Enabled         bool           `json:"enabled"`
	IsDefault       bool           `json:"isDefault"`
	LastRunAt       *string        `json:"lastRunAt,omitempty"`
	NextRunAt       *string        `json:"nextRunAt,omitempty"`
	CreatedBy       string         `json:"createdBy"`
	CreatedAt       string         `json:"createdAt"`
	UpdatedAt       string         `json:"updatedAt"`
}

type instructionRunDTO struct {
	ID                  string          `json:"id"`
	JobName             string          `json:"jobName"`
	Purpose             string          `json:"purpose"`
	InstructionID       *string         `json:"instructionId,omitempty"`
	InstructionRevision int             `json:"instructionRevision"`
	Status              string          `json:"status"`
	TriggerType         string          `json:"triggerType"`
	TriggerEventID      string          `json:"triggerEventId"`
	TriggerThreadID     *string         `json:"triggerThreadId,omitempty"`
	AttemptCount        int             `json:"attemptCount"`
	MaxAttempts         int             `json:"maxAttempts"`
	Error               *string         `json:"error,omitempty"`
	Output              json.RawMessage `json:"output,omitempty"`
	StartedAt           *string         `json:"startedAt,omitempty"`
	CompletedAt         *string         `json:"completedAt,omitempty"`
	CreatedAt           string          `json:"createdAt"`
}

func runInstructionsCommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if isHelpAction(action) {
		return writeWrappedHelp(out, instructionsHelp)
	}
	switch action {
	case "list":
		return instructionsListCmd(ctx, args, out, stderr)
	case "get":
		return instructionsGetCmd(ctx, args, out, stderr)
	case "runs":
		return instructionsRunsCmd(ctx, args, out, stderr)
	case "create", "update":
		return instructionsWriteCmd(ctx, action, args, out, stderr)
	case "run", "pause", "resume", "delete":
		return instructionsActionCmd(ctx, action, args, in, out, stderr)
	default:
		return fmt.Errorf("unknown instructions subcommand %q; run `threadify instructions help`", action)
	}
}

func newInstructionFlagSet(action string, stderr io.Writer) (*flag.FlagSet, *clientFlags, *bool, *string) {
	f := flag.NewFlagSet("threadify instructions "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	var cf clientFlags
	addClientFlags(f, &cf)
	jsonOut := f.Bool("json", false, "output JSON")
	team := f.String("team", "", "team slug or ID")
	f.Usage = func() { fmt.Fprint(stderr, instructionsHelp) }
	return f, &cf, jsonOut, team
}

func parseInstructionFlags(f *flag.FlagSet, args []string, cf *clientFlags) (bool, error) {
	reordered, err := reorderRuleFlags(f, args)
	if err != nil {
		return false, err
	}
	if err := f.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return true, nil
		}
		return false, err
	}
	if cf.timeout <= 0 {
		return false, fmt.Errorf("timeout must be positive")
	}
	return false, nil
}

func resolveInstructionTarget(ctx context.Context, c client, ref, team string) (instructionDTO, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return instructionDTO{}, fmt.Errorf("instruction slug or ID is required")
	}
	vars := map[string]any{}
	if isUUIDLike(trimmed) {
		vars["id"] = trimmed
	} else {
		vars["slug"] = trimmed
	}
	if t := strings.TrimSpace(team); t != "" {
		vars["team"] = t
	}
	raw, err := c.graphql(ctx, instructionGetQuery, vars)
	if err != nil {
		return instructionDTO{}, formatPermissionError(err)
	}
	var data struct {
		Instruction instructionDTO `json:"instruction"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return instructionDTO{}, err
	}
	return data.Instruction, nil
}

func pickSingleTarget(f *flag.FlagSet, flagVal, label string) (string, error) {
	if flagVal != "" && f.NArg() > 0 {
		return "", fmt.Errorf("pass %s either positionally or with a flag, not both", label)
	}
	if flagVal != "" {
		return strings.TrimSpace(flagVal), nil
	}
	if f.NArg() > 1 {
		return "", fmt.Errorf("unexpected argument %q", f.Arg(1))
	}
	if f.NArg() == 1 {
		return strings.TrimSpace(f.Arg(0)), nil
	}
	return "", fmt.Errorf("%s is required", label)
}

func instructionsListCmd(ctx context.Context, args []string, out, stderr io.Writer) error {
	f, cf, jsonOut, team := newInstructionFlagSet("list", stderr)
	if showedHelp, err := parseInstructionFlags(f, args, cf); err != nil || showedHelp {
		return err
	}
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; run `threadify instructions help`", f.Arg(0))
	}
	c, err := resolveClient(*cf)
	if err != nil {
		return err
	}
	vars := map[string]any{}
	if t := strings.TrimSpace(*team); t != "" {
		vars["team"] = t
	}
	raw, err := c.graphql(ctx, instructionsListQuery, vars)
	if err != nil {
		return formatPermissionError(err)
	}
	var data struct {
		Instructions struct {
			TotalCount int              `json:"totalCount"`
			Items      []instructionDTO `json:"items"`
		} `json:"instructions"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	return printInstructionsList(out, data.Instructions.Items, data.Instructions.TotalCount, *jsonOut)
}

func printInstructionsList(out io.Writer, items []instructionDTO, totalCount int, jsonOut bool) error {
	if items == nil {
		items = []instructionDTO{}
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"instructions": items, "totalCount": totalCount})
	}
	if len(items) == 0 {
		fmt.Fprintln(out, "No instructions found.")
		return nil
	}
	rows := make([][]string, 0, len(items))
	for _, it := range items {
		rows = append(rows, []string{it.Slug, it.Mode, formatInstructionTriggerText(it), instructionStateText(it.Enabled), fmt.Sprintf("v%d", it.Revision)})
	}
	writeTable(out, []string{"SLUG", "MODE", "TRIGGER", "STATE", "REV"}, rows)
	return nil
}

func instructionsGetCmd(ctx context.Context, args []string, out, stderr io.Writer) error {
	f, cf, jsonOut, team := newInstructionFlagSet("get", stderr)
	idFlag := f.String("id", "", "instruction ID")
	slugFlag := f.String("slug", "", "instruction slug")
	if showedHelp, err := parseInstructionFlags(f, args, cf); err != nil || showedHelp {
		return err
	}
	target, err := pickSingleTarget(f, firstNonEmpty(*idFlag, *slugFlag), "instruction slug or ID")
	if err != nil {
		return err
	}
	c, err := resolveClient(*cf)
	if err != nil {
		return err
	}
	item, err := resolveInstructionTarget(ctx, c, target, *team)
	if err != nil {
		return err
	}
	if *jsonOut {
		return encodeJSON(out, map[string]any{"instruction": item})
	}
	printInstructionDetail(out, item)
	return nil
}

func instructionStateText(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "paused"
}

func formatInstructionTriggerText(it instructionDTO) string {
	switch it.TriggerType {
	case "schedule":
		if it.ScheduleCron != "" {
			return "schedule: " + it.ScheduleCron
		}
		return "schedule"
	case "event":
		if it.EventType != "" {
			return "event: " + it.EventType
		}
		return "event"
	default:
		return "manual"
	}
}

func printInstructionDetail(out io.Writer, it instructionDTO) {
	fmt.Fprintf(out, "%s (%s) · %s · rev %d\n", it.Name, it.Slug, instructionStateText(it.Enabled), it.Revision)
	targets := "-"
	if len(it.TargetRulebooks) > 0 {
		targets = strings.Join(it.TargetRulebooks, ", ")
	}
	filters := "{}"
	if len(it.Filters) > 0 {
		if b, err := json.Marshal(it.Filters); err == nil {
			filters = string(b)
		}
	}
	rows := [][]string{
		{"  ID", it.ID},
		{"  Team", it.TeamID},
		{"  Mode", it.Mode},
		{"  Handler", orDash(it.Handler)},
		{"  Skill", orDash(it.Skill)},
		{"  Trigger", formatInstructionTriggerText(it) + " (" + it.Timezone + ")"},
		{"  Targets", targets},
		{"  Filters", filters},
		{"  Budgets", fmt.Sprintf("%ds, %d turns, $%.2f", it.MaxRuntimeSec, it.MaxTurns, it.MaxCostUSD)},
		{"  Last run", whenText(derefStrPtr(it.LastRunAt))},
		{"  Next run", whenText(derefStrPtr(it.NextRunAt))},
	}
	writeTable(out, nil, rows)
	if it.InstructionText != "" {
		fmt.Fprintf(out, "\nPrompt:\n  %s\n", strings.ReplaceAll(it.InstructionText, "\n", "\n  "))
	}
}

func derefStrPtr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func instructionsRunsCmd(ctx context.Context, args []string, out, stderr io.Writer) error {
	f, cf, jsonOut, team := newInstructionFlagSet("runs", stderr)
	instFlag := f.String("instruction", "", "instruction slug or ID")
	status := f.String("status", "", "filter by run status")
	limit := f.Int("limit", 20, "max runs to return")
	offset := f.Int("offset", 0, "pagination offset")
	showOutput := f.Bool("show-output", false, "include run summaries")
	if showedHelp, err := parseInstructionFlags(f, args, cf); err != nil || showedHelp {
		return err
	}
	if f.NArg() > 1 || (*instFlag != "" && f.NArg() > 0) {
		return fmt.Errorf("pass at most one instruction slug or ID")
	}
	target := strings.TrimSpace(*instFlag)
	if target == "" && f.NArg() == 1 {
		target = strings.TrimSpace(f.Arg(0))
	}
	c, err := resolveClient(*cf)
	if err != nil {
		return err
	}
	vars := buildRunsQueryVars(*team, *status, *limit, *offset)
	if err := applyRunsTargetFilter(ctx, c, target, *team, vars); err != nil {
		return err
	}
	return fetchAndPrintInstructionRuns(ctx, c, vars, *showOutput, *jsonOut, out)
}

func buildRunsQueryVars(team, status string, limit, offset int) map[string]any {
	vars := map[string]any{"limit": limit, "offset": offset}
	if t := strings.TrimSpace(team); t != "" {
		vars["team"] = t
	}
	if s := strings.TrimSpace(status); s != "" {
		vars["status"] = s
	}
	return vars
}

func applyRunsTargetFilter(ctx context.Context, c client, target, team string, vars map[string]any) error {
	if target == "" {
		return nil
	}
	if isUUIDLike(target) {
		vars["instructionId"] = target
		return nil
	}
	inst, err := resolveInstructionTarget(ctx, c, target, team)
	if err != nil {
		return err
	}
	vars["instructionId"] = inst.ID
	return nil
}

func fetchAndPrintInstructionRuns(ctx context.Context, c client, vars map[string]any, showOutput, jsonOut bool, out io.Writer) error {
	raw, err := c.graphql(ctx, instructionRunsQuery, vars)
	if err != nil {
		return formatPermissionError(err)
	}
	var data struct {
		InstructionRuns struct {
			TotalCount int                 `json:"totalCount"`
			Items      []instructionRunDTO `json:"items"`
		} `json:"instructionRuns"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	items := data.InstructionRuns.Items
	if items == nil {
		items = []instructionRunDTO{}
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"runs": items, "totalCount": data.InstructionRuns.TotalCount})
	}
	if len(items) == 0 {
		fmt.Fprintln(out, "No instruction runs found.")
		return nil
	}
	printInstructionRunsTable(out, items, showOutput)
	return nil
}

func printInstructionRunsTable(out io.Writer, items []instructionRunDTO, showOutput bool) {
	rows := make([][]string, 0, len(items))
	for _, r := range items {
		name := strings.TrimPrefix(r.JobName, "instruction:")
		rows = append(rows, []string{shortID(r.ID), name, r.Status, r.TriggerType, whenText(r.CreatedAt)})
	}
	writeTable(out, []string{"ID", "INSTRUCTION", "STATUS", "TRIGGER", "CREATED"}, rows)
	if !showOutput {
		return
	}
	for _, r := range items {
		fmt.Fprintf(out, "\n[%s] %s (%s)\n", shortID(r.ID), strings.TrimPrefix(r.JobName, "instruction:"), r.Status)
		printRunOutcomeSummary(out, r)
	}
}
