import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import { parseMap } from "@multica/core/docs/component-map";
import { I18nProvider } from "@multica/core/i18n/react";
import enDocs from "../locales/en/docs.json";
import enEditor from "../locales/en/editor.json";
import { ComponentMap } from "./component-map";
import { storefrontMap } from "./fixtures";

const api = vi.hoisted(() => ({ searchDocs: vi.fn(), getDoc: vi.fn() }));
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
  vi.restoreAllMocks();
  vi.clearAllMocks();
});

function mount(markdown = storefrontMap()) {
  api.searchDocs.mockResolvedValue({ docs: [] });
  const onEdit = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = (content: string) => (
    <QueryClientProvider client={client}>
      <I18nProvider locale="en" resources={{ en: { docs: enDocs, editor: enEditor } }}>
        <ComponentMap map={parseMap(content)!} onEdit={onEdit} />
      </I18nProvider>
    </QueryClientProvider>
  );
  const view = render(tree(markdown));
  // The list and the drawing both hold each box; the drawing comes second.
  const box = (id: string) =>
    [...view.container.querySelectorAll<HTMLElement>(`[data-map-id="storefront/${id}"]`)].at(-1)!;
  return { ...view, box, onEdit, update: (content: string) => view.rerender(tree(content)), user: userEvent.setup() };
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

  it.each(["TB", "LR"] as const)("redraws a %s map without losing focus or zoom", async (layout) => {
    const content = storefrontMap(layout);
    vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockReturnValue(800);
    vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(600);
    const { box, update, user } = mount(content);
    await waitFor(() => expect(box("cart").closest(".zoom-canvas")).toBeInTheDocument());

    const zoom = () => screen.getByText(/^\d+%$/).textContent;
    const initial = zoom();
    await user.click(screen.getByRole("button", { name: "Zoom in" }));
    const zoomed = zoom();
    expect(zoomed).not.toBe(initial);
    const cart = box("cart");
    cart.focus();

    update(content.replace("# Storefront", "# Storefront notes"));
    expect(cart).toHaveFocus();
    update(content.replace("\n\n## After the sale", "\n| `storefront/payments` | Payments | Timeouts | open | - | - |\n\n## After the sale"));

    await waitFor(() => expect(box("payments").closest(".zoom-canvas")).toBeInTheDocument());
    expect(box("cart")).toBe(cart);
    expect(cart).toHaveFocus();
    expect(zoom()).toBe(zoomed);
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
