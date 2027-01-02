import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { test } from "node:test";

test("CI watcher reports only runner incidents and lints hosted jobs", () => {
  const path = fileURLToPath(new URL("./replay.test.py", import.meta.url));
  assert.match(execFileSync("python3", ["-B", path], { encoding: "utf8", stdio: ["ignore", "pipe", "inherit"] }),
    /runner incidents and hosted policy passed/);
});

test("main CI reports the exact attempt and routes individual causes", () => {
  const path = fileURLToPath(new URL("./test_main_ci_incidents.py", import.meta.url));
  execFileSync("python3", ["-B", path], { stdio: "inherit" });
});

test("queue wait counts only jobs that asked for our runners", () => {
  const path = fileURLToPath(new URL("./queue_wait.test.py", import.meta.url));
  assert.match(execFileSync("python3", ["-B", path], { encoding: "utf8", stdio: ["ignore", "pipe", "inherit"] }),
    /queue wait passed/);
});
