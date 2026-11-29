package cli

import (
	"fmt"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"testing"
)

func TestIngestionRulesCommands(t *testing.T) {
	var method, path string
	var payload []byte
	calls := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		method, path = r.Method, r.URL.Path
		payload, _ = io.ReadAll(r.Body)
		require.Equal(t, "test-private-key", r.Header.Get("X-API-Key"))
		if r.URL.Path == "/proxy/graphql" {
			fmt.Fprint(w, `{"data":{"ingestionRules":{"filters":[],"revision":"revision-1"}}}`)
			return
		}
		fmt.Fprint(w, `{"filters":[],"revision":"revision-1"}`)
	})
	// Reads are GraphQL, the same query the dashboard uses.
	out, err := invoke(t, "", "ingestion-rules", "get")
	require.NoError(t, err)
	require.Equal(t, "POST", method)
	require.Equal(t, "/proxy/graphql", path)
	require.Contains(t, string(payload), "ingestionRules")
	require.Contains(t, out, `"revision-1"`)
	require.NotContains(t, out, "ingestionRules")
	_, err = invoke(t, "filters: [healthcheck, 'internal.*']\nrevision: revision-1\n", "ingestion-rules", "set", "--file", "-")
	require.NoError(t, err)
	require.Equal(t, "PUT", method)
	require.JSONEq(t, `{"filters":["healthcheck","internal.*"],"revision":"revision-1"}`, string(payload))
	_, err = invoke(t, `{"filters":[],"revision":"revision-1","can_manage":true,"dropped_spans":50}`, "ingestion-rules", "set", "--file", "-")
	require.NoError(t, err)
	require.JSONEq(t, `{"filters":[],"revision":"revision-1"}`, string(payload))
	_, err = invoke(t, "filters: ['internal.*']\nspan_names: [internal.cache, refund]\n", "ingestion-rules", "preview", "--file", "-")
	require.NoError(t, err)
	require.Equal(t, "POST", method)
	require.Equal(t, "/proxy/v1/engine/ingestion-rules/preview", path)
	for _, input := range []string{`{}`, `{"filters":[]}`, `{"filters":null,"revision":""}`} {
		before := calls
		_, err = invoke(t, input, "ingestion-rules", "set", "--file", "-")
		require.Error(t, err)
		require.Equal(t, before, calls)
	}
	_, err = invoke(t, `{"filters":[]}`, "ingestion-rules", "preview", "--file", "-")
	require.Error(t, err)
}
func TestIngestionRulesConflictDoesNotRetry(t *testing.T) {
	calls := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) { calls++; http.Error(w, "reload before saving", 409) })
	_, err := invoke(t, `{"filters":[],"revision":"stale"}`, "ingestion-rules", "set", "--file", "-")
	require.ErrorContains(t, err, "409")
	require.Equal(t, 1, calls)
}
