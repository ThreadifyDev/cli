package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExtractUserURLsAndNormalization(t *testing.T) {
	msg := `Check (https://api.example.com/v1/orders?status=open), see https://en.wikipedia.org/wiki/API_(test).
Also http://localhost:8080/openapi.json#paths and https://api.example.com/v1/orders?status=open!
Ignore ftp://files.example.com/a.txt and https://user:pass@secret.example.com/api.`

	got := extractUserURLs(msg)
	require.Len(t, got, 3)
	require.Equal(t, "https://api.example.com/v1/orders?status=open", got[0][1])
	require.Equal(t, "https://en.wikipedia.org/wiki/API_(test)", got[1][1])
	require.Equal(t, "http://localhost:8080/openapi.json", got[2][1])
}

func TestToolFetchURLAllowlistSecurityAndResponses(t *testing.T) {
	var seenMethod string
	var seenAuth, seenAPIKey string
	var redirectedHit bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMethod = r.Method
		seenAuth = r.Header.Get("Authorization")
		seenAPIKey = r.Header.Get("X-API-Key")
		switch r.URL.Path {
		case "/openapi.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"openapi":"3.1.0","info":{"title":"Orders"}}`))
		case "/redirect":
			http.Redirect(w, r, "/secret-dest", http.StatusFound)
		case "/secret-dest":
			redirectedHit = true
			_, _ = w.Write([]byte("should never be fetched"))
		case "/binary.pdf":
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write([]byte("%PDF-1.4"))
		case "/huge":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(strings.Repeat("a", maxFetchURLBytes+500)))
		default:
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("root ok"))
		}
	}))
	defer srv.Close()

	var stderr bytes.Buffer
	sb := &repoSandbox{
		repoRoot: t.TempDir(),
		client:   &client{key: "tk_secret_should_never_leak"},
		stderr:   &stderr,
	}

	// 1. Rejects URL not sent by the user.
	res := sb.execute(context.Background(), "fetch_url", map[string]any{"url": srv.URL + "/openapi.json"})
	require.Equal(t, false, res["ok"])
	require.Contains(t, res["error"], "not provided in a user message")

	// 2. Allows exact URL from user message, sends GET without auth headers.
	sb.recordUserURLs("Please inspect " + srv.URL + "/openapi.json and " + srv.URL + " and " + srv.URL + "/redirect and " + srv.URL + "/binary.pdf and " + srv.URL + "/huge.")
	okRes := sb.execute(context.Background(), "fetch_url", map[string]any{"url": srv.URL + "/openapi.json"})
	require.Equal(t, true, okRes["ok"])
	require.Equal(t, http.StatusOK, okRes["status_code"])
	require.Equal(t, http.MethodGet, seenMethod)
	require.Empty(t, seenAuth)
	require.Empty(t, seenAPIKey)
	require.Contains(t, okRes["content"], `"title":"Orders"`)
	require.Equal(t, false, okRes["truncated"])

	// 3. Rejects query-param tampering (prompt-injection exfiltration guard).
	tampered := sb.execute(context.Background(), "fetch_url", map[string]any{"url": srv.URL + "/openapi.json?leak=secret"})
	require.Equal(t, false, tampered["ok"])

	// 4. Bare root URL matches with or without trailing slash.
	rootRes := sb.execute(context.Background(), "fetch_url", map[string]any{"url": srv.URL + "/"})
	require.Equal(t, true, rootRes["ok"])
	require.Equal(t, "root ok", rootRes["content"])

	// 5. Does NOT follow redirects automatically.
	redirRes := sb.execute(context.Background(), "fetch_url", map[string]any{"url": srv.URL + "/redirect"})
	require.Equal(t, true, redirRes["ok"])
	require.Equal(t, http.StatusFound, redirRes["status_code"])
	require.Equal(t, "/secret-dest", redirRes["redirect_location"])
	require.False(t, redirectedHit, "redirect destination must never be followed automatically")

	// 6. Rejects binary content types.
	binRes := sb.execute(context.Background(), "fetch_url", map[string]any{"url": srv.URL + "/binary.pdf"})
	require.Equal(t, false, binRes["ok"])
	require.Contains(t, binRes["error"], "binary content")

	// 7. Truncates oversized text bodies at maxFetchURLBytes.
	hugeRes := sb.execute(context.Background(), "fetch_url", map[string]any{"url": srv.URL + "/huge"})
	require.Equal(t, true, hugeRes["ok"])
	require.Equal(t, true, hugeRes["truncated"])
	require.Equal(t, maxFetchURLBytes, hugeRes["bytes"])

	// 8. Clearing session URLs revokes access.
	sb.clearUserURLs()
	afterClear := sb.execute(context.Background(), "fetch_url", map[string]any{"url": srv.URL + "/openapi.json"})
	require.Equal(t, false, afterClear["ok"])
}

func TestRunTurnRecordsUserURLsAndExecutesFetchURL(t *testing.T) {
	localAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"service":"billing","version":"2"}`))
	}))
	defer localAPI.Close()

	var toolResultBody map[string]any
	engineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case strings.HasSuffix(r.URL.Path, "/responses"):
			ev := map[string]any{
				"type":   "response.completed",
				"status": "requires_action",
				"requiredAction": map[string]any{
					"type":      "client_tool",
					"id":        "fetch-1",
					"name":      "fetch_url",
					"arguments": map[string]any{"url": localAPI.URL + "/spec"},
				},
			}
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "data: %s\n\n", b)
		case strings.Contains(r.URL.Path, "/client-tools/"):
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			toolResultBody, _ = req["output"].(map[string]any)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":     "completed",
				"outputText": "Fetched billing v2 spec.",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer engineSrv.Close()

	var out, stderr bytes.Buffer
	sb := &repoSandbox{repoRoot: t.TempDir(), out: &out, stderr: &stderr}
	hc := newHarnestClient(client{base: engineSrv.URL, key: "tk_test"}, "")
	defer hc.close()

	turn, err := hc.runTurn(context.Background(), "sess-1", "Inspect "+localAPI.URL+"/spec please", sb, newAgentUI(&out, &stderr, false, false))
	require.NoError(t, err)
	require.Equal(t, "Fetched billing v2 spec.", turn.Output)
	require.NotNil(t, toolResultBody)
	require.Equal(t, true, toolResultBody["ok"])
	require.Contains(t, toolResultBody["content"], `"service":"billing"`)
}
