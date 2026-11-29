package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"gopkg.in/yaml.v3"
)

// ingestionRules uses saved revisions so file edits cannot silently overwrite a newer policy.
func (c client) ingestionRules(ctx context.Context, action string, readFile func() ([]byte, error)) (json.RawMessage, error) {
	path := "/v1/engine/ingestion-rules"
	if action == "get" {
		return c.readDocument(ctx, `query { ingestionRules }`, "ingestionRules", nil)
	}
	raw, err := readFile()
	if err != nil {
		return nil, err
	}
	var input struct {
		Filters   *[]string `yaml:"filters"`
		Revision  *string   `yaml:"revision"`
		SpanNames *[]string `yaml:"span_names"`
	}
	if err = yaml.Unmarshal(raw, &input); err != nil {
		return nil, fmt.Errorf("invalid ingestion rules YAML/JSON: %w", err)
	}
	if input.Filters == nil {
		return nil, fmt.Errorf("filters is required; use [] to disable filtering")
	}
	body := map[string]any{"filters": *input.Filters}
	method := "PUT"
	if action == "preview" {
		if input.SpanNames == nil {
			return nil, fmt.Errorf("preview requires span_names")
		}
		body["span_names"] = *input.SpanNames
		path += "/preview"
		method = "POST"
	} else {
		if input.Revision == nil {
			return nil, fmt.Errorf("revision is required; run ingestion-rules get and edit its filters")
		}
		body["revision"] = *input.Revision
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return c.request(ctx, method, path, "application/json", payload)
}
