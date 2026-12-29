import { execFileSync } from "node:child_process";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

test("review queue promotion and evidence checks", () => {
  const script = fileURLToPath(new URL("./review-queue.test.py", import.meta.url));
  execFileSync("python3", ["-B", script], { stdio: "pipe" });
});
