/**
 * Personal and broadcast mention highlight (RC-96, design RC-84 Option A).
 *
 * Only the signed-in viewer's own member mention and `@all` get the
 * `mention-self` chip. Other members, agents, squads, plain `@name` text,
 * look-alike URLs and code stay as they were. The real auth store is used so
 * the viewer-switch and signed-out cases exercise the same subscription the
 * app uses.
 */
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createAuthStore, registerAuthStore } from "@multica/core/auth";
import type { ApiClient } from "@multica/core/api";
import type { User } from "@multica/core/types";
import { RichContent } from "./rich-content";

vi.mock("../i18n", async () => {
  const editor = (await import("../locales/en/editor.json")).default;
  return {
    useT: () => ({
      t: (select: (bundle: typeof editor) => string) => select(editor),
    }),
  };
});

vi.mock("../editor/link-hover-card", () => ({
  useLinkHover: () => ({}),
  LinkHoverCard: () => null,
}));

const VIEWER_ID = "f0c4c4cf-b6cd-4939-bfba-a5e14290c1ff";
const OTHER_ID = "8f14e45f-ceea-4d0e-a1a2-9b1c0d3e4f5a";
const STYLES = readFileSync(resolve(import.meta.dirname, "rich-content.css"), "utf8");
const TOKENS = readFileSync(resolve(import.meta.dirname, "../../ui/styles/tokens.css"), "utf8");
const CONTENT = [
  `[@ChEeSe](mention://member/${VIEWER_ID})`,
  `[@Other](mention://member/${OTHER_ID})`,
  `[@Agent](mention://agent/${VIEWER_ID})`,
  `[@Squad](mention://squad/${VIEWER_ID})`,
  "[@all](mention://all/all)",
].join(" ");

const authStore = createAuthStore({
  api: {} as ApiClient,
  storage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
});
registerAuthStore(authStore);

const signIn = (id: string) => authStore.setState({ user: { id } as User });
const selfChips = (root: HTMLElement) =>
  Array.from(root.querySelectorAll(".mention-self")).map((el) => el.textContent);

beforeEach(() => signIn(VIEWER_ID));
afterEach(() => authStore.setState({ user: null }));

describe("RichContent personal and broadcast mentions", () => {
  it.each(["compact", "document"] as const)(
    "highlights only the viewer's member mention and @all in %s content",
    (density) => {
      const { container } = render(<RichContent content={CONTENT} density={density} />);

      expect(selfChips(container)).toEqual(["@ChEeSe", "@all"]);
      for (const label of ["@Other", "@Agent", "@Squad"]) {
        expect(screen.getByText(label)).toHaveAttribute("class", "mention");
      }
    },
  );

  it("keeps the label as the accessible text, case unchanged", () => {
    render(<RichContent content={CONTENT} />);
    const chip = screen.getByText("@ChEeSe");

    expect(chip).toHaveTextContent(/^@ChEeSe$/);
    expect(chip).not.toHaveAttribute("aria-hidden");
    expect(chip.tagName).toBe("SPAN");
  });

  it("ignores plain text, look-alike URLs and code", () => {
    const { container } = render(
      <RichContent
        content={[
          "@ChEeSe and @all as plain text",
          `[@ChEeSe](mention://member/${VIEWER_ID}0)`,
          `[@ChEeSe](https://example.com/mention://member/${VIEWER_ID})`,
          `\`[@ChEeSe](mention://member/${VIEWER_ID})\``,
          "```\n[@all](mention://all/all)\n```",
        ].join("\n\n")}
      />,
    );

    expect(container.querySelector(".mention-self")).toBeNull();
  });

  it("does not treat a malformed broadcast link as @all", () => {
    const { container } = render(
      <RichContent content="[@all](mention://all/not-a-broadcast) [@all](mention://all/all/extra)" />,
    );
    expect(selfChips(container)).toEqual([]);
  });

  it("does not highlight anything without a session", () => {
    authStore.setState({ user: null });
    const { container } = render(<RichContent content={CONTENT} />);

    expect(container.querySelectorAll(".mention")).toHaveLength(5);
    expect(container.querySelector(".mention-self")).toBeNull();
  });

  it("follows viewer switches and sign-out", () => {
    const { container } = render(<RichContent content={CONTENT} />);

    act(() => signIn(OTHER_ID));
    expect(selfChips(container)).toEqual(["@Other", "@all"]);

    act(() => authStore.setState({ user: null }));
    expect(selfChips(container)).toEqual([]);
  });
});

describe("mention-self styles", () => {
  const rule = (selector: string) => {
    const start = STYLES.indexOf(`${selector} {`);
    expect(start).toBeGreaterThanOrEqual(0);
    return STYLES.slice(start, STYLES.indexOf("}", start));
  };

  it("paints the approved solid chip and wraps it per line", () => {
    const chip = rule(".rich-text-editor .mention.mention-self");

    expect(chip).toContain("background-color: var(--mention-self);");
    expect(chip).toContain("color: var(--mention-self-foreground);");
    expect(chip).toContain("font-weight: 700;");
    expect(chip).toContain("border-radius: var(--radius-md);");
    expect(chip).toContain("box-decoration-break: clone;");
  });

  it("falls back to an underline when the platform drops fills", () => {
    const at = STYLES.indexOf("@media (forced-colors: active), (prefers-contrast: more)");
    expect(at).toBeGreaterThanOrEqual(0);
    expect(STYLES.slice(at)).toMatch(/\.mention-self \{[^}]*text-decoration: underline;/);
  });

  // Approved values from the RC-84 v1.0 tokens frame: light #ffe787 / #282110,
  // dark #eab532 / #161107. Contrast must stay >= WCAG AA for body text.
  it.each([
    [":root", "#ffe787", "#282110"],
    [".dark", "#eab532", "#161107"],
  ])("defines %s tokens with AA contrast", (selector, fill, ink) => {
    const block = TOKENS.split(new RegExp(`^${selector.replace(".", "\\.")} \\{`, "m"))[1]!.split("\n}")[0]!;
    const value = (name: string) => block.match(new RegExp(`--${name}:\\s*(#[0-9a-f]{6});`))?.[1];

    expect(value("mention-self")).toBe(fill);
    expect(value("mention-self-foreground")).toBe(ink);
    expect(contrast(fill, ink)).toBeGreaterThanOrEqual(4.5);
  });
});

function contrast(a: string, b: string) {
  const lum = (hex: string) => {
    const [r, g, bl] = [1, 3, 5].map((i) => {
      const c = parseInt(hex.slice(i, i + 2), 16) / 255;
      return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
    }) as [number, number, number];
    return 0.2126 * r + 0.7152 * g + 0.0722 * bl;
  };
  const [hi, lo] = [lum(a), lum(b)].sort((x, y) => y - x) as [number, number];
  return (hi + 0.05) / (lo + 0.05);
}
