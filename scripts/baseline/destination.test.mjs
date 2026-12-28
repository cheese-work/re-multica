import assert from "node:assert/strict";
import test from "node:test";
import { baselineDestination } from "./destination.mjs";

const env = {
  BASELINE_DOOP_CANVAS_URL: "https://design.example/c/canvas-id?page=baseline",
  BASELINE_DOOP_MCP_SERVER: "baseline",
};
const server = { url: "https://mcp.example/api/mcp", headers: { Authorization: "Bearer test" } };
const config = () => ({ mcpServers: { baseline: server, doop: { url: "https://doop.design/mcp" } } });

test("uses the selected canvas, page and connector", () => {
  const destination = baselineDestination(env, config);
  assert.equal(destination.canvas, "canvas-id");
  assert.equal(destination.page, "baseline");
  assert.equal(destination.server, server);
});

test("refuses the legacy canvas before reading credentials", () => {
  assert.throws(() => baselineDestination({
    ...env,
    BASELINE_DOOP_CANVAS_URL: "https://DOOP.design./c/old?page=baseline",
  }, () => assert.fail("read credentials for a legacy URL")), /read-only Doop host/);
});

test("refuses a legacy, missing or insecure MCP connector", () => {
  assert.throws(() => baselineDestination({ ...env, BASELINE_DOOP_MCP_SERVER: "doop" }, config), /read-only Doop host/);
  assert.throws(() => baselineDestination(env, () => ({})), /no URL/);
  assert.throws(() => baselineDestination(env, () => ({
    mcpServers: { baseline: { url: "http://mcp.example/mcp" } },
  })), /must be an HTTPS URL/);
});

test("requires an explicit connector and page", () => {
  assert.throws(() => baselineDestination({ ...env, BASELINE_DOOP_MCP_SERVER: "" }, config), /Set BASELINE_DOOP_MCP_SERVER/);
  assert.throws(() => baselineDestination({
    ...env,
    BASELINE_DOOP_CANVAS_URL: "https://design.example/c/canvas-id",
  }, config), /must include a canvas and page/);
});
