package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
)

const maxSummaryInputBytes = 32 * 1024

type rulebookProcessSummaryRespDTO struct {
	Rulebook       rulebookRulebookDTO        `json:"rulebook"`
	ProcessSummary *rulebookProcessSummaryDTO `json:"processSummary"`
}

func (c client) ruleRunSummaryAction(ctx context.Context, opts ruleCommandFlags, in io.Reader, out io.Writer) error {
	if len(opts.pos) != 1 {
		return fmt.Errorf("usage: threadify rule summary <name> [--summary \"...\" [--source \"...\"] | --file <path> | --stdin | --remove] [--json]")
	}
	return c.ruleSummary(ctx, opts.pos[0], opts, in, out)
}

func (c client) ruleSummary(ctx context.Context, name string, opts ruleCommandFlags, in io.Reader, out io.Writer) error {
	endpoint := "/v1/rulebooks/" + url.PathEscape(name) + "/summary"
	hasText := strings.TrimSpace(opts.summaryText) != "" || strings.TrimSpace(opts.summarySource) != ""
	hasJSON := opts.summaryStdin || strings.TrimSpace(opts.summaryFile) != ""

	if opts.depRemove {
		if hasText || hasJSON {
			return errors.New("cannot combine --remove with --summary, --source, --file, or --stdin")
		}
		return c.ruleRemoveProcessSummary(ctx, endpoint, name, opts.jsonOut, out)
	}
	if !hasText && !hasJSON {
		return c.ruleShowProcessSummary(ctx, name, opts.version, opts.jsonOut, out)
	}
	payload, err := parseRuleSummaryPayload(opts, hasText, hasJSON, in)
	if err != nil {
		return err
	}
	return c.ruleSetProcessSummary(ctx, endpoint, name, payload, opts.jsonOut, out)
}

func parseRuleSummaryPayload(opts ruleCommandFlags, hasText, hasJSON bool, in io.Reader) (rulebookProcessSummaryDTO, error) {
	if hasText && hasJSON {
		return rulebookProcessSummaryDTO{}, errors.New("choose either --summary/--source or --file/--stdin, not both")
	}
	var payload rulebookProcessSummaryDTO
	if hasJSON {
		raw, err := readSummaryJSONInput(opts.summaryFile, opts.summaryStdin, in)
		if err != nil {
			return rulebookProcessSummaryDTO{}, err
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return rulebookProcessSummaryDTO{}, fmt.Errorf("invalid process summary JSON: %w", err)
		}
	} else {
		payload = rulebookProcessSummaryDTO{
			Summary:     strings.TrimSpace(opts.summaryText),
			SourceLabel: strings.TrimSpace(opts.summarySource),
		}
	}
	if strings.TrimSpace(payload.Summary) == "" {
		return rulebookProcessSummaryDTO{}, errors.New("summary text is required")
	}
	return payload, nil
}

func readSummaryJSONInput(filePath string, fromStdin bool, in io.Reader) ([]byte, error) {
	if fromStdin || strings.TrimSpace(filePath) == "-" {
		if in == nil {
			return nil, errors.New("no stdin available")
		}
		raw, err := io.ReadAll(io.LimitReader(in, maxSummaryInputBytes+1))
		if err != nil {
			return nil, fmt.Errorf("read summary from stdin: %w", err)
		}
		if len(raw) > maxSummaryInputBytes {
			return nil, fmt.Errorf("summary input exceeds %d bytes", maxSummaryInputBytes)
		}
		return raw, nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filePath, err)
	}
	if len(raw) > maxSummaryInputBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", filePath, maxSummaryInputBytes)
	}
	return raw, nil
}

func (c client) ruleShowProcessSummary(ctx context.Context, name string, version int, jsonOut bool, out io.Writer) error {
	detail, err := c.fetchRulebookVersion(ctx, name, version, "")
	if err != nil {
		return err
	}
	summary := detail.Rulebook.ProcessSummary
	if version > 0 && detail.Version.ProcessSummary != nil {
		summary = detail.Version.ProcessSummary
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{
			"rulebook":       detail.Rulebook.Name,
			"version":        detail.Version.Version,
			"processSummary": summary,
		})
	}
	if summary == nil {
		fmt.Fprintf(out, "%s has no process summary yet.\n", detail.Rulebook.Name)
		return nil
	}
	printProcessSummaryText(out, detail.Rulebook.Name, summary)
	return nil
}

func (c client) ruleSetProcessSummary(ctx context.Context, endpoint, name string, payload rulebookProcessSummaryDTO, jsonOut bool, out io.Writer) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	status, _, data, err := c.requestRaw(ctx, "PUT", endpoint, "application/json", body)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
	}
	if jsonOut {
		return ruleWriteRawJSON(out, data)
	}
	var resp rulebookProcessSummaryRespDTO
	if json.Unmarshal(data, &resp) == nil && resp.ProcessSummary != nil {
		fmt.Fprintf(out, "Saved process summary for %q.\n", name)
		printProcessSummaryText(out, name, resp.ProcessSummary)
		return nil
	}
	fmt.Fprintf(out, "Saved process summary for %q.\n", name)
	return nil
}

func (c client) ruleRemoveProcessSummary(ctx context.Context, endpoint, name string, jsonOut bool, out io.Writer) error {
	status, _, data, err := c.requestRaw(ctx, "DELETE", endpoint, "application/json", nil)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
	}
	if jsonOut {
		return ruleWriteRawJSON(out, data)
	}
	fmt.Fprintf(out, "Removed process summary from %q.\n", name)
	return nil
}

func printProcessSummaryText(out io.Writer, name string, s *rulebookProcessSummaryDTO) {
	if s == nil {
		return
	}
	header := name
	if s.SourceLabel != "" {
		header += " (" + s.SourceLabel + ")"
	}
	fmt.Fprintf(out, "%s\n  %s\n", header, s.Summary)
	if len(s.Translations) > 0 {
		fmt.Fprintln(out, "\n  How it maps to rules:")
		for _, t := range s.Translations {
			line := fmt.Sprintf("  - %s -> %s", t.Requirement, t.Implementation)
			if len(t.Rules) > 0 {
				line += " [" + strings.Join(t.Rules, ", ") + "]"
			}
			fmt.Fprintln(out, line)
		}
	}
	if len(s.Assumptions) > 0 {
		fmt.Fprintln(out, "\n  Assumptions:")
		for _, a := range s.Assumptions {
			fmt.Fprintf(out, "  - %s\n", a)
		}
	}
	if len(s.Exceptions) > 0 {
		fmt.Fprintln(out, "\n  Approved exceptions:")
		for _, ex := range s.Exceptions {
			fmt.Fprintf(out, "  - [%s] %s\n", ex.Scope, ex.Reason)
		}
	}
}
