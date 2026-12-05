package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"text/tabwriter"
)

const teamsHelp = `Threadify teams commands

  threadify teams list [--include-deleted] [--json]

Engine-facing commands accept --api-url URL (--engine-url alias), --key and --timeout 30s.
`

const teamsListQuery = `query Teams($includeDeleted: Boolean) {
  teams(includeDeleted: $includeDeleted) { id name slug description isDefault deleted }
}`

type teamDTO struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Slug        string  `json:"slug"`
	Description *string `json:"description,omitempty"`
	IsDefault   bool    `json:"isDefault"`
	Deleted     bool    `json:"deleted"`
}

func runTeamsCommand(ctx context.Context, action string, args []string, out, stderr io.Writer) error {
	if action == "" || action == "help" || action == "--help" || action == "-h" || action == "-help" {
		_, err := io.WriteString(out, teamsHelp)
		return err
	}
	if action != "list" {
		return fmt.Errorf("unknown teams subcommand %q; run `threadify teams help`", action)
	}

	f := flag.NewFlagSet("threadify teams "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	var cf clientFlags
	addClientFlags(f, &cf)
	jsonOut := f.Bool("json", false, "output JSON")
	includeDeleted := f.Bool("include-deleted", false, "include deleted teams (admins only)")
	f.Usage = func() { fmt.Fprint(stderr, teamsHelp) }

	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; run `threadify teams help`", f.Arg(0))
	}
	if cf.timeout <= 0 {
		return fmt.Errorf("timeout must be positive")
	}

	c, err := resolveClient(cf)
	if err != nil {
		return err
	}
	return c.teamsList(ctx, *includeDeleted, *jsonOut, out)
}

func (c client) teamsList(ctx context.Context, includeDeleted, jsonOut bool, out io.Writer) error {
	raw, err := c.graphql(ctx, teamsListQuery, map[string]any{"includeDeleted": includeDeleted})
	if err != nil {
		return err
	}
	var data struct {
		Teams []teamDTO `json:"teams"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	if jsonOut {
		if data.Teams == nil {
			data.Teams = []teamDTO{}
		}
		return encodeJSON(out, map[string]any{"teams": data.Teams})
	}
	if len(data.Teams) == 0 {
		fmt.Fprintln(out, "No teams found.")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSLUG\tDEFAULT\tSTATUS")
	for _, t := range data.Teams {
		def := "-"
		if t.IsDefault {
			def = "yes"
		}
		status := "active"
		if t.Deleted {
			status = "deleted"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", t.Name, t.Slug, def, status)
	}
	return tw.Flush()
}
