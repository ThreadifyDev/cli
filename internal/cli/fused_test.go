package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFusedCLIJobInitAndMockTest(t *testing.T) {
	tmp := t.TempDir()
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tmp))
	t.Cleanup(func() { _ = os.Chdir(wd) })

	// Create an existing root tsconfig.json + threadify/jobs dir to verify init updates both cleanly.
	require.NoError(t, os.WriteFile("tsconfig.json", []byte(`{"compilerOptions":{"strict":true},"include":["src/**/*.ts"]}`), 0644))
	require.NoError(t, os.MkdirAll(filepath.Join("threadify", "jobs"), 0755))

	var receivedMockFused map[string]any

	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/jobs/sdk":
			w.Header().Set("ETag", `"wf-fused-v1"`)
			_, _ = w.Write([]byte(embeddedJobsDTS))
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			var gqlReq struct {
				Query string `json:"query"`
			}
			_ = json.NewDecoder(r.Body).Decode(&gqlReq)
			if strings.Contains(gqlReq.Query, "fusedOpenApi") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"fusedOpenApi": map[string]any{
							"connected": true,
							"appName":   "billing-sdk",
							"operations": []map[string]any{
								{"name": "stripe_refund", "kind": "physical"},
							},
							"types": `import "@threadify/jobs";
declare module "@threadify/jobs" {
  interface FusedOperations {
    "stripe_refund": { input: { amount: number }; output: { refundId: string } };
  }
}
`,
						},
					},
				})
			}
		case r.Method == http.MethodPost && r.URL.Path == "/v1/jobs/test":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			receivedMockFused, _ = body["mockFused"].(map[string]any)
			_ = json.NewEncoder(w).Encode(jobTestRespDTO{
				Job:              "refund-wf",
				DeclaredSteps:    []string{"issue_refund"},
				DeclaredFusedOps: []string{"stripe_refund"},
				Steps: []jobTestStepDTO{{
					Seq:            1,
					StepName:       "issue_refund",
					IdempotencyKey: "wf:dry-1:1:issue_refund",
					Context:        map[string]any{"refundId": "re_mock_1"},
				}},
				FusedCalls: []jobTestFusedCallDTO{{
					Seq:            1,
					StepName:       "issue_refund",
					Operation:      "stripe_refund",
					Kind:           "physical",
					IdempotencyKey: "wf:dry-1:1:issue_refund",
					Status:         200,
					Mocked:         true,
				}},
				DurationMs: 4,
			})
		}
	}))
	defer eng.Close()

	// 1. `threadify job init` (with no name) refreshes @threadify/jobs + Fused OpenAPI types in-place!
	var out, errOut bytes.Buffer
	err = Run(context.Background(), []string{
		"job", "init",
		"--provider=fused",
		"--api-url", eng.URL,
		"--key", "tk_test_key",
	}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err)
	require.Contains(t, out.String(), "fused-operations.d.ts  1 Fused operation")

	fusedDTS, err := os.ReadFile(filepath.Join(tmp, ".threadify", "types", "fused-operations.d.ts"))
	require.NoError(t, err)
	require.Contains(t, string(fusedDTS), `"stripe_refund"`)

	rootTSConfig, err := os.ReadFile("tsconfig.json")
	require.NoError(t, err)
	require.Contains(t, string(rootTSConfig), ".threadify/types/**/*.d.ts")

	// 2. `threadify job init refund-wf` scaffolds starter file AND installs/refreshes Fused types
	out.Reset()
	errOut.Reset()
	err = Run(context.Background(), []string{
		"job", "init", "refund-wf",
		"--provider", "fused",
		"--api-url", eng.URL,
		"--key", "tk_test_key",
	}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(tmp, "threadify", "jobs", "refund-wf.job.ts"))
	starter, err := compileJobFile(filepath.Join(tmp, "threadify", "jobs", "refund-wf.job.ts"))
	require.NoError(t, err)
	require.Equal(t, []string{"call_fused"}, starter.DeclaredSteps)

	// 3. `threadify job test --mock-fused <json-file>` prints fusedCalls
	wfFile := filepath.Join(tmp, "refund.job.ts")
	require.NoError(t, os.WriteFile(wfFile, []byte(`import { job } from "@threadify/jobs";
export default job("refund-wf", {
  async run(ctx) {
    await ctx.step("issue_refund", async () => {
      const r = await ctx.fused("stripe_refund", { amount: 500 });
      return r.data;
    });
  },
});
`), 0644))

	mockFile := filepath.Join(tmp, "mocks.json")
	require.NoError(t, os.WriteFile(mockFile, []byte(`{"stripe_refund":{"status":200,"data":{"refundId":"re_mock_1"}}}`), 0644))

	out.Reset()
	errOut.Reset()
	err = Run(context.Background(), []string{
		"job", "test", wfFile,
		"--mock-fused", mockFile,
		"--api-url", eng.URL,
		"--key", "tk_test_key",
	}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err)
	require.NotNil(t, receivedMockFused["stripe_refund"])
	require.Contains(t, out.String(), "Fused calls\n    stripe_refund  200  mocked  in issue_refund")
	require.Contains(t, out.String(), "stripe_refund  200  mocked")
}
