import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const script = fileURLToPath(new URL("cd-activity.sh", import.meta.url));

test("CD activity wrapper preserves shell options and propagates admission refusal", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "cd-activity-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const step = join(dir, "step with spaces");
  const launcher = join(dir, "activity launcher");
  const run = (configured, required = "") => spawnSync("bash", [script, step], {
    env: { ...process.env, CD_ACTIVITY_LAUNCHER: configured, CD_ACTIVITY_REQUIRED: required }, encoding: "utf8",
  });

  writeFileSync(step, "false | true\necho unexpected\n");
  assert.equal(run("").status, 1);
  assert.equal(run("", "true").status, 2);
  writeFileSync(launcher, '#!/usr/bin/env bash\necho admitted\nexec "$@"\n', { mode: 0o700 });
  writeFileSync(step, "echo step\n");
  assert.equal(run(launcher).stdout, "admitted\nstep\n");

  writeFileSync(launcher, "#!/usr/bin/env bash\nexit 2\n");
  const refused = run(launcher);
  assert.equal(refused.status, 2);
  assert.equal(refused.stdout, "");
  assert.equal(run("relative").status, 2);
});

test("each self-hosted deployment job and the qualification build wrap their shell steps", () => {
  for (const [workflow, jobs, prefix] of [
    ["cd-deploy.yml", ["plan", "deploy", "verify", "renew-policy", "daemon-pin"], ""],
    ["cd-qualification.yml", ["build"], "tools/"],
  ]) {
    const yaml = readFileSync(new URL(`../.github/workflows/${workflow}`, import.meta.url), "utf8");
    assert.match(yaml, /\n  CD_ACTIVITY_REQUIRED: /);
    for (const job of jobs) {
      const block = yaml.split(`\n  ${job}:\n`)[1]?.split(/\n  [a-z][\w-]*:\n/)[0];
      assert.ok(block?.includes(`shell: bash ${prefix}scripts/cd-activity.sh {0}`), job);
    }
  }
});
