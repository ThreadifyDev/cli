package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDescribeErrorReadsEngineMessages(t *testing.T) {
	err := fmt.Errorf("refunds: %w", &httpError{Status: 400, Body: `{"errors":["TypeError: Rulebook \"refunds\" needs a list of rules"],"message":"Rulebook is not valid"}`})
	got := DescribeError(err)
	require.Equal(t, "Error: Refunds: Rulebook is not valid\n  Rulebook \"refunds\" needs a list of rules", got)
	require.NotContains(t, got, "Engine HTTP")
	require.NotContains(t, got, "TypeError")

	got = DescribeError(&httpError{Status: 401, Body: `{"message":"invalid API key"}`})
	require.Contains(t, got, "Error: Invalid API key")
	require.Contains(t, got, "threadify login")

	got = DescribeError(errors.New("GraphQL: Failed to list job runs"))
	require.Equal(t, "Error: Failed to list job runs", got)
}

func TestCountOfPluralises(t *testing.T) {
	require.Equal(t, "1 thread", countOf(1, "thread"))
	require.Equal(t, "2 threads", countOf(2, "thread"))
	require.Equal(t, "12 entities", countOf(12, "entity"))
	require.Equal(t, "0 keys", countOf(0, "key"))
}

func TestThreadListIsReadableByDefault(t *testing.T) {
	raw := json.RawMessage(`{"threadsByRef":{"totalCount":1,"threads":[{"id":"718f4733-d435-4fc6-a921-e521903c4d20","label":"Refund ord_1002","status":"active","refs":"{\"order_id\":\"ord_1002\"}"}]}}`)
	var out bytes.Buffer
	require.NoError(t, renderGeneric(&out, "threads", "find", raw))
	got := out.String()
	require.Contains(t, got, "1 thread\n")
	require.Contains(t, got, "718f4733  Refund ord_1002  active  order_id=ord_1002")
	require.NotContains(t, got, "threadsByRef")
	require.NotContains(t, got, `\"`)
	for _, line := range strings.Split(got, "\n") {
		require.Equal(t, strings.TrimRight(line, " "), line, "no trailing spaces")
	}
}

func TestWhoamiHidesPermissionListUnlessJSON(t *testing.T) {
	raw := json.RawMessage(`{"api_url":"http://engine","local_credential_source":"THREADIFY_API_KEY","user":{"full_name":"Ops bot","principal_type":"service_account","roles":["admin"],"permissions":["a","b","c"],"team":{"slug":"default","name":"Default"}}}`)
	var out bytes.Buffer
	require.NoError(t, renderGeneric(&out, "whoami", "", raw))
	got := out.String()
	require.True(t, strings.HasPrefix(got, "Signed in as Ops bot (service account)\n"), got)
	require.Contains(t, got, "3 permissions (see --json)")
	require.NotContains(t, got, `"a"`)
}

func TestThreadCommandsPrintJSONWithFlag(t *testing.T) {
	raw := json.RawMessage(`{"thread":{"id":"t1","label":"L","status":"active"}}`)
	var out bytes.Buffer
	require.NoError(t, renderGeneric(&out, "threads", "get", raw))
	require.NotContains(t, out.String(), "{")
	require.Contains(t, out.String(), "L  active")
}
