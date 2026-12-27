// Fails when the deployed commit ships UI changes that the Doop Baseline does not show yet.
// The record is the `doop-baseline` branch: move it to the deployed commit after updating the
// Baseline page. Usage: node scripts/doop-baseline.mjs <deployed-sha> [recorded-ref]
import { execFileSync } from "node:child_process";
import { appendFileSync, realpathSync } from "node:fs";
import { fileURLToPath } from "node:url";

const UI = ["apps/web", "packages/views", "packages/ui", ":(exclude)**/*.test.*", ":(exclude)**/__tests__/**"];
const LIMIT = 40;

export function check(deployed, recorded = "origin/doop-baseline", cwd = process.cwd()) {
  const git = (...args) => execFileSync("git", args, { cwd, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }).trim();
  const resolve = (ref) => {
    try {
      return git("rev-parse", "--verify", "--quiet", `${ref}^{commit}`);
    } catch {
      return "";
    }
  };
  const to = resolve(deployed);
  const from = resolve(recorded);
  if (!to) return { ok: false, report: `Deployed commit ${deployed || "(empty)"} is not in this checkout.` };
  if (!from) return { ok: false, from, to, title: "Doop Baseline branch is missing", report: `No Baseline is recorded: the branch ${recorded} does not exist.\nFix: publish the Baseline for ${to.slice(0, 9)}, then run\ngit push origin ${to}:refs/heads/doop-baseline` };
  const short = (sha) => sha.slice(0, 9);
  // A rollback leaves the Baseline ahead of what runs, which is stale too.
  const lines = (range) => git("log", "--no-merges", "--format=%h %s", range, "--", ...UI).split("\n").filter(Boolean);
  const missing = lines(`${from}..${to}`);
  const extra = lines(`${to}..${from}`);
  if (!missing.length && !extra.length) {
    return { ok: true, report: `Baseline ${short(from)} shows the UI of deployed ${short(to)}.` };
  }
  const list = (title, commits) =>
    commits.length
      ? [`${title} (${commits.length}):`, ...commits.slice(0, LIMIT).map((c) => `- ${c}`), ...(commits.length > LIMIT ? [`- and ${commits.length - LIMIT} more`] : [])]
      : [];
  return {
    ok: false,
    from, to,
    files: git("diff", "--name-only", from, to, "--", ...UI).split("\n").filter(Boolean),
    title: "Doop Baseline is behind",
    report: [
      `Doop Baseline is behind: it records ${short(from)}, the deploy is ${short(to)}.`,
      ...list("Shipped UI changes missing from Baseline", missing),
      ...list("Changes on Baseline that are not deployed", extra),
      `Fix: update the Baseline page on the Doop canvas against the running app, then run`,
      `git push ${extra.length ? "--force-with-lease " : ""}origin ${to}:refs/heads/doop-baseline`,
    ].join("\n"),
  };
}

// Compare both real paths: Node may or may not resolve symlinks in import.meta.url and argv[1].
if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  const receipt = check(process.argv[2], process.argv[3]);
  const { ok, title = "Doop Baseline check failed", report } = receipt;
  console.log(report);
  if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, `### Doop Baseline\n\n${report}\n`);
  if (!ok) {
    if (process.env.BASELINE_CREATE_CHORE === "true" && receipt.to) {
      let result;
      try {
        const { ensureChore } = await import("./doop-baseline-chore.mjs");
        result = ensureChore(receipt, `${process.env.GITHUB_SERVER_URL}/${process.env.GITHUB_REPOSITORY}/actions/runs/${process.env.GITHUB_RUN_ID}`);
      } catch (error) {
        result = `FAILED to create/update Baseline chore: ${error.message}`;
        console.error(result);
      }
      console.log(result);
      if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, `\n${result}\n`);
    }
    if (process.env.GITHUB_ACTIONS) console.log(`::error title=${title}::${report.split("\n")[0]}`);
    process.exitCode = 1;
  }
}
