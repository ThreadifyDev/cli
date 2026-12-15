package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// An explicit baseline must exist. For an unpinned diff only, try the latest
// draft when live is missing, then compare a new definition against empty text.
func diffBase[T any](ctx context.Context, name string, against int, fetch func(context.Context, string, int, string) (T, error)) (*T, error) {
	if against > 0 {
		base, err := fetch(ctx, name, against, "")
		return &base, err
	}
	for _, status := range []string{"live", ""} {
		base, err := fetch(ctx, name, 0, status)
		if err == nil {
			return &base, nil
		}
		if !missingDefinition(err, name) {
			return nil, err
		}
	}
	return nil, nil
}

func missingDefinition(err error, name string) bool {
	var gql *graphQLError
	if !errors.As(err, &gql) {
		return false
	}
	if gql.Extensions.Status != 0 {
		return gql.Extensions.Status == http.StatusNotFound
	}
	// The Engine's rulebook resolver predates extensions.status. Only accept
	// its two specific responses for this name, never a generic HTTP 404.
	return gql.Message == fmt.Sprintf("Rulebook %q not found", name) ||
		gql.Message == fmt.Sprintf("Rulebook %q has no live published version", name)
}
