// @vitest-environment node
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

// An agent with a runtime order moves between runtimes and takes other model
// settings with it. A new place that shows or edits those values has to use
// agent-runtime-place, or say here why the current value is the whole story.

const views = fileURLToPath(new URL("../..", import.meta.url));
const SHARED = /from "[./]*(agent-runtime-place|[\w./-]*\/agent-runtime-place)"|@multica\/core\/agents\/runtime-order"/;
const READS = /\bagent\??\.(runtime_id|model|thinking_level|service_tier)\b/;

const CURRENT_VALUE_IS_ENOUGH: Record<string, string> = {
  "agents/components/agent-detail-page.tsx": "looks up the runtime; the panel and Where it runs show it",
  "agents/components/agent-map-section.tsx": "current model, shown only while the properties panel is off screen",
  "agents/components/agents-page.tsx": "list column and filter: what runs now",
  "agents/components/agent-list-toolbar.tsx": "filter options: what runs now",
  "agents/components/agent-activity-hover-content.tsx": "presence of the current runtime",
  "agents/components/agent-apps-section.tsx": "apps supported by the current runtime",
  "agents/components/inspector/use-execution-controls.ts": "writes only; its callers are checked",
  "agents/create/agent-created-page.tsx": "a new agent has no order",
  "apps/components/app-agents-card.tsx": "readiness of the current runtime",
  "apps/components/lark-cli-readiness.tsx": "readiness of the current runtime",
  "issues/components/inline-comment-run.tsx": "the run in progress",
  "issues/components/queued-agent-switch.ts": "counts queued work per runtime",
  "issues/hooks/use-quick-action-menu.ts": "whether a runtime is bound",
  "layout/panels/team-status.ts": "health of the current runtime",
  "projects/components/lead-agent-selector-list.tsx": "health of the current runtime",
  "chat/components/use-chat-project-context-support.ts": "what the current runtime supports",
  "runtimes/components/delete-runtime-dialog.tsx": "agents on this runtime now",
  "runtimes/components/qoder-detail-page.tsx": "managed cloud agents cannot have an order",
  "runtimes/components/runtimes-page.tsx": "agents per runtime now",
  "search/use-actor-directory.ts": "health of the current runtime",
};

const sources = readdirSync(views, { recursive: true, encoding: "utf8" })
  .filter((path) => /\.tsx?$/.test(path) && !/\.test\.|node_modules|^locales|^test\//.test(path))
  .map((path) => ({ path: relative(views, join(views, path)), text: readFileSync(join(views, path), "utf8") }));

describe("agent runtime and model surfaces", () => {
  const readers = sources.filter(({ text }) => READS.test(text));

  it("use the shared runtime order source, or are listed with a reason", () => {
    const unlisted = readers
      .filter(({ path, text }) => !SHARED.test(text) && !CURRENT_VALUE_IS_ENOUGH[path])
      .map(({ path }) => path);
    expect(unlisted).toEqual([]);
  });

  it("list no file that stopped reading these values", () => {
    const paths = new Set(readers.map(({ path }) => path));
    expect(Object.keys(CURRENT_VALUE_IS_ENOUGH).filter((path) => !paths.has(path))).toEqual([]);
  });

  it("change an agent's runtime only through AgentRuntimePicker", () => {
    const direct = sources
      .filter(({ text }) => /from "[./]*(\w+\/)*inspector\/runtime-picker"/.test(text))
      .map(({ path }) => path)
      .sort();
    expect(direct).toEqual([
      "agents/components/agent-runtime-place.tsx",
      // Picks runtimes for the order itself.
      "agents/components/tabs/runtime-order-tab.tsx",
    ]);
  });
});
