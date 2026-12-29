import type { Element, Root } from "hast";
import { detectLinks, rangesOverlap } from "@multica/ui/markdown/linkify";

export type IssueReferenceHref = (prefix: string) => string | undefined;

export function createIssueReferenceResolver(targets: readonly { keys: string[]; href: string }[]): IssueReferenceHref {
  const normalized = targets.map(({ keys, href }) => ({
    keys: keys.map((key) => key.replaceAll("-", "").toLowerCase()),
    href,
  }));
  const cache = new Map<string, string | undefined>();
  return (rawPrefix) => {
    const prefix = rawPrefix.toLowerCase();
    if (!cache.has(prefix)) {
      let unique: string | undefined;
      for (const { keys, href } of normalized) {
        if (!keys.some((key) => key.startsWith(prefix))) continue;
        if (unique !== undefined) {
          unique = undefined;
          break;
        }
        unique = href;
      }
      cache.set(prefix, unique);
    }
    return cache.get(prefix);
  };
}

const prefixPattern = /(?<![\p{L}\p{N}_.\/-])[a-f\d]{8,64}(?![\p{L}\p{N}_\/-]|\.[\p{L}\p{N}])/giu;
const inlinePrefix = /^[a-f\d]{8,64}$/i;
const blocked = new Set(["a", "pre", "math", "button", "textarea"]);

function chip(value: string, href: string): Element {
  return {
    type: "element",
    tagName: "a",
    properties: { href, dataIssueReference: true },
    children: [{ type: "text", value }],
  };
}

/** Run on sanitized HTML so Markdown and raw HTML links, URLs and fences are already structural. */
export function rehypeIssueReferences(resolve: IssueReferenceHref) {
  function visit(parent: Element | Root): void {
    parent.children = parent.children.flatMap((child): typeof parent.children => {
      if (child.type === "element") {
        if (blocked.has(child.tagName) ||
          (Array.isArray(child.properties.className) && child.properties.className.includes("katex"))) return [child];
        if (child.tagName !== "code") {
          visit(child);
          return [child];
        }
        const text = child.children[0];
        const href = child.children.length === 1 && text?.type === "text" && inlinePrefix.test(text.value)
          ? resolve(text.value)
          : undefined;
        return href && text?.type === "text" ? [chip(text.value, href)] : [child];
      }
      if (child.type !== "text") return [child];
      const matches = [...child.value.matchAll(prefixPattern)];
      if (!matches.length) return [child];
      const links = detectLinks(child.value);
      const parts: Array<Element | typeof child> = [];
      let offset = 0;
      for (const match of matches) {
        const value = match[0];
        const start = match.index;
        const end = start + value.length;
        if (links.some((link) => rangesOverlap({ start, end }, link))) continue;
        const href = resolve(value);
        if (!href) continue;
        if (start > offset) parts.push({ type: "text", value: child.value.slice(offset, start) });
        parts.push(chip(value, href));
        offset = end;
      }
      if (!offset) return [child];
      if (offset < child.value.length) parts.push({ type: "text", value: child.value.slice(offset) });
      return parts;
    });
  }
  return visit;
}
