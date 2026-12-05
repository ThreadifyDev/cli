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
	ContractName    string            `json:"contractName,omitempty"`
	ContractVersion int               `json:"contractVersion,omitempty"`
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

func runThreadsDelete(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	f := flag.NewFlagSet("threadify threads delete", flag.ContinueOnError)
	f.SetOutput(stderr)
	var cf clientFlags
	addClientFlags(f, &cf)

	var ids stringSliceFlag
	f.Var(&ids, "id", "thread ID to delete (repeatable)")
	contract := f.String("contract", "", "filter by contract name")
	version := f.Int("version", 0, "filter by contract version (requires --contract)")
	status := f.String("status", "", "filter by thread status")
	var tags stringSliceFlag
	f.Var(&tags, "tag", "filter by tag (repeatable)")
	var refs stringSliceFlag
	f.Var(&refs, "ref", "filter by reference key=value (repeatable)")
	refKey := f.String("ref-key", "", "filter by reference key")
	refValue := f.String("ref-value", "", "filter by reference value")
	before := f.String("before", "", "filter by started before timestamp")
	after := f.String("after", "", "filter by started after timestamp")
	completedBefore := f.String("completed-before", "", "filter by completed before timestamp")
	completedAfter := f.String("completed-after", "", "filter by completed after timestamp")
	team := f.String("team", "", "filter by team ID or slug")
	includeRunning := f.Bool("include-running", false, "also cancel and delete running threads")
	dryRun := f.Bool("dry-run", false, "preview matching threads without deleting")
	all := f.Bool("all", false, "delete all matching threads with an empty filter")
	yes := f.Bool("yes", false, "confirm deletion without prompting")

	const deleteFlags = "id contract version status tag ref ref-key ref-value before after completed-before completed-after team include-running dry-run all yes"
	f.Usage = func() {
		writeCommandUsage(stderr, "threads", "delete", f, deleteFlags)
	}
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; use named flags", f.Arg(0))
	}
	if cf.timeout <= 0 || *version < 0 {
		return fmt.Errorf("timeout must be positive and version nonnegative")
	}
	if *version > 0 && *contract == "" {
		return fmt.Errorf("--version requires --contract")
	}

	hasFilter := *contract != "" || *version > 0 || *status != "" ||
		len(tags) > 0 || len(refs) > 0 || *refKey != "" || *refValue != "" ||
		*before != "" || *after != "" || *completedBefore != "" || *completedAfter != "" || *team != ""

	if len(ids) == 0 && !hasFilter && !*all {
		return fmt.Errorf("specify --id, at least one filter flag, or --all")
	}
	if len(ids) > 0 && (hasFilter || *all) {
		return fmt.Errorf("cannot combine --id with filter flags or --all")
	}

	var refMap map[string]string
	if len(refs) > 0 {
		refMap = make(map[string]string, len(refs))
		for _, raw := range refs {
			parts := strings.SplitN(raw, "=", 2)
			if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" {
				return fmt.Errorf("invalid --ref %q: expected key=value with non-empty key", raw)
			}
			refMap[parts[0]] = parts[1]
		}
	}

	c, err := resolveClient(cf)
	if err != nil {
		return err
	}

	payload := deleteThreadsPayload{
		IncludeRunning: *includeRunning,
		DryRun:         true,
	}
	if len(ids) > 0 {
		payload.IDs = []string(ids)
	} else {
		payload.Filter = &deleteThreadsFilter{
			ContractName:    *contract,
			ContractVersion: *version,
			Status:          *status,
			Tags:            []string(tags),
			Refs:            refMap,
			RefKey:          *refKey,
			RefValue:        *refValue,
			StartedAfter:    *after,
			StartedBefore:   *before,
			CompletedAfter:  *completedAfter,
			CompletedBefore: *completedBefore,
			Team:            *team,
		}
	}

	preview, err := postThreadsDelete(ctx, c, payload)
	if err != nil {
		return err
	}
	if *dryRun || preview.Remaining == 0 {
		return encodeJSON(out, preview)
	}

	if !*yes {
		if err := confirmThreadsDelete(in, stderr, preview, *all && !hasFilter, *includeRunning); err != nil {
			return err
		}
	}

	payload.DryRun = false
	var summary deleteThreadsResponse
	first := true
	for {
		batch, err := postThreadsDelete(ctx, c, payload)
		if err != nil {
			if summary.Deleted > 0 {
				return fmt.Errorf("deleted %d thread(s) before the error: %w", summary.Deleted, err)
			}
			return err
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
	return encodeJSON(out, summary)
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

	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && err != io.EOF {
		return err
	}
	answer := strings.TrimSpace(line)
	if requireTyped {
		if answer != "delete" && answer != strconv.Itoa(preview.Remaining) {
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
