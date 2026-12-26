// The MacBook job: when the deployment runs a commit whose UI the Baseline does not show, capture it
// on the throwaway stack (sample data only), publish it, and only then move doop-baseline.
// Usage: BASELINE_HOST=user@docker-host BASELINE_LIVE=https://deployment node scripts/baseline/auto.mjs
import { execFileSync, spawnSync } from "node:child_process";
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { check } from "../doop-baseline.mjs";

const { BASELINE_HOST: host, BASELINE_LIVE: live } = process.env;
if (!host || !live) throw new Error("set BASELINE_HOST and BASELINE_LIVE");
const state = process.env.BASELINE_STATE || join(homedir(), ".local/state/multica-baseline");
const here = dirname(fileURLToPath(import.meta.url));
const repo = join(here, "../..");
const issue = "RC-461";

const say = (text) => console.log(`${new Date().toISOString()} ${text}`);
const git = (...args) => execFileSync("git", args, { cwd: repo, encoding: "utf8" }).trim();
const ssh = (command) => spawnSync("ssh", ["-o", "BatchMode=yes", "-o", "ConnectTimeout=15", host, command], { stdio: "ignore" }).status === 0;
const run = (command, args) => spawnSync(command, args, { cwd: repo, stdio: "inherit" }).status === 0;

// One run at a time. A lock left by a killed run is taken over.
const lock = join(state, "lock");
mkdirSync(state, { recursive: true });
try {
  mkdirSync(lock);
} catch {
  try {
    process.kill(Number(readFileSync(join(lock, "pid"), "utf8")), 0);
    say("another run holds the lock");
    process.exit(0);
  } catch {
    say("taking over the lock of a dead run");
  }
}
writeFileSync(join(lock, "pid"), String(process.pid));
process.on("exit", () => rmSync(lock, { recursive: true, force: true }));

const health = await (await fetch(new URL("/health", live), { signal: AbortSignal.timeout(20000) })).json();
const { commit: sha, version } = health;
if (!/^[0-9a-f]{40}$/.test(sha) || !/^[\w.+-]+$/.test(version)) throw new Error("/health gave no usable commit and version");

git("fetch", "--quiet", "--prune", "origin");
// Cleanup is owed even when this commit is recorded or its capture already failed.
// Not a finding: the Mac just woke, is off the network, or the SSH key wants approval. Next time.
if (!ssh("true")) {
  say("the Docker host is not reachable");
  process.exit(0);
}
// A run cut off by sleep or a dropped connection can leave its stack. The stack itself says on the
// host that it is the job's, so nothing on this side can lose track of it. It stays, mark and config,
// until Docker has taken it down. Without build.log, `up` never ran.
if (!ssh('if [ "$(cat /tmp/baseline-stack/.baseline-owner 2>/dev/null)" = job ]; then cd /tmp/baseline-stack && { [ ! -e build.log ] || docker compose -p baseline --env-file stack.env -f docker-compose.selfhost.yml -f stack.yml down -v --rmi local; } && rm -rf /tmp/baseline-stack; fi')) {
  say("the job's stack could not be removed; the next run tries again");
  process.exit(1);
}
if (check(sha, "origin/doop-baseline", repo).ok) {
  say(`nothing to do: the Baseline shows ${sha.slice(0, 9)}`);
  process.exit(0);
}
// `failed` holds the report and stops another capture; `reported` exists once it was delivered.
const failed = join(state, `failed-${sha}`);
const reported = join(state, `reported-${sha}`);
const report = () => {
  if (run("multica", ["--profile", "re-cheese", "issue", "comment", "add", issue, "--content-file", failed, "--allow-external-file"])) writeFileSync(reported, "");
  else say("the report was not delivered; the next run sends it again");
};
if (existsSync(failed)) {
  if (!existsSync(reported)) report();
  say(`${sha.slice(0, 9)} already failed; delete ${failed} to try again`);
  process.exit(1);
}
process.env.BASELINE_OWNER = "job"; // run.sh writes it into the stack
if (!ssh("test ! -e /tmp/baseline-stack")) {
  say("a capture started by hand is using the Docker host");
  process.exit(0);
}

const out = join(state, "captures", sha.slice(0, 9));
rmSync(out, { recursive: true, force: true });
const step =
  !run(join(here, "run.sh"), [sha, version, out]) ? "capture" :
  !run(process.execPath, [join(here, "publish.mjs"), out, sha]) ? "publish" :
  !run("git", ["push", "origin", `${sha}:refs/heads/doop-baseline`]) ? "push of doop-baseline (never forced)" :
  "";

if (!step) {
  say(`done: doop-baseline is at ${sha.slice(0, 9)}`);
  process.exit(0);
}
// A screen lock makes the key agent refuse every SSH, the push included: try again later, report nothing.
if (!ssh("true")) {
  say(`the Docker host dropped during the ${step} step`);
  process.exit(0);
}
const scores = [];
for (const [screen] of Object.entries(JSON.parse(readFileSync(join(here, "titles.json"), "utf8")))) {
  for (const width of [1440, 390]) {
    const report = join(out, `${screen}-${width}`, "report.json");
    const percent = existsSync(report) ? JSON.parse(readFileSync(report, "utf8")).equalPercent : null;
    if (percent === null || percent < 99.99) scores.push(`- ${screen} ${width}: ${percent === null ? "not captured" : `${percent}%`}`);
  }
}
rmSync(reported, { force: true });
writeFileSync(failed, [
  `Baseline job on the MacBook (scripts/baseline/auto.mjs): the ${step} step failed for deployed \`${sha}\` (${version}).`,
  "`doop-baseline` was not moved, so the `baseline` job stays red. This is reported once for this commit.",
  ...scores,
  `Logs and pictures: \`${out}\` on the MacBook. To retry, delete \`${failed}\`.`,
].join("\n"));
say(`${step} failed`);
report();
process.exit(1);
