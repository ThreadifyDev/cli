package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func parseCSVFlag(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

type jobInitOptions struct {
	provider     string
	onEvents     []string
	agent        bool
	skill        string
	schedule     string
	instructions string
}

func (o jobInitOptions) isAgent() bool {
	return o.agent || strings.TrimSpace(o.skill) != "" || strings.TrimSpace(o.instructions) != ""
}

// jobInit creates a local starter <name>.job.ts without requiring an
// Engine login and never overwrites an existing file.
func jobInit(name, dir string, opts jobInitOptions, jsonOut bool, out io.Writer) error {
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

	source, testArgs := buildJobInitSource(name, opts)
	_, writeErr := io.WriteString(file, source)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return jobWriteInitOutput(name, target, opts, testArgs, jsonOut, out)
}

func buildJobInitSource(name string, opts jobInitOptions) (string, string) {
	if opts.isAgent() {
		return buildAgentJobInitSource(name, opts), ""
	}
	return buildCodeJobInitSource(name, opts)
}

func buildAgentJobInitSource(name string, opts jobInitOptions) string {
	var b strings.Builder
	b.WriteString("import { job } from \"@threadify/jobs\";\n\n")
	b.WriteString("// Agent-powered hosted job using ctx.agent inside run(ctx).\n")
	fmt.Fprintf(&b, "export default job(%q, {\n", name)
	fmt.Fprintf(&b, "  description: %q,\n", titleFromSlug(name)+" agent job")
	if sched := strings.TrimSpace(opts.schedule); sched != "" {
		fmt.Fprintf(&b, "  schedule: %q,\n", sched)
	}
	if len(opts.onEvents) > 0 {
		eventsJSON, _ := json.Marshal(opts.onEvents)
		fmt.Fprintf(&b, "  on: %s,\n", string(eventsJSON))
	}
	b.WriteString("  async run(ctx) {\n")
	b.WriteString("    return await ctx.agent\n")
	if skill := strings.TrimSpace(opts.skill); skill != "" {
		fmt.Fprintf(&b, "      .skill(%q)\n", skill)
	}
	prompt := strings.TrimSpace(opts.instructions)
	if prompt == "" {
		prompt = "Investigate recent threads and rulebook violations, cite concrete thread IDs, and propose actionable fixes."
	}
	fmt.Fprintf(&b, "      .run(%q);\n", prompt)
	b.WriteString("  },\n")
	b.WriteString("});\n")
	return b.String()
}

func buildCodeJobInitSource(name string, opts jobInitOptions) (string, string) {
	schedLine := ""
	if sched := strings.TrimSpace(opts.schedule); sched != "" {
		schedLine = fmt.Sprintf("  schedule: %q,\n", sched)
	}
	if len(opts.onEvents) > 0 {
		eventsJSON, _ := json.Marshal(opts.onEvents)
		body, extraTestArgs := jobInboundStarter(opts.provider)
		source := fmt.Sprintf(`import { job } from "@threadify/jobs";

// Event-triggered hosted job. Runs automatically when any subscribed event arrives
// (connected provider webhooks, Code/Docs connector events, or Engine activity events).
export default job(%q, {
  description: "%s inbound event job",
%s  on: %s,
  async run(ctx) {
%s
  },
});
`, name, titleFromSlug(name), schedLine, string(eventsJSON), body)
		baseEvent, _ := splitJobInitEventSelector(opts.onEvents[0])
		testArgs := fmt.Sprintf(" --event %s --input %s%s",
			shellArg(baseEvent), shellArg(jobEventSampleInput(opts.onEvents[0])), extraTestArgs)
		return source, testArgs
	}

	body, testArgs := jobInitStarter(opts.provider)
	source := fmt.Sprintf(`import { job } from "@threadify/jobs";

// A job is work Threadify runs for you when a rule asks for it, or when a
// subscribed inbound event arrives (add on: ["stripe.charge.disputed"] to subscribe).
// Its steps are written back to the thread, so they are judged like every other step.
//
// Trigger this hosted job from any rulebook rule using:
//   ctx.triggerJob(%q, { ...input })
export default job(%q, {
  description: "%s hosted job",
%s  async run(ctx) {
%s
  },
});
`, name, name, titleFromSlug(name), schedLine, body)
	return source, testArgs
}

func splitJobInitEventSelector(raw string) (base, target string) {
	base, target, hasColon := strings.Cut(strings.TrimSpace(raw), ":")
	if !hasColon {
		return base, ""
	}
	prefix, _, _ := strings.Cut(strings.ToLower(base), ".")
	switch prefix {
	case "rule", "step", "thread", "job", "code", "docs":
		return strings.ToLower(strings.TrimSpace(base)), strings.TrimSpace(target)
	default:
		return strings.TrimSpace(raw), ""
	}
}

// Keep the base subscription in --event and model the delivered ctx.input separately.
func jobEventSampleInput(key string) string {
	baseKey, target := splitJobInitEventSelector(key)
	service, event, qualified := strings.Cut(baseKey, ".")
	if !qualified {
		service, event = "", baseKey
	}
	payload := map[string]string{"order_id": "ord_123"}
	switch service {
	case "code":
		service, event = "internal", baseKey
		payload = sampleCodeEventPayload(target)
	case "docs":
		service, event = "internal", baseKey
		payload = sampleDocsEventPayload(target)
	case "rule", "step", "thread", "job":
		service, event = "internal", baseKey
	}
	input, _ := json.Marshal(map[string]any{
		"service": service, "event": event, "deliveryId": "evt_1",
		"payload": payload,
	})
	return string(input)
}

func sampleCodeEventPayload(target string) map[string]string {
	prov, parts := splitKnownPrefix(target, "github", "gitlab", "bitbucket", "github")
	return map[string]string{
		"provider": prov,
		"repo":     partOrDefault(parts, 0, "org/repo"),
		"branch":   partOrDefault(parts, 1, "main"),
	}
}

func sampleDocsEventPayload(target string) map[string]string {
	prov, parts := splitKnownPrefix(target, "notion", "confluence", "google_docs", "notion")
	return map[string]string{
		"provider": prov,
		"spaceId":  partOrDefault(parts, 0, "ops"),
		"pageId":   partOrDefault(parts, 1, "page_123"),
	}
}

func splitKnownPrefix(target, p1, p2, p3, fallback string) (string, []string) {
	if target == "" {
		return fallback, nil
	}
	parts := strings.Split(target, ":")
	if len(parts) >= 2 && (parts[0] == p1 || parts[0] == p2 || parts[0] == p3) {
		return parts[0], parts[1:]
	}
	return fallback, parts
}

func partOrDefault(parts []string, idx int, fallback string) string {
	if idx < len(parts) && parts[idx] != "" {
		return parts[idx]
	}
	return fallback
}

func jobInboundStarter(provider string) (body, extraTestArgs string) {
	switch provider {
	case "fused":
		return buildInboundStarterBody(
			jobInboundFusedStepBlock,
			"inbound_event_processed",
			"{ eventId: ctx.trigger.eventId, key }",
			"{ threadId: thread.id, key, result }",
		), ` --mock-fused '{"your-operation":{"status":200,"data":{"ok":true}}}'`
	case "nango":
		return buildInboundStarterBody(
			"",
			"inbound_event_received",
			jobInboundNangoContextBlock,
			"{ threadId: thread.id, key }",
		), ""
	default:
		return buildInboundStarterBody(
			"",
			"inbound_event_received",
			"{ eventId: ctx.trigger.eventId, key }",
			"{ threadId: thread.id, key }",
		), ""
	}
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

func jobWriteInitOutput(name, target string, opts jobInitOptions, testArgs string, jsonOut bool, out io.Writer) error {
	if jsonOut {
		return jobWriteInitJSON(name, target, opts, out)
	}
	fmt.Fprintf(out, "Created %s\n", relPath(target))
	if opts.isAgent() {
		nextStep(out, "sync and publish", "threadify job sync "+shellArg(relPath(target))+" --publish")
		return nil
	}
	nextStep(out, "dry-run it", "threadify job test "+shellArg(relPath(target))+testArgs)
	return nil
}

func jobWriteInitJSON(name, target string, opts jobInitOptions, out io.Writer) error {
	result := map[string]any{"name": name, "file": target, "created": true, "mode": "code"}
	if opts.isAgent() {
		result["mode"] = "agent"
	}
	if opts.provider != "" {
		result["provider"] = opts.provider
	}
	if len(opts.onEvents) > 0 {
		result["on"] = opts.onEvents
	}
	if strings.TrimSpace(opts.schedule) != "" {
		result["schedule"] = strings.TrimSpace(opts.schedule)
	}
	if strings.TrimSpace(opts.skill) != "" {
		result["skill"] = strings.TrimSpace(opts.skill)
	}
	return encodeJSON(out, result)
}

func buildInboundStarterBody(middleBlock, stepName, contextExpr, returnExpr string) string {
	return fmt.Sprintf(`    const envelope = (ctx.input ?? {}) as Record<string, any>;
    const payload = (envelope.payload ?? envelope) as Record<string, any>;
    const key = String(payload.order_id ?? payload.id ?? ctx.runId);

    const existing = await ctx.findThread({ ref: "order_id", value: key });
    const thread = existing ?? await ctx.startThread({
      threadKey: `+"`order:${key}`"+`,
      label: `+"`Inbound event ${key}`"+`,
      refs: { order_id: key },
    });%s

    await ctx.recordStep(%q, {
      threadId: thread.id,
      status: "success",
      context: %s,
    });

    return %s;`, middleBlock, stepName, contextExpr, returnExpr)
}

const jobInboundFusedStepBlock = `

    const result = await ctx.step("call_fused", async () => {
      // Replace with an operation from your connected Fused App.
      const res = await ctx.fused("your-operation", { key, payload });
      if (!res.ok) {
        throw new Error("Fused operation failed with status " + res.status);
      }
      return res.data;
    });`

const jobInboundNangoContextBlock = `{
        eventId: ctx.trigger.eventId,
        key,
        connectionId: envelope.connectionId ?? null,
        providerConfigKey: envelope.providerConfigKey ?? null,
      }`

const jobHTTPStarterBody = `    const result = await ctx.step("notify_downstream", async () => {
      const res = await ctx.http("https://api.example.com/webhooks/threadify", {
        method: "POST",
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
