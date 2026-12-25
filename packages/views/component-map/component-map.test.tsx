import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import { parseMap } from "@multica/core/docs/component-map";
import { I18nProvider } from "@multica/core/i18n/react";
import enCommon from "../locales/en/common.json";
import enDocs from "../locales/en/docs.json";
import enEditor from "../locales/en/editor.json";
import { ComponentMap } from "./component-map";
import { storefrontMap } from "./fixtures";

const api = vi.hoisted(() => ({
  searchDocs: vi.fn(),
  getDoc: vi.fn(),
  listIssues: vi.fn(),
  listInbox: vi.fn(),
  getAgentTaskSnapshot: vi.fn(),
  listIssuePullRequestSummaries: vi.fn(),
  listIssuePullRequests: vi.fn(),
}));
const events = vi.hoisted(() => new Map<string, (payload: unknown) => void>());
vi.mock("@multica/core/realtime", () => ({
  useWSEvent: (event: string, handler: (payload: unknown) => void) => events.set(event, handler),
}));
vi.mock("@multica/core/api", () => ({ api, ApiError: class extends Error {} }));
vi.mock("@multica/core/hooks", async (original) => ({ ...(await original<object>()), useWorkspaceId: () => "ws" }));
vi.mock("@multica/core/paths", async (original) => ({
  ...(await original<object>()),
  useWorkspacePaths: () => ({ docDetail: (id: string) => `/demo/docs/${id}` }),
}));
vi.mock("../navigation", () => ({
  AppLink: ({ children, href }: { children: React.ReactNode; href: string }) => <a href={href}>{children}</a>,
}));
vi.mock("../issues/components/issue-mention-card", () => ({ IssueMentionCard: () => null }));
vi.mock("../docs/components/doc-mention-card", () => ({ DocMentionCard: () => null }));

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

let client: QueryClient;

function mount(markdown = storefrontMap()) {
  api.searchDocs.mockResolvedValue({ docs: [] });
  const onEdit = vi.fn();
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <I18nProvider locale="en" resources={{ en: { common: enCommon, docs: enDocs, editor: enEditor } }}>
        <ComponentMap map={parseMap(markdown)!} onEdit={onEdit} />
      </I18nProvider>
    </QueryClientProvider>,
  );
  // The list and the drawing both hold each box; the drawing comes second.
  const box = (id: string) =>
    [...view.container.querySelectorAll<HTMLElement>(`[data-map-id="storefront/${id}"]`)].at(-1)!;
  return { ...view, box, onEdit, user: userEvent.setup() };
}
const panel = () => within(screen.getByRole("complementary"));

describe("ComponentMap", () => {
  it("walks, opens and closes by keyboard", async () => {
    const { box, user } = mount();
    box("catalog").focus();
    await user.keyboard("{ArrowRight}");
    expect(box("cart")).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(panel().getByRole("heading", { name: "Cart" })).toBeInTheDocument();

    // Enter again follows the first link of the component.
    const follow = vi.fn((event: Event) => event.preventDefault());
    panel().getByRole("link", { name: "Demo" }).addEventListener("click", follow);
    await user.keyboard("{Enter}");
    expect(follow).toHaveBeenCalledOnce();

    await user.keyboard("{ArrowDown}");
    expect(box("orders")).toHaveFocus();
    expect(panel().getByRole("heading", { name: "Orders" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(panel().getByText("Select a component to see its details.")).toBeInTheDocument();
    await waitFor(() => expect(box("orders")).toHaveFocus());
  });

  it("finds a component by name", async () => {
    const { box, user } = mount();
    box("catalog").focus();
    await user.keyboard("/");
    await user.keyboard("ord");
    expect(box("catalog").className).toContain("opacity-30");
    await user.keyboard("{Enter}");
    expect(box("orders")).toHaveFocus();
    expect(panel().getByRole("heading", { name: "Orders" })).toBeInTheDocument();
  });

  it("names the map of a neighbour that is not in this one", async () => {
    const { box, user } = mount();
    api.searchDocs.mockResolvedValue({ docs: [{ id: "sales" }] });
    api.getDoc.mockResolvedValue({
      id: "sales",
      title: "Sales map",
      content: "Map id: `storefront/sales`\n\n| Id | Name | Problem | Status | Step | Links |\n| --- | --- | --- | --- | --- | --- |\n| `storefront/reports` | Reports | Totals arrive late | open | - | - |\n",
    });
    await user.click(box("orders"));
    expect(await panel().findByRole("link", { name: /To Reports/ })).toHaveAttribute("href", "/demo/docs/sales");
    expect(panel().getByText("in Sales map")).toBeInTheDocument();
    expect(panel().getByRole("button", { name: /From Cart/ })).toHaveTextContent("basket · missing");
  });

  it("draws what a broken map has and says where it is broken", async () => {
    const markdown = storefrontMap("rows", "maybe");
    const line = markdown.split("\n").findIndex((text) => text.includes("| Cart |")) + 1;
    const { box, onEdit, user } = mount(markdown);
    expect(box("cart")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(`Line ${line}: unknown status "maybe"`);
    await user.click(screen.getByRole("button", { name: `Open line ${line} in Docs` }));
    expect(onEdit).toHaveBeenCalledWith(line);
  });
});

const ID = { catalog: "11111111-1111-4111-8111-111111111111", cart: "22222222-2222-4222-8222-222222222222", orders: "33333333-3333-4333-8333-333333333333" };
const mention = (n: string, id: string) => `[DEMO-${n}](mention://issue/${id})`;
const linkedMap = () =>
  storefrontMap()
    .replace("| 1 | - |", `| 1 | ${mention("1", ID.catalog)} |`)
    .replace("[Demo](https://example.com/cart)", mention("2", ID.cart))
    .replace("| done | - | - |", `| done | - | ${mention("3", ID.orders)} |`);
const issue = (id: string, identifier: string, status: string) => ({
  id,
  identifier,
  status,
  status_category: "started",
  updated_at: new Date().toISOString(),
});

function serve() {
  api.listIssues.mockResolvedValue({
    issues: [issue(ID.catalog, "DEMO-1", "blocked"), issue(ID.cart, "DEMO-2", "in_review"), issue(ID.orders, "DEMO-3", "todo")],
    total: 3,
  });
  api.listInbox.mockResolvedValue([{ issue_id: ID.orders, severity: "action_required", archived: false }]);
  api.getAgentTaskSnapshot.mockResolvedValue([]);
  api.listIssuePullRequestSummaries.mockResolvedValue({ pull_requests: [{ issue_id: ID.cart, state: "open", number: 91 }] });
  api.listIssuePullRequests.mockResolvedValue({ pull_requests: [{ number: 91, state: "open", checks_rollup: "failure" }] });
}

describe("ComponentMap live state", () => {
  it("writes the state on each box and dims the others under a filter", async () => {
    serve();
    const { box, user } = mount(linkedMap());
    await waitFor(() => expect(box("cart")).toHaveTextContent("Checks failed on #91"));
    expect(box("catalog")).toHaveTextContent("Blocked");
    expect(box("catalog").className).toContain("border-warning");
    expect(box("orders")).toHaveTextContent("Waits for you");

    // One call for all linked issues, and one pull request read for the one in review.
    expect(api.listIssues).toHaveBeenCalledExactlyOnceWith({ ids: [ID.catalog, ID.cart, ID.orders], limit: 100 });
    expect(api.listIssuePullRequests).toHaveBeenCalledExactlyOnceWith(ID.cart);

    const stuck = screen.getByRole("button", { name: "2 stuck" });
    expect(screen.getByRole("button", { name: "0 moving" })).toBeDisabled();
    await user.click(stuck);
    expect(stuck).toHaveAttribute("aria-pressed", "true");
    expect(box("orders").className).toContain("opacity-30");
    expect(box("cart").className).not.toContain("opacity-30");
    await user.click(stuck);
    expect(box("orders").className).not.toContain("opacity-30");
  });

  it("keeps the map and the last states when a request fails", async () => {
    serve();
    const { box, user } = mount(linkedMap());
    await waitFor(() => expect(box("catalog")).toHaveTextContent("Blocked"));
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    api.listIssuePullRequests.mockRejectedValue(new Error("down"));
    api.getAgentTaskSnapshot.mockRejectedValue(new Error("down"));
    await client.refetchQueries();
    expect(await screen.findByText(/Live state is out of date\. Last read just now/)).toBeInTheDocument();
    expect(box("catalog")).toHaveTextContent("Blocked");
    expect(box("cart")).toHaveTextContent("Checks failed on #91");

    serve();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument());
  });

  it("reads the issues again when one of them changes, and not for another", async () => {
    serve();
    const { box } = mount(linkedMap());
    await waitFor(() => expect(box("catalog")).toHaveTextContent("Blocked"));
    act(() => events.get("issue:updated")!({ issue: { id: "another" } }));
    expect(api.listIssues).toHaveBeenCalledOnce();
    act(() => events.get("comment:created")!({ comment: { issue_id: ID.catalog } }));
    await waitFor(() => expect(api.listIssues).toHaveBeenCalledTimes(2));
  });

  it("says so when the linked issues never load", async () => {
    serve();
    api.listIssues.mockRejectedValue(new Error("down"));
    const { box } = mount(linkedMap());
    expect(await screen.findByText("Some live state did not load.")).toBeInTheDocument();
    expect(box("catalog")).toBeInTheDocument();
    expect(screen.queryByRole("group", { name: "Filter the map" })).not.toBeInTheDocument();
  });

  it("does not call a list that never loaded out of date", async () => {
    serve();
    api.listInbox.mockRejectedValue(new Error("down"));
    const { box } = mount(linkedMap());
    expect(await screen.findByText("Some live state did not load.")).toBeInTheDocument();
    expect(box("catalog")).toHaveTextContent("Blocked");
    expect(box("orders")).not.toHaveTextContent("Waits for you");
  });

  it("asks for nothing when no component links an issue", () => {
    serve();
    mount();
    expect(api.listIssues).not.toHaveBeenCalled();
    expect(api.listInbox).not.toHaveBeenCalled();
    expect(screen.queryByRole("group", { name: "Filter the map" })).not.toBeInTheDocument();
  });
});
