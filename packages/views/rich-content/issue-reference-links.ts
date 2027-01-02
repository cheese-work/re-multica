import type { Element, Root } from "hast";
import { detectLinks, rangesOverlap } from "@multica/ui/markdown/linkify";

interface IssueReference {
  kind: "comment" | "file" | "run";
  href: string;
  label?: string;
}

export type IssueReferenceResolver = (prefix: string) => IssueReference | undefined;

/** Attachment targets come newest first so identical files resolve to the newest match. */
export function createIssueReferenceResolver(
  targets: readonly (IssueReference & { id: string; sha256?: string })[],
): IssueReferenceResolver {
  const normalized = targets.map(({ id, sha256, ...target }) => ({
    id: id.toLowerCase(),
    compactId: id.replaceAll("-", "").toLowerCase(),
    sha256: sha256?.toLowerCase(),
    target,
  }));
  const cache = new Map<string, IssueReference | undefined>();
  return (rawPrefix) => {
    const prefix = rawPrefix.toLowerCase();
    if (!cache.has(prefix)) {
      const dashed = prefix.includes("-");
      let unique: (typeof normalized)[number] | undefined;
      for (const entry of normalized) {
        const matches = dashed
          ? entry.id.startsWith(prefix)
          : entry.compactId.startsWith(prefix) || entry.sha256?.startsWith(prefix);
        if (!matches) continue;
        if (!unique) unique = entry;
        else if (!entry.sha256 || unique.sha256 !== entry.sha256) {
          unique = undefined;
          break;
        }
      }
      cache.set(prefix, unique?.target);
    }
    return cache.get(prefix);
  };
}

const referencePattern = /(?:[a-f\d]{8}(?:-[a-f\d]{1,12}){1,4}|[a-f\d]{8,64})/.source;
const prefixPattern = new RegExp(String.raw`(?<![\p{L}\p{N}_./-])${referencePattern}(?![\p{L}\p{N}_/-]|\.[\p{L}\p{N}])`, "giu");
const inlinePrefix = new RegExp(`^${referencePattern}$`, "i");
const blocked = new Set(["a", "pre", "math", "button", "textarea"]);

function chip(value: string, { href, kind, label }: IssueReference): Element {
  return {
    type: "element",
    tagName: "a",
    properties: { href, dataIssueReference: kind, title: value },
    children: [{ type: "text", value: label || value }],
  };
}

/** Run on sanitized HTML so Markdown and raw HTML links, URLs and fences are already structural. */
export function rehypeIssueReferences(resolve: IssueReferenceResolver) {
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
        const reference = child.children.length === 1 && text?.type === "text" && inlinePrefix.test(text.value)
          ? resolve(text.value)
          : undefined;
        return reference && text?.type === "text" ? [chip(text.value, reference)] : [child];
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
        const reference = resolve(value);
        if (!reference) continue;
        if (start > offset) parts.push({ type: "text", value: child.value.slice(offset, start) });
        parts.push(chip(value, reference));
        offset = end;
      }
      if (!offset) return [child];
      if (offset < child.value.length) parts.push({ type: "text", value: child.value.slice(offset) });
      return parts;
    });
  }
  return visit;
}
