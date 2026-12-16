package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLocalDiffRejectsFailedLookups(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body, want string
	}{
		{"auth", 401, `{"message":"Invalid API key"}`, "Invalid API key"},
		{"route", 404, `{"message":"missing route"}`, "missing route"},
		{"permissions", 200, `{"errors":[{"message":"Access denied","extensions":{"status":403}}]}`, "Access denied"},
		{"server", 200, `{"errors":[{"message":"Failed to load definition"}]}`, "Failed to load definition"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			c := client{base: server.URL, timeout: 5 * time.Second}
			for _, def := range []struct {
				file, source string
				diff         func(context.Context, []string, int, bool, io.Writer) error
			}{
				{"orders.rulebook.ts", `import {rulebook} from "@threadify/rules"; export default rulebook("orders",[])`,
					c.ruleDiff},
				{"orders.profile.ts", `import {profile} from "@threadify/profiles"; export default profile("orders",{refs:["order"]})`,
					c.profileDiff},
			} {
				file := filepath.Join(t.TempDir(), def.file)
				require.NoError(t, os.WriteFile(file, []byte(def.source), 0600))
				for _, version := range []int{0, 4} {
					var out bytes.Buffer
					err := def.diff(t.Context(), []string{file}, version, true, &out)
					require.ErrorContains(t, err, tc.want)
					require.Empty(t, out.String())
				}
			}
		})
	}
}

func TestDiffBaseHandlesOnlyMissingDefinitions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Variables struct {
				Status string `json:"status"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Variables.Status == "live" {
			fmt.Fprint(w, `{"errors":[{"message":"Rulebook \"orders\" has no live published version"}]}`)
			return
		}
		fmt.Fprint(w, `{"data":{"rulebook":{"version":{"version":2,"status":"draft"}}}}`)
	}))
	defer server.Close()
	c := client{base: server.URL, timeout: 5 * time.Second}
	base, err := diffBase(t.Context(), "orders", 0, c.fetchRulebookVersion)
	require.NoError(t, err)
	require.NotNil(t, base)
	require.Equal(t, 2, base.Version.Version)

	missing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"errors":[{"message":"Profile missing","extensions":{"status":404}}]}`)
	}))
	defer missing.Close()
	c.base = missing.URL
	newProfile, err := diffBase(t.Context(), "orders", 0, c.profileDefinition)
	require.NoError(t, err)
	require.Nil(t, newProfile)
	_, err = diffBase(t.Context(), "orders", 4, c.profileDefinition)
	require.ErrorContains(t, err, "Profile missing")
}

func TestUnifiedDiffReturnsEmptyForTrailingNewlineAndCRLFOnlyDiffs(t *testing.T) {
	require.Equal(t, "", unifiedDiff("a", "b", "line1\n", "line1"))
	require.Equal(t, "", unifiedDiff("a", "b", "line1\r\nline2\r\n", "line1\nline2\n"))

	diff := unifiedDiff("a", "b", "line1\nline2\n", "line1\nline3\n")
	require.Contains(t, diff, "--- a\n+++ b\n")
	require.Contains(t, diff, "@@ -1,2 +1,2 @@\n")
	require.Contains(t, diff, "-line2\n")
	require.Contains(t, diff, "+line3\n")
}
