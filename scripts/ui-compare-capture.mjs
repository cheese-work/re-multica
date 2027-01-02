function hasClippedText(control, width, height) {
  const walker = document.createTreeWalker(control, NodeFilter.SHOW_TEXT);
  const range = document.createRange();
  for (let text = walker.nextNode(); text; text = walker.nextNode()) {
    if (!text.data.trim() || !text.parentElement.checkVisibility({
      opacityProperty: true, visibilityProperty: true,
    })) continue;
    let left = 0, right = width, top = 0, bottom = height;
    let visuallyHidden = false;
    for (let element = text.parentElement; element; element = element.parentElement) {
      const style = getComputedStyle(element);
      if (style.clip !== "auto" || style.clipPath !== "none") {
        visuallyHidden = true;
        break;
      }
      const bounds = element.getBoundingClientRect();
      if (style.overflowX !== "visible" && element.clientWidth) {
        left = Math.max(left, bounds.left + element.clientLeft);
        right = Math.min(right, bounds.left + element.clientLeft + element.clientWidth);
      }
      if (style.overflowY !== "visible" && element.clientHeight) {
        top = Math.max(top, bounds.top + element.clientTop);
        bottom = Math.min(bottom, bounds.top + element.clientTop + element.clientHeight);
      }
    }
    if (visuallyHidden) continue;
    range.selectNodeContents(text);
    for (const rect of range.getClientRects()) {
      if (rect.width <= 1 || rect.height <= 1) continue;
      // Glyph bounds can overhang a line box slightly, even without clipping.
      if (rect.left < left - 1 || rect.right > right + 1 ||
          rect.top < top - 2 || rect.bottom > bottom + 2) return true;
    }
  }
  return false;
}

const roles = new Set([
  "button", "link", "heading", "tab", "textbox", "combobox", "checkbox",
  "switch", "radio", "columnheader", "menuitem", "menuitemcheckbox", "menuitemradio",
]);

async function visibleControls(page, width, height) {
  const session = await page.context().newCDPSession(page);
  try {
    const { nodes } = await session.send("Accessibility.getFullAXTree");
    const controls = [];
    for (const node of nodes) {
      const role = node.role?.value;
      const name = node.name?.value;
      if (node.ignored || !name || !roles.has(role) || !node.backendDOMNodeId) continue;
      const element = await session.send("DOM.resolveNode", { backendNodeId: node.backendDOMNodeId });
      const objectId = element.object.objectId;
      if (!objectId) continue;
      const { result } = await session.send("Runtime.callFunctionOn", {
        objectId,
        returnByValue: true,
        functionDeclaration: `function(width, height) {
          if (!(this instanceof Element) || !this.checkVisibility({ opacityProperty: true, visibilityProperty: true })) return;
          const box = this.getBoundingClientRect();
          let left = Math.max(box.left, 0), top = Math.max(box.top, 0);
          let right = Math.min(box.right, width), bottom = Math.min(box.bottom, height);
          for (let parent = this.parentElement; parent; parent = parent.parentElement) {
            const style = getComputedStyle(parent);
            const clip = parent.getBoundingClientRect();
            if (style.overflowX !== "visible") {
              left = Math.max(left, clip.left);
              right = Math.min(right, clip.right);
            }
            if (style.overflowY !== "visible") {
              top = Math.max(top, clip.top);
              bottom = Math.min(bottom, clip.bottom);
            }
          }
          if (right - left >= 2 && bottom - top >= 2) {
            const { shift, tops } = globalThis[Symbol.for("multica.ui-compare.viewportProbe")];
            const followsBottom = Math.abs(tops.get(this) - box.top - shift) <= 1;
            return {
              x: left, y: top, width: right - left, height: bottom - top,
              ...(followsBottom && { bottomOffset: height - bottom }),
              ...((${hasClippedText})(this, width, height) && { textClipped: true }),
            };
          }
        }`,
        arguments: [{ value: width }, { value: height }],
      });
      if (result.value) controls.push({ role, name, ...result.value });
    }
    return controls;
  } finally {
    await session.detach();
  }
}

async function fitScrollHeight(page) {
  const { width } = page.viewportSize();
  for (let pass = 0; pass < 5; pass += 1) {
    const { height, expanded } = await page.evaluate(() => {
      const scrollports = [];
      // Expand children first so outer scrollports see their full content height.
      const elements = [...document.body.querySelectorAll("*")].reverse();
      for (const element of elements) {
        if (!(element instanceof HTMLElement) || element.clientHeight === 0 ||
            element.scrollHeight <= element.clientHeight ||
            !["auto", "scroll"].includes(getComputedStyle(element).overflowY) ||
            !element.checkVisibility({ opacityProperty: true, visibilityProperty: true })) continue;
        const box = element.getBoundingClientRect();
        if (box.right <= 0 || box.left >= window.innerWidth) continue;

        const height = element.offsetHeight + element.scrollHeight - element.clientHeight;
        element.style.setProperty("box-sizing", "border-box", "important");
        element.style.setProperty("min-height", `${height}px`, "important");
        scrollports.push(element);
      }
      // The app shell can clip the main scrollport without making the document scroll.
      const height = scrollports.reduce(
        (bottom, element) => Math.max(bottom, element.getBoundingClientRect().bottom),
        document.scrollingElement.scrollHeight,
      );
      return { height: Math.ceil(height), expanded: scrollports.length > 0 };
    });
    const viewportHeight = page.viewportSize().height;
    if (!expanded && height <= viewportHeight) return;
    if (height > 16_000) break;
    if (height > viewportHeight) await page.setViewportSize({ width, height });
  }
  throw new Error("Could not fit the vertical scroll content in the capture viewport");
}

export async function captureUiScreen(page, screenshotPath) {
  await fitScrollHeight(page);
  const { width, height } = page.viewportSize();
  // Measure which controls follow the viewport bottom, including flex layouts.
  // Capture and clip against the fitted viewport after restoring it.
  const shift = 80;
  await page.setViewportSize({ width, height: height + shift });
  await page.evaluate((shift) => {
    const tops = new WeakMap();
    for (const element of document.body.querySelectorAll("*")) {
      tops.set(element, element.getBoundingClientRect().top);
    }
    globalThis[Symbol.for("multica.ui-compare.viewportProbe")] = { shift, tops };
  }, shift);
  await page.setViewportSize({ width, height });
  try {
    const controls = await visibleControls(page, width, height);
    await page.screenshot({ path: screenshotPath, animations: "disabled" });
    return controls;
  } finally {
    await page.evaluate(() => delete globalThis[Symbol.for("multica.ui-compare.viewportProbe")]);
  }
}
