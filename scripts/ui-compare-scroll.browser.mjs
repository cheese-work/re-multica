import assert from "node:assert/strict";
import { test } from "node:test";
import { chromium } from "@playwright/test";
import { captureUiScreen } from "./ui-compare-capture.mjs";
import { compareCaptures } from "./ui-compare.mjs";

for (const [width, height] of [[1440, 900], [390, 844]]) {
  test(`reports a missing Settings button below the ${width}px viewport`, async () => {
    const browser = await chromium.launch({ executablePath: process.env.UI_CHROMIUM_EXECUTABLE });
    try {
      const page = await browser.newPage({ viewport: { width, height } });
      const capture = async (button) => {
        await page.setViewportSize({ width, height });
        await page.setContent(`
          <style>
            body { margin: 0; overflow: hidden; }
            main { display: flex; flex-direction: column; height: 100dvh; }
            section { overflow-y: auto; flex: 1; }
            .fixed { height: 80px; overflow: auto; }
            .clipped { height: 0; overflow: hidden; }
            .spacer { height: 1000px; }
          </style>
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

      const added = await capture("<button>Delete account</button><button>New action</button>");
      assert.deepEqual(compareCaptures(upstream, added), []);
    } finally {
      await browser.close();
    }
  });
}
