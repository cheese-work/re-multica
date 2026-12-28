// Runs inside the page: the live DOM plus the CSS rules it uses, with absolute asset URLs.
export function serialize() {
  const urls = new Set();
  const warnings = [];
  const absolute = (value, base) => {
    if (/^(data:|#)/.test(value)) return value;
    const url = new URL(value, base).href;
    urls.add(url);
    return url;
  };
  const rewrite = (css, base) =>
    css.replace(/url\(\s*(["']?)(.*?)\1\s*\)/g, (_, q, value) => `url("${absolute(value, base)}")`);

  // A selector stays when its element exists, whatever state (hover, ::before) it styles.
  const used = (selector) => {
    const bare = selector
      .replace(/::?-?[a-z-]*(before|after|placeholder|selection|marker|backdrop|scrollbar[a-z-]*|thumb|highlight)(\([^)]*\))?/g, "")
      .replace(/:(hover|focus-visible|focus-within|focus|active|visited)\b/g, "");
    try {
      return !!document.querySelector(bare.trim() || "*");
    } catch {
      return true;
    }
  };

  const fonts = new Set(
    [...document.fonts].filter((f) => f.status === "loaded").map((f) => `${f.family.replace(/["']/g, "")}|${f.weight}|${f.style}|${f.unicodeRange}`),
  );
  const fontKey = (s) =>
    `${s.getPropertyValue("font-family").replace(/["']/g, "")}|${s.getPropertyValue("font-weight") || "normal"}|${s.getPropertyValue("font-style") || "normal"}|${s.getPropertyValue("unicode-range") || "U+0-10FFFF"}`;

  const walk = (rules, base) =>
    [...rules]
      .map((rule) => {
        if (rule instanceof CSSImportRule) return rule.styleSheet ? walk(rule.styleSheet.cssRules, rule.styleSheet.href || base) : "";
        if (rule instanceof CSSFontFaceRule) return fonts.has(fontKey(rule.style)) ? rewrite(rule.cssText, base) : "";
        // The frame must not depend on who views it (hover, pointer, width): keep what matched here.
        if (rule instanceof CSSMediaRule) return matchMedia(rule.media.mediaText).matches ? walk(rule.cssRules, base) : "";
        if (rule instanceof CSSStyleRule) return used(rule.selectorText) ? rewrite(rule.cssText, base) : "";
        if (rule instanceof CSSGroupingRule) {
          const inner = walk(rule.cssRules, base);
          return inner ? `${rule.cssText.slice(0, rule.cssText.indexOf("{"))}{\n${inner}\n}` : "";
        }
        return rewrite(rule.cssText, base);
      })
      .filter(Boolean)
      .join("\n");

  const css = [...document.styleSheets, ...document.adoptedStyleSheets]
    .filter((sheet) => !sheet.disabled)
    .map((sheet) => {
      const body = walk(sheet.cssRules, sheet.href || location.href);
      const media = sheet.media?.mediaText;
      return !media || matchMedia(media).matches ? body : "";
    })
    .join("\n");

  const root = document.documentElement.cloneNode(true);
  const live = [document.documentElement, ...document.documentElement.querySelectorAll("*")];
  const copy = [root, ...root.querySelectorAll("*")];
  live.forEach((el, i) => {
    const to = copy[i];
    if (el.shadowRoot && el.tagName !== "NEXT-ROUTE-ANNOUNCER") {
      // Declarative shadow DOM: it renders without any script.
      const template = document.createElement("template");
      template.setAttribute("shadowrootmode", "open");
      const own = [...el.shadowRoot.styleSheets, ...el.shadowRoot.adoptedStyleSheets]
        .flatMap((sheet) => [...sheet.cssRules].map((rule) => rewrite(rule.cssText, location.href)));
      template.innerHTML = `${own.length ? `<style>${own.join("\n")}</style>` : ""}${el.shadowRoot.innerHTML.replace(/<style[\s\S]*?<\/style>/g, (m) => (own.length ? "" : m))}`;
      to.prepend(template);
    }
    // Scrollbar widths differ by browser: freeze the space this one reserves as padding.
    const computed = getComputedStyle(el);
    const gutter = el instanceof HTMLElement && el !== document.documentElement && /auto|scroll/.test(computed.overflowY)
      ? el.offsetWidth - el.clientWidth - parseFloat(computed.borderLeftWidth) - parseFloat(computed.borderRightWidth)
      : 0;
    if (gutter > 0) {
      const both = computed.scrollbarGutter.includes("both-edges");
      const set = (name, value) => to.style.setProperty(name, value, "important");
      set("scrollbar-width", "none");
      set("scrollbar-gutter", "auto");
      set("padding-left", `${parseFloat(computed.paddingLeft) + (both ? gutter / 2 : 0)}px`);
      set("padding-right", `${parseFloat(computed.paddingRight) + (both ? gutter / 2 : gutter)}px`);
    }
    if (el.scrollTop || el.scrollLeft) warnings.push(`scrolled ${el.tagName}.${el.getAttribute("class")?.slice(0, 40)}`);
    if (el instanceof HTMLInputElement) {
      to.setAttribute("value", el.value);
      to.toggleAttribute("checked", el.checked);
    } else if (el instanceof HTMLTextAreaElement) to.textContent = el.value;
    else if (el instanceof HTMLOptionElement) to.toggleAttribute("selected", el.selected);
    else if (el instanceof HTMLImageElement) {
      if (el.currentSrc) to.setAttribute("src", absolute(el.currentSrc, location.href));
      to.removeAttribute("srcset");
      to.removeAttribute("sizes");
      to.removeAttribute("loading");
    } else if (el instanceof HTMLCanvasElement) {
      warnings.push("canvas flattened to an image");
      const img = document.createElement("img");
      for (const a of el.attributes) img.setAttribute(a.name, a.value);
      img.src = el.toDataURL();
      to.replaceWith(img);
    } else if (el instanceof HTMLIFrameElement) warnings.push("iframe not captured");
    to.removeAttribute("autofocus"); // the app was blurred; a script-less frame would focus it again
    const style = to.getAttribute("style");
    if (style?.includes("url(")) to.setAttribute("style", rewrite(style, location.href));
  });
  // Parsing HTML joins neighbouring text nodes, which moves glyphs by a fraction: keep them apart.
  const texts = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const split = [];
  for (let node = texts.nextNode(); node; node = texts.nextNode()) {
    if (node.nextSibling?.nodeType === Node.TEXT_NODE && !node.parentElement.closest("textarea, title, option")) split.push(node);
  }
  for (const node of split) node.after(document.createComment(""));
  root.querySelectorAll("next-route-announcer, script, noscript, style, link, template:not([shadowrootmode]), base, meta:not([charset]):not([name=viewport])").forEach((el) => el.remove());
  const style = document.createElement("style");
  style.textContent = css;
  root.querySelector("head").append(style);
  return { html: `<!DOCTYPE html>\n${root.outerHTML}`, urls: [...urls], warnings };
}
