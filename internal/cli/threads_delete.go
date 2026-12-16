package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type deleteThreadsFilter struct {
	RulebookName    string            `json:"rulebookName,omitempty"`
	RulebookVersion int               `json:"rulebookVersion,omitempty"`
	Status          string            `json:"status,omitempty"`
	Tags            []string          `json:"tags,omitempty"`
	Refs            map[string]string `json:"refs,omitempty"`
	RefKey          string            `json:"refKey,omitempty"`
	RefValue        string            `json:"refValue,omitempty"`
	StartedAfter    string            `json:"startedAfter,omitempty"`
	StartedBefore   string            `json:"startedBefore,omitempty"`
	CompletedAfter  string            `json:"completedAfter,omitempty"`
	CompletedBefore string            `json:"completedBefore,omitempty"`
	Team            string            `json:"team,omitempty"`
}

type deleteThreadsPayload struct {
	IDs            []string             `json:"ids,omitempty"`
	Filter         *deleteThreadsFilter `json:"filter,omitempty"`
	IncludeRunning bool                 `json:"includeRunning"`
	DryRun         bool                 `json:"dryRun"`
}

type deleteThreadsResponse struct {
	Matched        int `json:"matched"`
	Running        int `json:"running,omitempty"`
	Deleted        int `json:"deleted"`
	DeletedRunning int `json:"deletedRunning"`
	SkippedRunning int `json:"skippedRunning"`
	Remaining      int `json:"remaining"`
}

type threadsDeleteOpts struct {
	cf              clientFlags
	ids             stringSliceFlag
	rulebook        string
	version         int
	status          string
	tags            stringSliceFlag
	refs            stringSliceFlag
	refKey          string
	refValue        string
	before          string
	after           string
	completedBefore string
	completedAfter  string
	team            string
	includeRunning  bool
	dryRun          bool
	all             bool
	yes             bool
}

func runThreadsDelete(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	opts, showedHelp, err := threadsDeleteParseFlags(args, stderr)
	if err != nil || showedHelp {
		return err
	}
	payload, hasFilter, err := threadsDeleteBuildPayload(opts)
	if err != nil {
		return err
	}
	c, err := resolveClient(opts.cf)
	if err != nil {
		return err
	}
	return threadsDeleteRun(ctx, c, payload, opts, hasFilter, in, out, stderr)
}

func threadsDeleteParseFlags(args []string, stderr io.Writer) (threadsDeleteOpts, bool, error) {
	f := flag.NewFlagSet("threadify threads delete", flag.ContinueOnError)
	f.SetOutput(stderr)
	var o threadsDeleteOpts
	addClientFlags(f, &o.cf)
	f.Var(&o.ids, "id", "thread ID to delete (repeatable)")
	f.StringVar(&o.rulebook, "rulebook", "", "filter by rulebook name")
	f.IntVar(&o.version, "version", 0, "filter by rulebook version (requires --rulebook)")
	f.StringVar(&o.status, "status", "", "filter by thread status")
	f.Var(&o.tags, "tag", "filter by tag (repeatable)")
	f.Var(&o.refs, "ref", "filter by reference key=value (repeatable)")
	f.StringVar(&o.refKey, "ref-key", "", "filter by reference key")
	f.StringVar(&o.refValue, "ref-value", "", "filter by reference value")
	f.StringVar(&o.before, "before", "", "filter by started before timestamp")
	f.StringVar(&o.after, "after", "", "filter by started after timestamp")
	f.StringVar(&o.completedBefore, "completed-before", "", "filter by completed before timestamp")
	f.StringVar(&o.completedAfter, "completed-after", "", "filter by completed after timestamp")
	f.StringVar(&o.team, "team", "", "filter by team ID or slug")
	f.BoolVar(&o.includeRunning, "include-running", false, "also cancel and delete running threads")
	f.BoolVar(&o.dryRun, "dry-run", false, "preview matching threads without deleting")
	f.BoolVar(&o.all, "all", false, "delete all matching threads with an empty filter")
	f.BoolVar(&o.yes, "yes", false, "confirm deletion without prompting")

	const deleteFlags = "id rulebook version status tag ref ref-key ref-value before after completed-before completed-after team include-running dry-run all yes"
	f.Usage = func() {
		writeCommandUsage(stderr, "threads", "delete", f, deleteFlags)
	}
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return o, true, nil
		}
		return o, false, err
	}
	if f.NArg() > 0 {
		return o, false, fmt.Errorf("unexpected argument %q; use named flags", f.Arg(0))
	}
	if o.cf.timeout <= 0 || o.version < 0 {
		return o, false, fmt.Errorf("timeout must be positive and version nonnegative")
	}
	if o.version > 0 && o.rulebook == "" {
		return o, false, fmt.Errorf("--version requires --rulebook")
	}
	return o, false, nil
}

func threadsDeleteHasFilter(o threadsDeleteOpts) bool {
	if o.version > 0 || len(o.tags) > 0 || len(o.refs) > 0 {
		return true
	}
	for _, v := range []string{
		o.rulebook, o.status, o.refKey, o.refValue,
		o.before, o.after, o.completedBefore, o.completedAfter, o.team,
	} {
		if v != "" {
			return true
		}
	}
	return false
}

func threadsDeleteValidateTarget(idsLen int, hasFilter, all bool) error {
	if idsLen == 0 && !hasFilter && !all {
		return fmt.Errorf("specify --id, at least one filter flag, or --all")
	}
	if idsLen > 0 && (hasFilter || all) {
		return fmt.Errorf("cannot combine --id with filter flags or --all")
	}
	return nil
}

func threadsDeleteParseRefs(rawRefs []string) (map[string]string, error) {
	if len(rawRefs) == 0 {
		return nil, nil
	}
	refMap := make(map[string]string, len(rawRefs))
	for _, raw := range rawRefs {
		parts := strings.SplitN(raw, "=", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" {
			return nil, fmt.Errorf("invalid --ref %q: expected key=value with non-empty key", raw)
		}
		refMap[parts[0]] = parts[1]
	}
	return refMap, nil
}

func threadsDeleteBuildPayload(o threadsDeleteOpts) (deleteThreadsPayload, bool, error) {
	hasFilter := threadsDeleteHasFilter(o)
	if err := threadsDeleteValidateTarget(len(o.ids), hasFilter, o.all); err != nil {
		return deleteThreadsPayload{}, false, err
	}
	refMap, err := threadsDeleteParseRefs(o.refs)
	if err != nil {
		return deleteThreadsPayload{}, false, err
	}
	payload := deleteThreadsPayload{
		IncludeRunning: o.includeRunning,
		DryRun:         true,
	}
	if len(o.ids) > 0 {
		payload.IDs = []string(o.ids)
		return payload, hasFilter, nil
	}
	payload.Filter = &deleteThreadsFilter{
		RulebookName:    o.rulebook,
		RulebookVersion: o.version,
		Status:          o.status,
		Tags:            []string(o.tags),
		Refs:            refMap,
		RefKey:          o.refKey,
		RefValue:        o.refValue,
		StartedAfter:    o.after,
		StartedBefore:   o.before,
		CompletedAfter:  o.completedAfter,
		CompletedBefore: o.completedBefore,
		Team:            o.team,
	}
	return payload, hasFilter, nil
}

func threadsDeleteRun(ctx context.Context, c client, payload deleteThreadsPayload, o threadsDeleteOpts, hasFilter bool, in io.Reader, out, stderr io.Writer) error {
	preview, err := postThreadsDelete(ctx, c, payload)
	if err != nil {
		return err
	}
	if o.dryRun || preview.Remaining == 0 {
		return encodeJSON(out, preview)
	}
	if !o.yes {
		if err := confirmThreadsDelete(in, stderr, preview, o.all && !hasFilter, o.includeRunning); err != nil {
			return err
		}
	}
	summary, err := threadsDeleteExecuteBatches(ctx, c, payload)
	if err != nil {
		return err
	}
	return encodeJSON(out, summary)
}

func threadsDeleteExecuteBatches(ctx context.Context, c client, payload deleteThreadsPayload) (deleteThreadsResponse, error) {
	payload.DryRun = false
	var summary deleteThreadsResponse
	first := true
	for {
		batch, err := postThreadsDelete(ctx, c, payload)
		if err != nil {
			if summary.Deleted > 0 {
				return deleteThreadsResponse{}, fmt.Errorf("deleted %d thread(s) before the error: %w", summary.Deleted, err)
			}
			return deleteThreadsResponse{}, err
		}
		if first {
			summary.Matched = batch.Matched
			summary.Running = batch.Running
			first = false
		}
		summary.Deleted += batch.Deleted
		summary.DeletedRunning += batch.DeletedRunning
		summary.SkippedRunning = batch.SkippedRunning
		summary.Remaining = batch.Remaining
		if batch.Remaining <= 0 || (batch.Deleted == 0 && batch.DeletedRunning == 0) {
			break
		}
	}
	return summary, nil
}

func postThreadsDelete(ctx context.Context, c client, payload deleteThreadsPayload) (deleteThreadsResponse, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return deleteThreadsResponse{}, err
	}
	raw, err := c.request(ctx, "POST", "/v1/threads/delete", "application/json", body)
	if err != nil {
		return deleteThreadsResponse{}, err
	}
	var resp deleteThreadsResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return deleteThreadsResponse{}, err
	}
	return resp, nil
}

func confirmThreadsDelete(in io.Reader, stderr io.Writer, preview deleteThreadsResponse, requireTyped bool, includeRunning bool) error {
	threadsDeleteWriteConfirmPrompt(stderr, preview, requireTyped, includeRunning)
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && err != io.EOF {
		return err
	}
	return threadsDeleteCheckAnswer(strings.TrimSpace(line), preview.Remaining, requireTyped)
}

func threadsDeleteWriteConfirmPrompt(stderr io.Writer, preview deleteThreadsResponse, requireTyped, includeRunning bool) {
	fmt.Fprintf(stderr, "Matched %d thread(s); %d eligible to delete.\n", preview.Matched, preview.Remaining)
	if includeRunning {
		if preview.Running > 0 {
			fmt.Fprintf(stderr, "Warning: %d running thread(s) will be cancelled first.\n", preview.Running)
		}
	} else if preview.SkippedRunning > 0 {
		fmt.Fprintf(stderr, "Skipped %d running thread(s) (pass --include-running to cancel and delete them).\n", preview.SkippedRunning)
	}
	if requireTyped {
		fmt.Fprintf(stderr, "Type %q or %d to confirm deletion: ", "delete", preview.Remaining)
	} else {
		fmt.Fprintf(stderr, "Delete %d thread(s)? [y/N]: ", preview.Remaining)
	}
}

func threadsDeleteCheckAnswer(answer string, remaining int, requireTyped bool) error {
	if requireTyped {
		if answer != "delete" && answer != strconv.Itoa(remaining) {
			return fmt.Errorf("deletion cancelled")
		}
		return nil
	}
	lower := strings.ToLower(answer)
	if lower != "y" && lower != "yes" {
		return fmt.Errorf("deletion cancelled")
	}
	return nil
}
