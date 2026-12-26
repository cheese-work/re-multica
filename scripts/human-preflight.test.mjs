import { execFileSync } from "node:child_process";
import { test } from "node:test";

test("human preflight checks", () => {
  execFileSync("python3", ["scripts/human-preflight.test.py"], { stdio: "pipe" });
});
