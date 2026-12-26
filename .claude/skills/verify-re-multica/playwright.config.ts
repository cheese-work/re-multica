import { defineConfig } from "@playwright/test";
import "../../../e2e/env";

export default defineConfig({
  testDir: ".",
  testMatch: ["proof.spec.ts", "feature-map.spec.ts"],
  outputDir: "../../../test-results/verify-re-multica",
  timeout: 120_000,
  workers: 1,
  retries: 0,
  expect: { timeout: 30_000 },
  use: {
    baseURL: process.env.PLAYWRIGHT_BASE_URL ?? process.env.FRONTEND_ORIGIN ?? "http://localhost:3000",
    headless: true,
    trace: "on",
    screenshot: "on",
    ...(process.env.VERIFY_CHROME ? { channel: "chrome" } : {}),
  },
  projects: [
    { name: "desktop", use: { viewport: { width: 1440, height: 1000 } } },
    { name: "mobile", use: { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true } },
  ],
});
