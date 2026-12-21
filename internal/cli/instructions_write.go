package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	defaultInstructionWaitTimeout = 3 * time.Minute
	instructionPollInterval       = 500 * time.Millisecond
)

type instructionWriteFlags struct {
	name           string
	slug           string
	description    string
	mode           string
	handler        string
	skill          string
	prompt         string
	promptFile     string
	rulebooks      stringSliceFlag
	clearRulebooks bool
	filtersJSON    string
	windowDays     int
	minThreads     int
	refKey         string
	trigger        string
	cron           string
	timezone       string
	eventType      string
	maxRuntimeSec  int
	maxTurns       int
	maxCostUSD     float64
	disabled       bool
	enabledStr     string
}

func registerInstructionWriteFlags(f *flag.FlagSet, action string, w *instructionWriteFlags) {
	f.StringVar(&w.name, "name", "", "instruction display name")
	f.StringVar(&w.slug, "slug", "", "URL-safe slug")
	f.StringVar(&w.description, "description", "", "description")
	f.StringVar(&w.mode, "mode", "", "deterministic or agent")
	f.StringVar(&w.handler, "handler", "", "review_unused_rules | process_audit | thread_analysis | custom")
	f.StringVar(&w.skill, "skill", "", "process-audit or thread-analysis")
	f.StringVar(&w.prompt, "prompt", "", "instruction prompt text")
	f.StringVar(&w.promptFile, "prompt-file", "", "read instruction prompt from file")
	f.Var(&w.rulebooks, "rulebook", "target rulebook name (repeatable)")
	f.StringVar(&w.filtersJSON, "filters", "", "filters JSON object")
	f.IntVar(&w.windowDays, "window-days", 0, "filters.windowDays")
	f.IntVar(&w.minThreads, "min-threads", 0, "filters.minThreads")
	f.StringVar(&w.refKey, "ref-key", "", "filters.refKey")
	f.StringVar(&w.trigger, "trigger", "", "manual, schedule, or event")
	f.StringVar(&w.cron, "cron", "", "5-field cron expression")
	f.StringVar(&w.timezone, "timezone", "", "IANA timezone")
	f.StringVar(&w.eventType, "event", "", "event type")
	f.IntVar(&w.maxRuntimeSec, "max-runtime-sec", 0, "max runtime in seconds")
	f.IntVar(&w.maxTurns, "max-turns", 0, "max agent turns")
	f.Float64Var(&w.maxCostUSD, "max-cost-usd", 0, "max agent cost USD")
	if action == "create" {
		f.BoolVar(&w.disabled, "disabled", false, "create instruction paused")
		return
	}
	f.BoolVar(&w.clearRulebooks, "clear-rulebooks", false, "clear target rulebooks")
	f.StringVar(&w.enabledStr, "enabled", "", "enable or disable (true|false)")
}

func instructionsWriteCmd(ctx context.Context, action string, args []string, out, stderr io.Writer) error {
	f, cf, jsonOut, team := newInstructionFlagSet(action, stderr)
	var w instructionWriteFlags
	registerInstructionWriteFlags(f, action, &w)
	if showedHelp, err := parseInstructionFlags(f, args, cf); err != nil || showedHelp {
		return err
	}
	seen := collectVisitedFlags(f)
	c, err := resolveClient(*cf)
	if err != nil {
		return err
	}
	if action == "create" {
		return runInstructionCreate(ctx, c, f, w, seen, *team, *jsonOut, out)
	}
	return runInstructionUpdate(ctx, c, f, w, seen, *team, *jsonOut, out)
}

func collectVisitedFlags(f *flag.FlagSet) map[string]bool {
	seen := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { seen[fl.Name] = true })
	return seen
}

func runInstructionCreate(ctx context.Context, c client, f *flag.FlagSet, w instructionWriteFlags, seen map[string]bool, team string, jsonOut bool, out io.Writer) error {
	if w.name == "" && f.NArg() == 1 {
		w.name = strings.TrimSpace(f.Arg(0))
		seen["name"] = true
	} else if f.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; run `threadify instructions help`", f.Arg(0))
	}
	if strings.TrimSpace(w.name) == "" {
		return fmt.Errorf("--name is required")
	}
	payload, err := buildInstructionPayload("create", w, seen, team)
	if err != nil {
		return err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	raw, err := c.request(ctx, "POST", "/v1/instructions", "application/json", body)
	if err != nil {
		return formatPermissionError(err)
	}
	return printSingleInstructionResult(out, raw, "Created", jsonOut, true)
}

func runInstructionUpdate(ctx context.Context, c client, f *flag.FlagSet, w instructionWriteFlags, seen map[string]bool, team string, jsonOut bool, out io.Writer) error {
	if f.NArg() != 1 {
		return fmt.Errorf("update requires one instruction slug or ID")
	}
	payload, err := buildInstructionPayload("update", w, seen, "")
	if err != nil {
		return err
	}
	if len(payload) == 0 {
		return fmt.Errorf("provide at least one field to update")
	}
	targetID, err := resolveInstructionID(ctx, c, f.Arg(0), team)
	if err != nil {
		return err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	raw, err := c.request(ctx, "PUT", "/v1/instructions/"+url.PathEscape(targetID), "application/json", body)
	if err != nil {
		return formatPermissionError(err)
	}
	return printSingleInstructionResult(out, raw, "Updated", jsonOut, false)
}

func buildInstructionPayload(action string, w instructionWriteFlags, seen map[string]bool, team string) (map[string]any, error) {
	payload := map[string]any{}
	if t := strings.TrimSpace(team); t != "" {
		payload["team"] = t
	}
	applyInstructionTextPayload(payload, w, seen)
	if err := applyInstructionPromptPayload(payload, w, seen); err != nil {
		return nil, err
	}
	if err := applyInstructionRulebooksAndFilters(payload, w, seen); err != nil {
		return nil, err
	}
	if err := applyInstructionScheduleAndBudgets(payload, action, w, seen); err != nil {
		return nil, err
	}
	return payload, nil
}

func applyInstructionTextPayload(payload map[string]any, w instructionWriteFlags, seen map[string]bool) {
	for _, pair := range []struct {
		flag, key, val string
	}{
		{"name", "name", w.name},
		{"slug", "slug", w.slug},
		{"description", "description", w.description},
		{"mode", "mode", w.mode},
		{"handler", "handler", w.handler},
		{"skill", "skill", w.skill},
	} {
		if seen[pair.flag] {
			payload[pair.key] = pair.val
		}
	}
}

func applyInstructionPromptPayload(payload map[string]any, w instructionWriteFlags, seen map[string]bool) error {
	if seen["prompt"] && seen["prompt-file"] {
		return fmt.Errorf("choose only one of --prompt or --prompt-file")
	}
	if seen["prompt"] {
		payload["instructionText"] = w.prompt
		return nil
	}
	if !seen["prompt-file"] {
		return nil
	}
	b, err := os.ReadFile(w.promptFile)
	if err != nil {
		return fmt.Errorf("read --prompt-file: %w", err)
	}
	payload["instructionText"] = string(b)
	return nil
}

func applyInstructionRulebooksAndFilters(payload map[string]any, w instructionWriteFlags, seen map[string]bool) error {
	if w.clearRulebooks {
		payload["targetRulebooks"] = []string{}
	} else if seen["rulebook"] {
		payload["targetRulebooks"] = []string(w.rulebooks)
	}
	return applyInstructionFilters(payload, w, seen)
}

func applyInstructionFilters(payload map[string]any, w instructionWriteFlags, seen map[string]bool) error {
	if !hasAnyInstructionFilterFlag(seen) {
		return nil
	}
	filters := map[string]any{}
	if seen["filters"] && strings.TrimSpace(w.filtersJSON) != "" {
		if err := json.Unmarshal([]byte(w.filtersJSON), &filters); err != nil {
			return fmt.Errorf("--filters must be a valid JSON object: %w", err)
		}
	}
	if seen["window-days"] {
		filters["windowDays"] = w.windowDays
	}
	if seen["min-threads"] {
		filters["minThreads"] = w.minThreads
	}
	if seen["ref-key"] {
		filters["refKey"] = w.refKey
	}
	payload["filters"] = filters
	return nil
}

func hasAnyInstructionFilterFlag(seen map[string]bool) bool {
	return seen["filters"] || seen["window-days"] || seen["min-threads"] || seen["ref-key"]
}

func applyInstructionScheduleAndBudgets(payload map[string]any, action string, w instructionWriteFlags, seen map[string]bool) error {
	for _, pair := range []struct {
		flag, key, val string
	}{
		{"trigger", "triggerType", w.trigger},
		{"cron", "scheduleCron", w.cron},
		{"timezone", "timezone", w.timezone},
		{"event", "eventType", w.eventType},
	} {
		if seen[pair.flag] {
			payload[pair.key] = pair.val
		}
	}
	if seen["max-runtime-sec"] {
		payload["maxRuntimeSec"] = w.maxRuntimeSec
	}
	if seen["max-turns"] {
		payload["maxTurns"] = w.maxTurns
	}
	if seen["max-cost-usd"] {
		payload["maxCostUsd"] = w.maxCostUSD
	}
	if action == "create" && w.disabled {
		payload["enabled"] = false
		return nil
	}
	if action == "update" && seen["enabled"] {
		return applyBoolStringField(payload, "enabled", w.enabledStr, "--enabled")
	}
	return nil
}

func applyBoolStringField(payload map[string]any, key, raw, flagName string) error {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1":
		payload[key] = true
	case "false", "0":
		payload[key] = false
	default:
		return fmt.Errorf("%s must be true or false", flagName)
	}
	return nil
}

func resolveInstructionID(ctx context.Context, c client, ref, team string) (string, error) {
	trimmed := strings.TrimSpace(ref)
	if isUUIDLike(trimmed) {
		return trimmed, nil
	}
	inst, err := resolveInstructionTarget(ctx, c, trimmed, team)
	if err != nil {
		return "", err
	}
	return inst.ID, nil
}

func printSingleInstructionResult(out io.Writer, raw []byte, verb string, jsonOut, showNext bool) error {
	if jsonOut {
		return printRawJSON(out, raw)
	}
	var res struct {
		Instruction instructionDTO `json:"instruction"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s instruction %s (%s, rev %d)\n", verb, res.Instruction.Slug, shortID(res.Instruction.ID), res.Instruction.Revision)
	if showNext {
		nextStep(out, "run it now", "threadify instructions run "+res.Instruction.Slug+" --wait")
	}
	return nil
}

func instructionsActionCmd(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	f, cf, jsonOut, team := newInstructionFlagSet(action, stderr)
	waitFlag := false
	yesFlag := false
	if action == "run" {
		f.BoolVar(&waitFlag, "wait", false, "wait for the run to finish and print its summary")
	}
	if action == "delete" {
		f.BoolVar(&yesFlag, "yes", false, "skip deletion confirmation prompt")
		f.BoolVar(&yesFlag, "y", false, "skip deletion confirmation prompt")
	}
	if showedHelp, err := parseInstructionFlags(f, args, cf); err != nil || showedHelp {
		return err
	}
	if f.NArg() != 1 {
		return fmt.Errorf("%s requires one instruction slug or ID", action)
	}
	c, err := resolveClient(*cf)
	if err != nil {
		return err
	}
	return dispatchInstructionAction(ctx, c, action, f.Arg(0), *team, waitFlag, yesFlag, *jsonOut, in, out)
}

func dispatchInstructionAction(ctx context.Context, c client, action, ref, team string, wait, yes, jsonOut bool, in io.Reader, out io.Writer) error {
	inst, err := resolveInstructionTarget(ctx, c, ref, team)
	if err != nil {
		return err
	}
	path := "/v1/instructions/" + url.PathEscape(inst.ID)
	switch action {
	case "run":
		return executeInstructionRun(ctx, c, inst, wait, jsonOut, out)
	case "pause", "resume":
		raw, err := c.request(ctx, "POST", path+"/"+action, "application/json", []byte("{}"))
		if err != nil {
			return formatPermissionError(err)
		}
		verb := "Paused"
		if action == "resume" {
			verb = "Resumed"
		}
		return printSingleInstructionResult(out, raw, verb, jsonOut, false)
	default:
		return executeInstructionDelete(ctx, c, inst, yes, jsonOut, in, out)
	}
}

func executeInstructionDelete(ctx context.Context, c client, inst instructionDTO, yes, jsonOut bool, in io.Reader, out io.Writer) error {
	prompt := fmt.Sprintf("Delete instruction %q (%s)?", inst.Slug, shortID(inst.ID))
	if err := confirmAction(prompt, "delete cancelled", yes, jsonOut, in, out); err != nil {
		return err
	}
	raw, err := c.request(ctx, "DELETE", "/v1/instructions/"+url.PathEscape(inst.ID), "application/json", nil)
	if err != nil {
		return formatPermissionError(err)
	}
	if jsonOut {
		return printRawJSON(out, raw)
	}
	fmt.Fprintf(out, "Deleted instruction %s (%s)\n", inst.Slug, shortID(inst.ID))
	return nil
}

func executeInstructionRun(ctx context.Context, c client, inst instructionDTO, wait, jsonOut bool, out io.Writer) error {
	raw, err := c.request(ctx, "POST", "/v1/instructions/"+url.PathEscape(inst.ID)+"/run", "application/json", []byte("{}"))
	if err != nil {
		return formatPermissionError(err)
	}
	var res struct {
		Run instructionRunDTO `json:"run"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	if !wait {
		if jsonOut {
			return encodeJSON(out, map[string]any{"run": res.Run})
		}
		fmt.Fprintf(out, "Queued instruction run %s for %s\n", shortID(res.Run.ID), inst.Slug)
		nextStep(out, "check run status", "threadify instructions runs "+inst.Slug)
		return nil
	}
	completed, err := waitForInstructionRun(ctx, c, inst.ID, res.Run.ID)
	if err != nil {
		return err
	}
	if jsonOut {
		if err := encodeJSON(out, map[string]any{"run": completed}); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(out, "Run %s %s (%s)\n", shortID(completed.ID), completed.Status, inst.Slug)
		printRunOutcomeSummary(out, completed)
	}
	if completed.Status == "failed" {
		return fmt.Errorf("instruction run %s failed: %s", shortID(completed.ID), orDash(derefStrPtr(completed.Error)))
	}
	return nil
}

func waitForInstructionRun(ctx context.Context, c client, instructionID, runID string) (instructionRunDTO, error) {
	waitLimit := defaultInstructionWaitTimeout
	if c.timeout > waitLimit {
		waitLimit = c.timeout
	}
	waitCtx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	for {
		run, done, err := pollInstructionRunOnce(waitCtx, c, instructionID, runID)
		if err != nil {
			return instructionRunDTO{}, err
		}
		if done {
			return run, nil
		}
		select {
		case <-waitCtx.Done():
			return instructionRunDTO{}, fmt.Errorf("timed out waiting for instruction run %s", shortID(runID))
		case <-time.After(instructionPollInterval):
		}
	}
}

func pollInstructionRunOnce(ctx context.Context, c client, instructionID, runID string) (instructionRunDTO, bool, error) {
	raw, err := c.graphql(ctx, instructionRunsQuery, map[string]any{"instructionId": instructionID, "limit": 10})
	if err != nil {
		return instructionRunDTO{}, false, formatPermissionError(err)
	}
	var data struct {
		InstructionRuns struct {
			Items []instructionRunDTO `json:"items"`
		} `json:"instructionRuns"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return instructionRunDTO{}, false, err
	}
	for _, item := range data.InstructionRuns.Items {
		if item.ID == runID && (item.Status == "completed" || item.Status == "failed" || item.Status == "skipped") {
			return item, true, nil
		}
	}
	return instructionRunDTO{}, false, nil
}

func printRunOutcomeSummary(out io.Writer, run instructionRunDTO) {
	if msg := strings.TrimSpace(derefStrPtr(run.Error)); msg != "" {
		fmt.Fprintf(out, "  Error: %s\n", msg)
	}
	if len(run.Output) == 0 || string(run.Output) == "null" {
		return
	}
	var parsed struct {
		Handler           string `json:"handler"`
		Summary           string `json:"summary"`
		InactiveRulebooks []struct {
			Rulebook string `json:"rulebook"`
		} `json:"inactiveRulebooks"`
		UnexercisedRules []struct {
			Rulebook string `json:"rulebook"`
			Rule     string `json:"rule"`
		} `json:"unexercisedRules"`
	}
	if err := json.Unmarshal(run.Output, &parsed); err != nil {
		return
	}
	if parsed.Summary != "" {
		fmt.Fprintf(out, "  %s\n", strings.ReplaceAll(strings.TrimSpace(parsed.Summary), "\n", "\n  "))
	}
	for _, rb := range parsed.InactiveRulebooks {
		fmt.Fprintf(out, "  inactive rulebook: %s\n", rb.Rulebook)
	}
	for _, ur := range parsed.UnexercisedRules {
		fmt.Fprintf(out, "  unexercised rule: %s (%s)\n", ur.Rule, ur.Rulebook)
	}
}
