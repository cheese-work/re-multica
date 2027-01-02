import assert from "node:assert/strict";
import { test } from "node:test";
import { chromium } from "@playwright/test";
import { setUpstreamUiClock, uiResponse } from "../e2e/fixtures/upstream-ui.mjs";
import { captureUiScreen } from "./ui-compare-capture.mjs";
import { compareCaptures } from "./ui-compare.mjs";

for (const [width, height] of [[1440, 900], [390, 844]]) {
  test(`checks Settings controls across scroll heights at ${width}px`, async () => {
    const browser = await chromium.launch({ executablePath: process.env.UI_CHROMIUM_EXECUTABLE });
    try {
      const page = await browser.newPage({ viewport: { width, height } });
      const capture = async (button, helpOffset = 0) => {
        await page.setViewportSize({ width, height });
        await page.setContent(`
          <style>
            body { margin: 0; overflow: hidden; }
            main { display: flex; flex-direction: column; height: 100dvh; }
            section { overflow-y: auto; flex: 1; }
            .fixed { height: 80px; overflow: auto; }
            .clipped { height: 0; overflow: hidden; }
            .spacer { height: 1000px; }
            .addition { height: 96px; }
            aside { position: fixed; left: 0; bottom: ${helpOffset}px; }
          </style>
          <aside><button>Help</button></aside>
          <main>
            <h1>Settings</h1>
            <section>
              <div class="spacer"></div>
              <div class="fixed">
                <div class="spacer"></div>
                <h2>Danger zone</h2>
                ${button}
                <div class="clipped"><button>Hidden control</button></div>
              </div>
            </section>
          </main>
        `);
        return { settings: await captureUiScreen(page) };
      };

      const upstream = await capture("<button>Delete account</button>");
      const removed = await capture("");
      assert.deepEqual(compareCaptures(upstream, removed), [
        { screen: "settings", kind: "missing", role: "button", name: "Delete account" },
      ]);
      assert.ok(upstream.settings.find(({ name }) => name === "Delete account").y > height);
      assert.ok(!upstream.settings.some(({ name }) => name === "Hidden control"));

      const added = await capture('<button>Delete account</button><div class="addition"><button>New action</button></div>');
      assert.ok(added.settings.find(({ name }) => name === "Help").y -
        upstream.settings.find(({ name }) => name === "Help").y > 24);
      assert.deepEqual(compareCaptures(upstream, added), []);

      const movedHelp = await capture("<button>Delete account</button>", 48);
      assert.deepEqual(compareCaptures(upstream, movedHelp), [
        { screen: "settings", kind: "moved", role: "button", name: "Help" },
      ]);
    } finally {
      await browser.close();
    }
  });
}

test("reports the project Issues count clipped by the mobile header", async () => {
  const browser = await chromium.launch({ executablePath: process.env.UI_CHROMIUM_EXECUTABLE });
  try {
    const page = await browser.newPage({ viewport: { width: 390, height: 844 } });
    const capture = async (width) => {
      await page.setContent(`
        <div style="overflow-x: auto; width: ${width}px">
          <button role="tab" style="display: flex; gap: 6px; width: 75px; padding: 10px; box-sizing: border-box">
            Issues <span>1</span>
          </button>
        </div>`);
      return { "project-overview-390-light": await captureUiScreen(page) };
    };
    const upstream = await capture(75);
    const clipped = await capture(50);
    assert.deepEqual(compareCaptures(upstream, clipped), [
      { screen: "project-overview-390-light", kind: "clipped", role: "tab", name: "Issues 1" },
    ]);
    assert.deepEqual(compareCaptures(clipped, clipped), []);
  } finally {
    await browser.close();
  }
});

test("keeps the Inbox button name stable across capture dates", async () => {
  const browser = await chromium.launch({ executablePath: process.env.UI_CHROMIUM_EXECUTABLE });
  const screen = "inbox-390-light";
  const [notice] = uiResponse("/api/inbox");
  try {
    const capture = async (systemTime, showButton = true) => {
      const context = await browser.newContext({ viewport: { width: 390, height: 844 } });
      try {
        await context.clock.setFixedTime(new Date(systemTime));
        await setUpstreamUiClock(context);
        const page = await context.newPage();
        await page.setContent(`
          <main></main>
          <script>
            setTimeout(() => {
              const age = Math.floor((Date.now() - Date.parse(${JSON.stringify(notice.created_at)})) / 86400000);
              if (${showButton}) {
                const button = document.createElement("button");
                button.textContent = ${JSON.stringify(notice.title)} + " " + age + "d";
                document.querySelector("main").append(button);
              }
              document.documentElement.dataset.ready = "true";
            }, 20);
          </script>
        `);
        await page.locator('html[data-ready="true"]').waitFor({ state: "attached", timeout: 3000 });
        return { [screen]: await captureUiScreen(page) };
      } finally {
        await context.close();
      }
    };

    const upstreamTime = "2027-01-01T09:00:00Z";
    const forkTime = "2027-01-02T09:00:00Z";
    const upstream = await capture(upstreamTime);
    const fork = await capture(forkTime);
    const removed = await capture(forkTime, false);
    const name = "Release review update 2d";
    assert.deepEqual(fork[screen].map((control) => control.name), [name]);
    assert.deepEqual(compareCaptures(upstream, fork), []);
    assert.deepEqual(compareCaptures(upstream, removed), [
      { screen, kind: "missing", role: "button", name },
    ]);
  } finally {
    await browser.close();
  }
});
