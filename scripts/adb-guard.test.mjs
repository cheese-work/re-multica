import { execFileSync } from "node:child_process";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

test("agent adb policy and device selection", { skip: process.platform !== "linux" }, () => {
  const script = fileURLToPath(new URL("./adb-guard.test.py", import.meta.url));
  execFileSync("python3", ["-B", script], { stdio: "pipe" });
});
