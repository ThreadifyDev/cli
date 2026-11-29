package cli

import (
	"context"
	"encoding/json"
	"fmt"
)

// readDocument runs a settings read. Every CLI and dashboard read is a GraphQL
// query; these answer with the same JSON document the Engine used to serve.
func (c client) readDocument(ctx context.Context, query, field string, variables map[string]any) (json.RawMessage, error) {
	data, err := c.graphql(ctx, query, variables)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	doc, ok := fields[field]
	if !ok || len(doc) == 0 || string(doc) == "null" {
		return nil, fmt.Errorf("GraphQL response has no %s", field)
	}
	return doc, nil
}
