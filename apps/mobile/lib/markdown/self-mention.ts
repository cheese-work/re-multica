/**
 * Personal and broadcast mention highlight for the mobile markdown renderer
 * (RC-96, web: `.mention-self` in packages/views/rich-content).
 *
 * The viewer's own member mention and `@all` get a filled bold chip. The
 * enriched renderer cannot inject React per leaf, so the chip comes from two
 * native hooks:
 *   - `linkVariants` (per-URL link style): fill colour, ink colour, no
 *     underline. Link backgrounds have no corner radius, so the fill is square.
 *   - bold emphasis inside the link label, since variants cannot set weight.
 *     The link colour still wins over the bold colour on iOS and Android.
 */

// A label that is safe to wrap in `**`: no brackets, emphasis or escapes.
const SAFE_LABEL = String.raw`@[^\]\n*_\\` + "`" + String.raw`]*`;
// Inline code spans: the same backtick run opens and closes them.
const CODE_SPAN = /(`+)[\s\S]*?[^`]\1(?!`)|(`+)\2(?!`)/g;

function escapeRegex(value: string) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

export function emphasizeSelfMentions(markdown: string, viewerId: string | null) {
  if (!viewerId) return markdown;
  const self = new RegExp(
    String.raw`\[(${SAFE_LABEL})\]\((mention://(?:member/${escapeRegex(viewerId)}|all/[^)\s]*))\)`,
    "g",
  );
  const emphasize = (text: string) => text.replace(self, "[**$1**]($2)");

  let out = "";
  let last = 0;
  for (const code of markdown.matchAll(CODE_SPAN)) {
    out += emphasize(markdown.slice(last, code.index)) + code[0];
    last = code.index + code[0].length;
  }
  return out + emphasize(markdown.slice(last));
}

export function selfMentionLinkVariants(
  viewerId: string | null,
  colors: { color: string; backgroundColor: string },
): Record<string, { color: string; backgroundColor: string; underline: boolean }> {
  if (!viewerId) return {};
  const style = { ...colors, underline: false };
  return {
    [`^mention://member/${escapeRegex(viewerId)}$`]: style,
    "^mention://all/": style,
  };
}
