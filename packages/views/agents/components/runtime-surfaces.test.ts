// @vitest-environment node
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

// An agent with a runtime order moves between runtimes and takes other model
// settings with it. A new place that shows or edits those values has to use
// agent-runtime-place, or say here why it shows none of them to a person.

const views = fileURLToPath(new URL("../..", import.meta.url));
const SHARED = /from "[./]*(agent-runtime-place|[\w./-]*\/agent-runtime-place)"|@multica\/core\/agents\/runtime-order"/;
const READS = /\bagent\??\.(runtime_id|model|thinking_level|service_tier)\b/;

// A reason is good only if the place does not show a person the runtime,
// model, thinking level or speed. "It shows the current one" is not a reason.
const NOTHING_SHOWN: Record<string, string> = {
  "agents/components/agent-detail-page.tsx": "shows none itself: the panel, the map and Where it runs do, from the shared source",
  "agents/components/agent-activity-hover-content.tsx": "derives presence; shows activity, no runtime or model",
  "agents/components/agent-apps-section.tsx": "passes the runtime to the Lark CLI notice, which uses the shared source",
  "agents/components/inspector/use-execution-controls.ts": "writes only; its callers are checked",
  "apps/components/app-agents-card.tsx": "CLI readiness wording only; the machine is named by the Lark CLI notice",
  "issues/components/inline-comment-run.tsx": "says why a run waits, by agent name",
  "issues/components/queued-agent-switch.ts": "sorts agents into available, busy and offline",
  "issues/hooks/use-quick-action-menu.ts": "whether a runtime is bound",
  "layout/panels/team-status.ts": "names a machine that has runs stuck on it, not where an agent runs",
  "projects/components/lead-agent-selector-list.tsx": "online dot and search only; nothing about the runtime is printed",
  "chat/components/use-chat-project-context-support.ts": "whether the runtime supports a feature",
  "runtimes/components/qoder-detail-page.tsx": "managed cloud agents cannot have an order",
};

const sources = readdirSync(views, { recursive: true, encoding: "utf8" })
  .filter((path) => /\.tsx?$/.test(path) && !/\.test\.|node_modules|^locales|^test\//.test(path))
  .map((path) => ({ path: relative(views, join(views, path)), text: readFileSync(join(views, path), "utf8") }));

describe("agent runtime and model surfaces", () => {
  const readers = sources.filter(({ text }) => READS.test(text));

  it("use the shared runtime order source, or are listed with a reason", () => {
    const unlisted = readers
      .filter(({ path, text }) => !SHARED.test(text) && !NOTHING_SHOWN[path])
      .map(({ path }) => path);
    expect(unlisted).toEqual([]);
  });

  it("list no file that stopped reading these values", () => {
    const paths = new Set(readers.map(({ path }) => path));
    expect(Object.keys(NOTHING_SHOWN).filter((path) => !paths.has(path))).toEqual([]);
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
