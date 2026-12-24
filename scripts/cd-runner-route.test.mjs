import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { route } from "./cd-runner-route.mjs";

const runner = (name, label, status = "online") => ({ name, status, labels: ["self-hosted", "Linux", "X64", label].map((n) => ({ name: n })) });
const env = { RUNNER_LABEL: "builder", ALLOWED_RUNNERS: "allowed-1,allowed-2" };

test("every listed carrier passes, so builds may use two runners", () => {
  const runners = [runner("allowed-1", "builder"), runner("allowed-2", "builder", "offline"), runner("other", "gate")];
  assert.deepEqual(route(runners, env), ["allowed-1", "allowed-2"]);
});

for (const [name, runners, message] of [
  ["a carrier the gate would refuse, even beside a listed one", [runner("allowed-1", "builder"), runner("stray", "builder")], /stray carries builder but the gate refuses it: .*not a listed build runner/],
  ["a label no runner carries any more", [runner("allowed-1", "gate")], /stays queued/],
  ["only offline carriers", [runner("allowed-1", "builder", "offline")], /stays queued/],
]) {
  test(`refuses ${name}`, () => assert.throws(() => route(runners, env), message));
}

test("command reads paged gh output from stdin and fails with workflow errors", () => {
  const run = (runners) =>
    spawnSync(process.execPath, [fileURLToPath(new URL("./cd-runner-route.mjs", import.meta.url))], {
      input: JSON.stringify([{ runners: [] }, { runners }]),
      env: { PATH: process.env.PATH, ...env },
      encoding: "utf8",
    });
  assert.equal(run([runner("allowed-1", "builder")]).status, 0);
  const refused = run([runner("stray", "builder")]);
  assert.equal(refused.status, 1);
  assert.match(refused.stderr, /^::error::stray/);
});
