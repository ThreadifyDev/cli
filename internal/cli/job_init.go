package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// jobInit creates a local starter <name>.job.ts without requiring an
// Engine login and never overwrites an existing file.
func jobInit(name, dir, provider string, jsonOut bool, out io.Writer) error {
	if !scaffoldName.MatchString(name) {
		return fmt.Errorf("use a job name starting with a letter or number and containing only letters, numbers, underscores or hyphens")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	target := filepath.Join(dir, name+".job.ts")
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if os.IsExist(err) {
		return fmt.Errorf("%s already exists; choose another name or edit the existing file", target)
	}
	if err != nil {
		return err
	}

	body, testArgs := jobInitStarter(provider)
	source := fmt.Sprintf(`import { job } from "@threadify/jobs";

// A job is work Threadify runs for you when a rule asks for it. Its steps are
// written back to the thread, so they are judged like every other step.
// Your app still receives every step's validation result through SDK
// subscriptions, whether or not a job runs.
//
// Trigger this job from any rulebook rule using:
//   ctx.triggerStep(%q, { ...input })
export default job(%q, {
  description: "%s hosted job",
  async run(ctx) {
%s
  },
});
`, name, name, titleFromSlug(name), body)

	_, writeErr := io.WriteString(file, source)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return jobWriteInitOutput(name, target, provider, testArgs, jsonOut, out)
}

func jobInitStarter(provider string) (body, testArgs string) {
	switch provider {
	case "fused":
		return jobFusedStarterBody, ` --input '{"message":"Hello from Threadify"}' --mock-fused '{"your-operation":{"status":200,"data":{"ok":true}}}'`
	case "nango":
		return jobNangoStarterBody, ` --input '{"providerConfigKey":"your-integration-id","connectionId":"your-connection-id","message":"Hello from Threadify"}'`
	default:
		return jobHTTPStarterBody, ` --input '{"orderId":"ord_1"}' --mock-http '{"https://api.example.com/webhooks/threadify":{"status":200,"body":{"ok":true}}}'`
	}
}

func jobWriteInitOutput(name, target, provider, testArgs string, jsonOut bool, out io.Writer) error {
	if jsonOut {
		result := map[string]any{"name": name, "file": target, "created": true}
		if provider != "" {
			result["provider"] = provider
		}
		return encodeJSON(out, result)
	}
	fmt.Fprintf(out, "Created %s\n", relPath(target))
	nextStep(out, "dry-run it", "threadify job test "+shellArg(relPath(target))+testArgs)
	return nil
}

const jobHTTPStarterBody = `    const result = await ctx.step("notify_downstream", async () => {
      const token = ctx.secret("WEBHOOK_TOKEN");
      const res = await ctx.http("https://api.example.com/webhooks/threadify", {
        method: "POST",
        headers: token ? { Authorization: "Bearer " + token } : undefined,
        body: {
          runId: ctx.runId,
          threadId: ctx.thread.id,
          rule: ctx.trigger.rule,
          triggerType: ctx.trigger.triggerType,
          input: ctx.input,
          refs: ctx.thread.refs,
        },
      });
      return { ok: res.ok, status: res.status };
    });

    if (!result.ok) {
      throw new Error("downstream webhook failed with status " + result.status);
    }`

const jobFusedStarterBody = `    await ctx.step("call_fused", async () => {
      // Replace with an operation from your connected Fused App.
      const res = await ctx.fused("your-operation", ctx.input);
      if (!res.ok) {
        throw new Error("Fused operation failed with status " + res.status);
      }
      return res.data;
    });`

const jobNangoStarterBody = `    await ctx.step("call_nango", async () => {
      const providerConfigKey = ctx.input.providerConfigKey;
      const connectionId = ctx.input.connectionId;
      if (typeof providerConfigKey !== "string" || !providerConfigKey.trim() ||
          typeof connectionId !== "string" || !connectionId.trim()) {
        throw new Error("Pass providerConfigKey and connectionId in the job input");
      }
      // Replace with an action deployed in your connected Nango environment.
      const res = await ctx.nango("your-action", {
        message: ctx.input.message ?? "Hello from Threadify",
      }, { providerConfigKey, connectionId });
      if (!res.ok) {
        throw new Error("Nango action failed with status " + res.status);
      }
      return res.data;
    });`
