// @vitest-environment node
import { describe, expect, it } from "vitest";
import { RESOURCES } from "./index";

// Each server runs its own GitHub App, so UI copy takes the bot name from the
// server (`bot_login`) instead of spelling out the upstream one.
describe("bot name in UI copy", () => {
  it.each(Object.entries(RESOURCES))("%s does not hardcode the upstream bot", (_locale, resources) => {
    expect(JSON.stringify(resources)).not.toMatch(/multica(-ai)?\[bot\]/i);
  });
});
