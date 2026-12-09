package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

const otelOpsGetResponse = `{"data":{"otelOperations":{"team_id":"team-1","revision":"rev-1","operations":[
 {"service":"payments","operation":"POST /refunds","ticked":true,"explicit":true,"step_name":"issue_refund","thread_key_attribute":"order.id"},
 {"service":"payments","operation":"GET /refunds/:id","ticked":false,"explicit":false},
 {"service":"payments","operation":"payout.hold","ticked":true,"explicit":false,"marked":true}
],"advanced":{"include":[],"exclude":[]}}}}`

func TestOTelOperationsCommands(t *testing.T) {
	var method, path string
	var payload []byte
	calls := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		method, path = r.Method, r.URL.Path
		payload, _ = io.ReadAll(r.Body)
		require.Equal(t, "test-private-key", r.Header.Get("X-API-Key"))
		if r.URL.Path == "/proxy/graphql" {
			fmt.Fprint(w, otelOpsGetResponse)
			return
		}
		fmt.Fprint(w, `{"revision":"rev-2"}`)
	})

	// Reads are GraphQL, the same query the dashboard uses.
	out, err := invoke(t, "", "otel-operations", "get", "--team", "payments")
	require.NoError(t, err)
	require.Equal(t, "POST", method)
	require.Equal(t, "/proxy/graphql", path)
	require.Contains(t, string(payload), "otelOperations")
	var gql struct {
		Variables map[string]any `json:"variables"`
	}
	require.NoError(t, json.Unmarshal(payload, &gql))
	require.Equal(t, "payments", gql.Variables["team"])
	require.Contains(t, out, `"rev-1"`)

	// Writes are REST with the revision; hand-written rows are sent as given.
	_, err = invoke(t, "revision: rev-1\nrows:\n  - {service: payments, operation: POST /refunds, ticked: true, step_name: issue_refund}\nadvanced: {include: [], exclude: ['health*']}\n",
		"otel-operations", "set", "--file", "-", "--team", "payments")
	require.NoError(t, err)
	require.Equal(t, "PUT", method)
	require.Equal(t, "/proxy/v1/engine/otel-operations", path)
	require.JSONEq(t, `{"team":"payments","revision":"rev-1","rows":[{"service":"payments","operation":"POST /refunds","ticked":true,"step_name":"issue_refund"}],"advanced":{"include":[],"exclude":["health*"]}}`, string(payload))

	// The edited `get` output can be saved back: explicit rows and changed entries
	// become rows; unchanged defaults (unticked, marked) stay unsaved.
	edited := `{"revision":"rev-1","operations":[
 {"service":"payments","operation":"POST /refunds","ticked":true,"explicit":true,"step_name":"issue_refund","thread_key_attribute":"order.id"},
 {"service":"payments","operation":"GET /refunds/:id","ticked":true,"explicit":false},
 {"service":"payments","operation":"payout.hold","ticked":true,"explicit":false,"marked":true}
],"advanced":{"include":[],"exclude":[]},"can_manage":true}`
	_, err = invoke(t, edited, "otel-operations", "set", "--file", "-")
	require.NoError(t, err)
	require.Equal(t, "PUT", method)
	require.JSONEq(t, `{"revision":"rev-1","rows":[
 {"service":"payments","operation":"POST /refunds","ticked":true,"step_name":"issue_refund","thread_key_attribute":"order.id"},
 {"service":"payments","operation":"GET /refunds/:id","ticked":true}
],"advanced":{"include":[],"exclude":[]}}`, string(payload))

	// Preview posts the same shape without a revision, plus optional sample spans.
	_, err = invoke(t, "rows: []\nadvanced: {include: ['checkout.*'], exclude: []}\nsample_spans: [checkout.charge, health]\n", "otel-operations", "preview", "--file", "-")
	require.NoError(t, err)
	require.Equal(t, "POST", method)
	require.Equal(t, "/proxy/v1/engine/otel-operations/preview", path)
	require.JSONEq(t, `{"rows":[],"advanced":{"include":["checkout.*"],"exclude":[]},"sample_spans":["checkout.charge","health"]}`, string(payload))

	// Invalid files fail before any request.
	for _, input := range []string{
		`{}`,
		`{"revision":"rev-1","advanced":{}}`,
		`{"revision":"rev-1","rows":[]}`,
		`{"rows":[],"advanced":{}}`,
		`{"revision":"rev-1","rows":[],"operations":[],"advanced":{}}`,
		`{"revision":"rev-1","rows":[],"advanced":{},"sample_spans":["x"]}`,
	} {
		before := calls
		_, err = invoke(t, input, "otel-operations", "set", "--file", "-")
		require.Error(t, err, input)
		require.Equal(t, before, calls, input)
	}
}

func TestOTelOperationsConflictDoesNotRetry(t *testing.T) {
	calls := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) { calls++; http.Error(w, "reload before saving", 409) })
	_, err := invoke(t, `{"revision":"stale","rows":[],"advanced":{"include":[],"exclude":[]}}`, "otel-operations", "set", "--file", "-")
	require.ErrorContains(t, err, "409")
	require.Equal(t, 1, calls)
}

func TestIngestionRulesCommandIsGone(t *testing.T) {
	setup(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("no request expected") })
	_, err := invoke(t, "", "ingestion-rules", "get")
	require.ErrorContains(t, err, "unknown command")
}
