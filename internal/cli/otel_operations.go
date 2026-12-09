package cli

import (
	"context"
	"encoding/json"
	"fmt"

	"gopkg.in/yaml.v3"
)

// otelOperationRow is one saved row: a (service, operation) the team ticks or
// unticks, with an optional step name and thread key attribute.
type otelOperationRow struct {
	Service            string `json:"service" yaml:"service"`
	Operation          string `json:"operation" yaml:"operation"`
	Ticked             bool   `json:"ticked" yaml:"ticked"`
	StepName           string `json:"step_name,omitempty" yaml:"step_name"`
	ThreadKeyAttribute string `json:"thread_key_attribute,omitempty" yaml:"thread_key_attribute"`
}

type otelAdvancedPatterns struct {
	Include []string `json:"include" yaml:"include"`
	Exclude []string `json:"exclude" yaml:"exclude"`
}

// otelOperationView is the subset of a `get` list entry the CLI reads back.
type otelOperationView struct {
	otelOperationRow `yaml:",inline"`
	Explicit         bool `json:"explicit" yaml:"explicit"`
}

type otelOperationsFile struct {
	Revision    *string               `yaml:"revision"`
	Rows        *[]otelOperationRow   `yaml:"rows"`
	Operations  *[]otelOperationView  `yaml:"operations"`
	Advanced    *otelAdvancedPatterns `yaml:"advanced"`
	SampleSpans *[]string             `yaml:"sample_spans"`
}

const otelOperationsQuery = `query OTelOperations($team: String) { otelOperations(team: $team) }`

// otelOperations reads the team's OpenTelemetry operations list with GraphQL and
// writes with REST. Saves send the revision from the last read, so a stale file
// can't silently overwrite newer rows.
func (c client) otelOperations(ctx context.Context, action, team string, readFile func() ([]byte, error)) (json.RawMessage, error) {
	if action == "get" {
		return c.readOTelOperations(ctx, team)
	}
	raw, err := readFile()
	if err != nil {
		return nil, err
	}
	var input otelOperationsFile
	if err = yaml.Unmarshal(raw, &input); err != nil {
		return nil, fmt.Errorf("invalid otel operations YAML/JSON: %w", err)
	}
	if input.Rows != nil && input.Operations != nil {
		return nil, fmt.Errorf("give either rows or operations, not both")
	}
	if input.Rows == nil && input.Operations == nil {
		return nil, fmt.Errorf("rows is required (or the operations list from otel-operations get)")
	}
	if input.Advanced == nil {
		return nil, fmt.Errorf("advanced is required; use {include: [], exclude: []} for none")
	}
	advanced := *input.Advanced
	if advanced.Include == nil {
		advanced.Include = []string{}
	}
	if advanced.Exclude == nil {
		advanced.Exclude = []string{}
	}
	if action == "set" && input.Revision == nil {
		return nil, fmt.Errorf("revision is required; run otel-operations get and keep its revision")
	}
	if action == "preview" && input.Revision != nil {
		// Allowed so a `get` file can be previewed as is; preview never saves.
		input.Revision = nil
	}

	rows := []otelOperationRow{}
	if input.Rows != nil {
		rows = append(rows, *input.Rows...)
	} else {
		rows, err = c.rowsFromOperations(ctx, team, *input.Operations)
		if err != nil {
			return nil, err
		}
	}

	body := map[string]any{"rows": rows, "advanced": advanced}
	if team != "" {
		body["team"] = team
	}
	method, path := "PUT", "/v1/engine/otel-operations"
	if action == "preview" {
		method, path = "POST", "/v1/engine/otel-operations/preview"
		if input.SampleSpans != nil {
			body["sample_spans"] = *input.SampleSpans
		}
	} else {
		if input.SampleSpans != nil {
			return nil, fmt.Errorf("sample_spans is only for otel-operations preview")
		}
		body["revision"] = *input.Revision
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return c.request(ctx, method, path, "application/json", payload)
}

func (c client) readOTelOperations(ctx context.Context, team string) (json.RawMessage, error) {
	var variables map[string]any
	if team != "" {
		variables = map[string]any{"team": team}
	}
	return c.readDocument(ctx, otelOperationsQuery, "otelOperations", variables)
}

// rowsFromOperations turns an edited `get` list back into saved rows. An entry
// becomes a row when it already was one (explicit), or when it differs from what
// the Engine shows now (ticked, step name or key attribute changed). Unchanged
// entries stay unsaved, so marked spans and advanced patterns keep applying.
func (c client) rowsFromOperations(ctx context.Context, team string, edited []otelOperationView) ([]otelOperationRow, error) {
	current, err := c.readOTelOperations(ctx, team)
	if err != nil {
		return nil, fmt.Errorf("load current operations: %w", err)
	}
	var doc struct {
		Operations []otelOperationView `json:"operations"`
	}
	if err = json.Unmarshal(current, &doc); err != nil {
		return nil, fmt.Errorf("load current operations: %w", err)
	}
	type key struct{ service, operation string }
	now := make(map[key]otelOperationView, len(doc.Operations))
	for _, op := range doc.Operations {
		now[key{op.Service, op.Operation}] = op
	}
	rows := []otelOperationRow{}
	for _, op := range edited {
		cur, known := now[key{op.Service, op.Operation}]
		changed := !known || cur.Ticked != op.Ticked || cur.StepName != op.StepName || cur.ThreadKeyAttribute != op.ThreadKeyAttribute
		if op.Explicit || changed {
			rows = append(rows, op.otelOperationRow)
		}
	}
	return rows, nil
}
