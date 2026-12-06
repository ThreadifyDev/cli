package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// workflowInit creates a local starter <name>.workflow.ts without requiring an
// Engine login and never overwrites an existing file.
func workflowInit(name, dir string, jsonOut bool, out io.Writer) error {
	if !scaffoldName.MatchString(name) {
		return fmt.Errorf("use a workflow name starting with a letter or number and containing only letters, numbers, underscores or hyphens")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	target := filepath.Join(dir, name+".workflow.ts")
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if os.IsExist(err) {
		return fmt.Errorf("%s already exists; choose another name or edit the existing file", target)
	}
	if err != nil {
		return err
	}

	source := fmt.Sprintf(`import { workflow } from "@threadify/workflows";

// Trigger this workflow from any rulebook rule using:
//   ctx.triggerWorkflow(%q, { ...input })
export default workflow(%q, {
  description: "%s hosted workflow",
  async run(ctx) {
    const result = await ctx.step("notify_downstream", async () => {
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
    }
  },
});
`, name, name, titleFromSlug(name))

	_, writeErr := io.WriteString(file, source)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"name": name, "file": target, "created": true})
	}
	fmt.Fprintf(out, "Created %s (local only).\n", target)
	fmt.Fprintln(out, "Trigger it from a rulebook via ctx.triggerWorkflow(...), and dry-run before syncing.")
	fmt.Fprintf(out, "Dry-run with: threadify workflow test %q --input '{\"orderId\":\"ord_1\"}' --mock-http '{\"https://api.example.com/webhooks/threadify\":{\"status\":200,\"body\":{\"ok\":true}}}'\n", target)
	fmt.Fprintf(out, "Upload a draft with: threadify workflow sync %q\n", target)
	return nil
}
