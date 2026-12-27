import { render, renderHook } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { InboxItem } from "@multica/core/types";
import en from "../../locales/en/inbox.json";
import zhHansInbox from "../../locales/zh-Hans/inbox.json";
import zhHansIssues from "../../locales/zh-Hans/issues.json";
import { InboxDetailLabel, useTypeLabels } from "./inbox-detail-label";

vi.mock("../../issues/components/status-icon", () => ({ StatusIcon: () => null }));
vi.mock("../../issues/components/priority-icon", () => ({ PriorityIcon: () => null }));
vi.mock("@multica/core/workspace/hooks", () => ({
  useActorName: () => ({ getActorName: () => "Someone" }),
}));
vi.mock("@multica/core/issue-statuses/hooks", () => ({
  // Leaf render test: stub the catalog the same way the other data hooks are
  // stubbed, so the component can be mounted without a QueryClientProvider.
  useIssueStatuses: () => ({
    statuses: [],
    activeStatuses: [],
    categoryOf: (key: string) => key,
    iconOf: () => null,
    colorOf: () => null,
    labelOf: (key: string) => key,
    entryOf: (key: string) =>
      key === "in_progress" ? { key, name: "In Progress" } : undefined,
    inCategory: () => [],
    isLoaded: true,
  }),
}));
// Scope note: stubbing the resolver keeps this suite about the ONE thing this
// component owns — which resolver it asks. The catalog stub above still hands
// back the English seed name for `in_progress`, so a component that went back
// to reading `entryOf(...).name` renders "In Progress" and fails here. What
// the real `useStatusLabel` does with a key (built-in through i18n, custom
// through the catalog) is its own contract, covered by `run-confirm.test.tsx`
// and `issues/utils/status-options.test.tsx`.
vi.mock("../../issues/utils/status-label", () => ({
  useStatusLabel: () => (key: string) =>
    key === "in_progress" ? "进行中" : key,
}));

// Resolve accessors against the REAL en locale rather than a stub, so this
// test fails if the unconfirmed case is ever re-pointed at a label that
// carries failure wording.
const questionLocale = vi.hoisted(() => ({ chinese: false }));
vi.mock("../../i18n", () => ({
  useLocale: () => "zh-Hans",
  useT: (namespace: string) => ({
    t: (accessor: (dict: unknown) => string, params?: Record<string, string>) => {
      const template = accessor(namespace === "issues" ? zhHansIssues : questionLocale.chinese ? zhHansInbox : en);
      if (!params || typeof template !== "string") return template;
      return template.replace(/\{\{(\w+)\}\}/g, (_, key: string) => params[key] ?? "");
    },
  }),
}));

function item(overrides: Partial<InboxItem> = {}): InboxItem {
  return {
    id: "inbox-1",
    workspace_id: "workspace-1",
    recipient_type: "member",
    recipient_id: "member-1",
    actor_type: "agent",
    actor_id: "agent-1",
    type: "new_comment",
    severity: "info",
    issue_id: null,
    title: "Quick create needs a check",
    body: null,
    issue_status: null,
    read: false,
    archived: false,
    created_at: "2026-07-27T08:00:00Z",
    details: null,
    ...overrides,
  };
}

describe("InboxDetailLabel quick-create outcomes", () => {
  const detail = "Couldn't confirm whether the issue was created.";

  it("does not frame an unconfirmed outcome as a failure", () => {
    // GH #5885 follow-up: reusing quick_create_failed rendered this row as
    // "Failed: Couldn't confirm...", asserting a failure never observed.
    const { container } = render(
      <InboxDetailLabel item={item({ type: "quick_create_unconfirmed", details: { error: detail } })} />,
    );

    expect(container.textContent).toBe(detail);
    expect(container.textContent).not.toMatch(/failed/i);
  });

  it("labels a confirmed failure as a failure without the raw runtime error", () => {
    // The raw error (stderr, colour codes) moved to the detail
    // pane's folded "Technical details"; the row only says it failed.
    const { container } = render(
      <InboxDetailLabel
        item={item({
          type: "quick_create_failed",
          details: { error: "codex app-server no progress timeout after 1m0s: [2mERROR[0m" },
        })}
      />,
    );

    expect(container.textContent).toBe(en.types.quick_create_failed);
  });

  it("falls back to the neutral type label when an unconfirmed row has no detail", () => {
    const { container } = render(
      <InboxDetailLabel item={item({ type: "quick_create_unconfirmed" })} />,
    );

    expect(container.textContent).toBe(en.types.quick_create_unconfirmed);
    expect(container.textContent).not.toMatch(/failed/i);
  });
});

describe("InboxDetailLabel sub-issues", () => {
  const label = (details: Record<string, unknown>) =>
    render(<InboxDetailLabel item={item({ type: "children_done", details: details as Record<string, string> })} />)
      .container.textContent;

  it("tells delivered sub-issues from closed ones", () => {
    expect(label({ total: 3 })).toBe(en.types.children_done);
    expect(label({ timing: "delivered", total: 3, undelivered: 0 })).toBe(en.labels.children_delivered);
    expect(label({ timing: "delivered", total: 3, undelivered: 1 })).toBe("Sub-issues stopped, 1 without delivering");
  });
});

describe("InboxDetailLabel localized values", () => {
  it("uses the localized built-in status instead of the English catalog seed", () => {
    const { container } = render(
      <InboxDetailLabel
        item={item({ type: "status_changed", details: { to: "in_progress" } })}
      />,
    );

    expect(container.textContent).toContain("进行中");
    expect(container.textContent).not.toContain("In Progress");
  });

  it("uses the translated priority label", () => {
    const { container } = render(
      <InboxDetailLabel
        item={item({ type: "priority_changed", details: { to: "high" } })}
      />,
    );

    expect(container.textContent).toContain("高");
    expect(container.textContent).not.toContain("High");
  });

  it("formats calendar dates with the selected UI locale", () => {
    const { container } = render(
      <InboxDetailLabel
        item={item({ type: "due_date_changed", details: { to: "2026-08-21" } })}
      />,
    );

    expect(container.textContent).toContain("8月21日");
    expect(container.textContent).not.toContain("Aug");
  });
});

describe("InboxDetailLabel in a truncated row", () => {
  // MUL-9407: an inline-flex wrapper is one atomic box. In a one-line row with
  // text-overflow: ellipsis the browser hides the whole box once it does not
  // fit, so the row read "Fy …". The label must stay plain inline text that
  // truncates character by character.
  it.each([
    ["status_changed", "in_progress"],
    ["priority_changed", "high"],
  ] as const)("renders %s as plain inline text with spaced words", (type, to) => {
    const { container } = render(<InboxDetailLabel item={item({ type, details: { to } })} />);
    const label = container.firstElementChild as HTMLElement;

    expect(label.className).not.toMatch(/\b(inline-)?flex\b/);
    expect(label.textContent).toMatch(/\S\s+\S/);
  });
});


describe("InboxDetailLabel agent questions", () => {
  it.each([
    [{ question_title: "Approve mock-up r3?", question_recommendation: "Approve", question_count: "1" }, "Approve mock-up r3? · Suggested: Approve"],
    [{ question_title: "Approve mock-up r3?", question_recommendation: "Approve", question_count: "2" }, "Approve mock-up r3? +1 · Suggested: Approve"],
    [{ question_title: "Which scope?", question_count: "4" }, "Which scope? +3"],
    [{ question_title: "Which scope?", question_count: "1" }, "Which scope?"],
    [{}, en.types.agent_question],
  ])("renders the question before optional recommendation: %j", (details, expected) => {
    const { container } = render(<InboxDetailLabel item={item({ type: "agent_question", details })} />);
    expect(container.textContent).toBe(expected);
    expect(container.firstElementChild?.className).not.toMatch(/\b(inline-)?flex\b/);
  });
});

it("localizes the suggested answer label in Chinese", () => {
  questionLocale.chinese = true;
  try {
    const { container } = render(<InboxDetailLabel item={item({ type: "agent_question", details: { question_title: "是否批准？", question_recommendation: "批准", question_count: "1" } })} />);
    expect(container.textContent).toBe("是否批准？ · 建议：批准");
  } finally {
    questionLocale.chinese = false;
  }
});

describe("inbox label refactor compatibility", () => {
  it("shows the translated label for a Managed Bot revocation alert", () => {
    questionLocale.chinese = true;
    try {
      const { container } = render(<InboxDetailLabel item={item({ type: "managed_github_revocation_failed" })} />);
      expect(container.textContent).toBe(zhHansInbox.types.managed_github_revocation_failed);
    } finally {
      questionLocale.chinese = false;
    }
  });

  it("keeps the complete localized type map", () => {
    expect(renderHook(() => useTypeLabels()).result.current).toEqual(en.types);
    questionLocale.chinese = true;
    try {
      expect(renderHook(() => useTypeLabels()).result.current).toEqual(zhHansInbox.types);
    } finally { questionLocale.chinese = false; }
  });
  it.each(["issue_assigned", "assignee_changed"] as const)("keeps %s with and without a named assignee", (type) => {
    const named = render(<InboxDetailLabel item={item({ type, details: { new_assignee_id: "person" } })} />);
    expect(named.container.textContent).toBe("Assigned to Someone");
    const unnamed = render(<InboxDetailLabel item={item({ type })} />);
    expect(unnamed.container.textContent).toBe(en.types[type]);
  });
  it.each(["start_date_changed", "due_date_changed"] as const)("keeps %s localized", (type) => {
    const { container } = render(<InboxDetailLabel item={item({type, details: {to: "2026-08-21"}})} />);
    expect(container.textContent).toContain("8月21日");
  });
});
