// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import { THEME } from "@/lib/theme";
import { emphasizeSelfMentions, selfMentionLinkVariants } from "./self-mention";

// `lib/theme` builds NAV_THEME from expo-router's themes; only THEME is read here.
vi.mock("expo-router", () => ({ DarkTheme: { colors: {} }, DefaultTheme: { colors: {} } }));

const VIEWER = "f0c4c4cf-b6cd-4939-bfba-a5e14290c1ff";
const OTHER = "8f14e45f-ceea-4d0e-a1a2-9b1c0d3e4f5a";
const COLORS = { color: "#282110", backgroundColor: "#ffe787" };

describe("emphasizeSelfMentions", () => {
  it("bolds only the viewer's member mention and @all", () => {
    const md = [
      `[@Me](mention://member/${VIEWER})`,
      `[@Other](mention://member/${OTHER})`,
      `[@Bot](mention://agent/${VIEWER})`,
      `[@Squad](mention://squad/${VIEWER})`,
      "[@all](mention://all/all)",
    ].join(" ");

    expect(emphasizeSelfMentions(md, VIEWER)).toBe(
      [
        `[**@Me**](mention://member/${VIEWER})`,
        `[@Other](mention://member/${OTHER})`,
        `[@Bot](mention://agent/${VIEWER})`,
        `[@Squad](mention://squad/${VIEWER})`,
        "[**@all**](mention://all/all)",
      ].join(" "),
    );
  });

  it("is a no-op without a session", () => {
    const md = `[@Me](mention://member/${VIEWER}) [@all](mention://all/all)`;
    expect(emphasizeSelfMentions(md, null)).toBe(md);
  });

  it("leaves plain text, look-alike URLs and inline code untouched", () => {
    const md = [
      "@Me and @all as plain text",
      `[@Me](mention://member/${VIEWER}0)`,
      `[@Me](https://example.com/mention://member/${VIEWER})`,
      `\`[@Me](mention://member/${VIEWER})\``,
      "``a ` [@all](mention://all/all) b``",
    ].join("\n");

    expect(emphasizeSelfMentions(md, VIEWER)).toBe(md);
  });

  it("does not re-wrap labels that already carry markdown syntax", () => {
    const md = `[@a*b](mention://member/${VIEWER})`;
    expect(emphasizeSelfMentions(md, VIEWER)).toBe(md);
  });
});

describe("selfMentionLinkVariants", () => {
  const hit = (variants: Record<string, unknown>, url: string) =>
    Object.keys(variants).some((pattern) => new RegExp(pattern).test(url));

  it("matches the viewer's member URL and @all only", () => {
    const variants = selfMentionLinkVariants(VIEWER, COLORS);

    expect(hit(variants, `mention://member/${VIEWER}`)).toBe(true);
    expect(hit(variants, "mention://all/all")).toBe(true);
    expect(hit(variants, `mention://member/${OTHER}`)).toBe(false);
    expect(hit(variants, `mention://agent/${VIEWER}`)).toBe(false);
    expect(hit(variants, `mention://member/${VIEWER}0`)).toBe(false);
    expect(hit(variants, "https://example.com/mention://all/all")).toBe(false);
  });

  it("follows a viewer switch", () => {
    const variants = selfMentionLinkVariants(OTHER, COLORS);
    expect(hit(variants, `mention://member/${OTHER}`)).toBe(true);
    expect(hit(variants, `mention://member/${VIEWER}`)).toBe(false);
  });

  it("fills without an underline", () => {
    for (const style of Object.values(selfMentionLinkVariants(VIEWER, COLORS))) {
      expect(style).toEqual({ ...COLORS, underline: false });
    }
  });

  it("returns no variants without a session", () => {
    expect(selfMentionLinkVariants(null, COLORS)).toEqual({});
  });
});

describe("mention-self theme tokens", () => {
  it.each(["light", "dark"] as const)("keeps AA contrast in %s", (scheme) => {
    const { mentionSelf, mentionSelfForeground } = THEME[scheme];
    expect(contrast(mentionSelf, mentionSelfForeground)).toBeGreaterThanOrEqual(4.5);
  });
});

function contrast(a: string, b: string) {
  const lum = (hsl: string) => {
    const [h, s, l] = hsl.match(/[\d.]+/g)!.map(Number) as [number, number, number];
    const k = (n: number) => (n + h / 30) % 12;
    const amp = (s / 100) * Math.min(l / 100, 1 - l / 100);
    const [r, g, bl] = [0, 8, 4].map((n) => {
      const c = l / 100 - amp * Math.max(-1, Math.min(k(n) - 3, 9 - k(n), 1));
      return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
    }) as [number, number, number];
    return 0.2126 * r + 0.7152 * g + 0.0722 * bl;
  };
  const [hi, lo] = [lum(a), lum(b)].sort((x, y) => y - x) as [number, number];
  return (hi + 0.05) / (lo + 0.05);
}
