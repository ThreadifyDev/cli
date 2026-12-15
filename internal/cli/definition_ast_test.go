package cli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProfileMetadataIsScopedToDefinition(t *testing.T) {
	src := `import {profile as create, query as q, agg as a, col} from "@threadify/profiles";
    const text='profile("fake", {refs:["wrong"]})';
    const unrelated={name:"wrong",refs:["bad"],metrics:{x:123},overview:{}};
    const totals=q.steps("pay").select({n:a.count()});
    const id:string="customer_id";
    export default create("customers",{
        name:"Customers", refs:[id, "email", id],
        metrics:{
            "total-paid":{query:totals,label:"hasViolation() / agg.sum() / {,}",unit:"orders"},
            distinct:{query:q.steps("pay").select({n:a.countDistinct(col.threadId)})},
            multi:{query:q.steps("pay").select({n:a.count(),m:a.count()})},
            grouped:{query:q.steps("pay").select({n:a.count()}).groupBy("n")},
            dynamic:{query:q.steps("pay").where(col.context("val").eq("x")).select({n:a.count()})},
            other:{query:q.threads().select({n:a.count()}),label:"query.steps().select(agg.count())"},
        },
    })`
	meta := profileMetadata(src, "")
	require.Equal(t, "customers", meta.slug)
	require.Equal(t, "Customers", meta.name)
	require.Equal(t, []string{"customer_id", "email"}, meta.refs)
	require.Empty(t, meta.overview)
	require.Equal(t, []string{"total-paid", "distinct", "multi", "grouped", "dynamic", "other"}, meta.keys)
	require.Equal(t, []profileMetricTypeSummary{{Key: "total-paid", Label: "hasViolation() / agg.sum() / {,}", Unit: "orders"}, {Key: "distinct"}}, meta.eligible)
	compiled, err := compileProfileSource(src, "test.profile.ts")
	require.NoError(t, err)
	require.Equal(t, meta.keys, compiled.MetricKeys)
	require.Equal(t, meta.refs, compiled.Refs)
	require.Equal(t, []string{"total-paid"}, summarizeProfileDiff(src, strings.Replace(src, "pay", "refund", 1)).MetricsChanged)
	require.Empty(t, summarizeProfileDiff(src, strings.Replace(src, "q.steps", "q /* hint */ .steps", 1)).MetricsChanged)
}

func TestRuleDefinitionIgnoresUnrelatedNames(t *testing.T) {
	src := `import {rulebook,buildRule as build} from "@threadify/rules";
    const note='buildRule("example")';
    const options={imports:["wrong"]};
    export default rulebook("store",[build("payment",{
      on:"ok",check({triggerStep:send}) {
        const text='triggerStep("example")';
        other.triggerStep("wrong");
        send("receipt");
        send("prefix"+text);
        [other].forEach(send=>send("shadow"));
      }
    })],{imports:["orders@2",{version:4,name:"tax"},"customers","orders"]})`
	info := ruleMetadata(src, "")
	require.Equal(t, []string{"payment"}, info.rules)
	require.Len(t, info.imports, 3)
	require.Equal(t, "orders@2", formatImportSpec(info.imports[0]))
	require.Equal(t, "tax@4", formatImportSpec(info.imports[1]))
	require.Equal(t, "customers (latest)", formatImportSpec(info.imports[2]))
	require.Equal(t, []string{"receipt"}, extractTriggeredJobNames(src))
}

func TestJobMetadataUsesRunContext(t *testing.T) {
	src := `import {job as define} from "@threadify/jobs";
    const wrong={description:"ignore"};
    export default define("notify",{description:"Notify",async run({step:send}){
        const example='ctx.step("wrong")';
        await send<{x:number}>("email",async()=>({x:1}));
        other.step("fake");
        await send("prefix"+example);
    }})`
	compiled, err := compileJobSource(src, "test.job.ts")
	require.NoError(t, err)
	require.Equal(t, "notify", compiled.Name)
	require.Equal(t, []string{"email"}, compiled.DeclaredSteps)
}

func TestDefinitionImportsRejectRestrictedModulesRecordedByEsbuild(t *testing.T) {
	for _, src := range []string{
		`import { T } from "@threadify/sdk"`,
		`import { type Foo } from "@threadify/sdk/types"`,
		`import /*x*/ "@threadify/sdk"`,
		`require /*x*/ ("@threadify/sdk")`,
		`try { require("@threadify/sdk") } catch {}`,
		`export {A} from "@threadify/sdk"`,
		`export const load = () => import("@threadify/sdk")`,
		`import { T } from "@threadify/\u0073dk"`,
	} {
		_, err := compileProfileSource(src, "test.profile.ts")
		require.ErrorContains(t, err, "@threadify/sdk", src)
		require.ErrorContains(t, err, "profile definitions cannot import", src)
	}
	_, err := compileJobSource(`import { X } from "@threadify/webhooks/events"`, "test.job.ts")
	require.ErrorContains(t, err, "@threadify/webhooks/events")
	_, err = compileWebhookSource(`export { X } from "@threadify/jobs"`, "test.webhook.ts")
	require.ErrorContains(t, err, "@threadify/jobs")
}

func TestDefinitionImportsAllowErasedTypeScriptDeclarations(t *testing.T) {
	src := `import type { T } from "@threadify/sdk";
		import type X = require("@threadify/sdk");
		export type { Foo } from "@threadify/sdk/types";
		type Item = import(/* sdk */ "@threadify/sdk").Item;
		import { profile as define } from "@threadify/profiles";
		export default define("orders", {name: "Orders", refs: ["order"]});`
	profile, err := compileProfileSource(src, "orders.profile.ts")
	require.NoError(t, err)
	require.Equal(t, "orders", profile.Slug)
	require.Equal(t, []string{"order"}, profile.Refs)
	require.NotContains(t, profile.Compiled, "@threadify/sdk")
}

func TestDefinitionImportsIgnoreNonModuleReferences(t *testing.T) {
	src := `import type { Foo } from "@threadify/sdk-other";
		const note='require("@threadify/sdk")'; /*import "@threadify/sdk"*/
		const sample = /require\("@threadify\/sdk"\)/;
		export function read(require: (s: string) => string) { return require("@threadify/sdk") }
		export function call(obj: any) { return obj.require("@threadify/rules") }
		export const from = (s: string) => s;
		from("@threadify/sdk");`
	_, err := compileProfileSource(src, "test.profile.ts")
	require.NoError(t, err)
}
