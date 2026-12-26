#!/usr/bin/env node
// Writes apps/web/.fork-changelog/entries.json for the web image build: merged PRs
// on the qualified first-parent history plus the committed backfill. Any failure
// leaves no file, and /changelog then shows the fork section as unavailable. A failed
// deployment read only drops the deploy bars: /changelog then groups by day.
import { appendFileSync, mkdirSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { execFileSync } from "node:child_process";
import { dirname } from "node:path";
import { pathToFileURL } from "node:url";
import { fetchDeployments, versionLabel } from "./fork-changelog-deploys.mjs";
import { generateEntries, loadBackfill, optionsFromEnv, serializeEntries } from "./fork-changelog.mjs";

export const FETCH_DEADLINE_MS = 180_000;
const DEFAULT_START = "2026-12-21";

export function writeAtomically(path, text) {
  rmSync(path, { force: true });
  mkdirSync(dirname(path), { recursive: true });
  const temp = `${path}.${process.pid}.tmp`;
  try {
    writeFileSync(temp, text);
    renameSync(temp, path);
  } catch (error) {
    rmSync(temp, { force: true });
    throw error;
  }
}

const annotate = (message) => console.warn(`::warning::${message.replace(/%/g, "%25").replace(/\r/g, "%0D").replace(/\n/g, "%0A")}`);

// Deploy bars are optional and get only part of the time left, so a slow or failed read
// cannot cost the entries.
async function readDeploys(read, parent, budgetMs) {
  if (!read) return { list: null };
  const budget = new AbortController();
  let timer;
  const expired = new Promise((_, reject) => {
    timer = setTimeout(() => { budget.abort(); reject(new Error("the read exceeded its time budget")); }, Math.max(0, budgetMs));
  });
  try {
    return { list: await Promise.race([read(AbortSignal.any([parent, budget.signal])), expired]) };
  } catch (error) {
    return { list: null, problem: `Deploy bars unavailable for this build: ${error.message}` };
  } finally {
    clearTimeout(timer);
  }
}

export async function fetchChangelog({
  token, out, firstParent, repository, fetchImpl = fetch,
  generator = generateEntries, deployments = null, deadlineMs = FETCH_DEADLINE_MS, summaryPath,
  warning = annotate, note = console.log, ...options
}) {
  const controller = new AbortController();
  const started = performance.now();
  let timer;
  const checkDeadline = () => {
    if (controller.signal.aborted || performance.now() - started >= deadlineMs) throw new Error("3-minute deadline exceeded");
  };
  try {
    rmSync(out, { force: true });
    if (!token) throw new Error("GH_TOKEN is unavailable");
    if (!/^[\w.-]+\/[\w.-]+$/.test(repository ?? "")) throw new Error("Invalid repository");
    if (!Array.isArray(firstParent)) throw new Error("First-parent history is unavailable");
    const start = Date.parse(`${options.startDate ?? DEFAULT_START}T00:00:00+07:00`);
    if (Number.isNaN(start)) throw new Error("Invalid start date");
    const deadline = new Promise((_, reject) => {
      timer = setTimeout(() => {
        controller.abort();
        reject(new Error("3-minute deadline exceeded"));
      }, deadlineMs);
    });
    const work = async () => {
      const byNumber = new Map(); // pages sorted by update time can overlap; first seen wins
      let stop = false;
      for (let pageNumber = 1; !stop; pageNumber += 1) {
        checkDeadline();
        const url = new URL(`https://api.github.com/repos/${repository}/pulls`);
        url.search = new URLSearchParams({ state: "closed", base: "main", sort: "updated", direction: "desc", per_page: "100", page: String(pageNumber) });
        const response = await fetchImpl(url.href, {
          headers: { Authorization: `Bearer ${token}`, Accept: "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28" },
          signal: controller.signal,
        });
        if (!response.ok) throw new Error(`GitHub returned HTTP ${response.status}`);
        const items = await response.json();
        checkDeadline();
        if (!Array.isArray(items)) throw new Error("GitHub returned an invalid PR list");
        for (const pr of items) {
          const updated = Date.parse(pr.updated_at);
          if (Number.isNaN(updated)) throw new Error("GitHub returned an invalid update date");
          if (updated < start) { stop = true; break; }
          if (pr.merged_at && !byNumber.has(pr.number)) byNumber.set(pr.number, {
            number: pr.number, title: pr.title, body: pr.body, headRef: pr.head?.ref,
            mergeSha: pr.merge_commit_sha, mergedAt: pr.merged_at,
          });
        }
        if (!items.length || !/;\s*rel="next"/.test(response.headers?.get("link") ?? "")) stop = true;
      }
      const deploys = await readDeploys(deployments, controller.signal, (deadlineMs - (performance.now() - started)) / 2);
      checkDeadline();
      const result = generator({ prs: [...byNumber.values()], firstParent, deployments: deploys.list }, options);
      checkDeadline();
      writeAtomically(out, serializeEntries(result));
      checkDeadline();
      // Merged PRs were already checked at PR time; a plain log keeps builds free of annotations nobody can act on.
      for (const { number, message } of result.warnings) note(`PR #${number}: ${message}`);
      if (deploys.problem) warning(deploys.problem);
      if (summaryPath) {
        const { shown, hidden, byReason } = result.counts;
        appendFileSync(summaryPath, `### Fork changelog\n\nShown: ${shown}\n\nHidden: ${hidden}\n${Object.entries(byReason).sort().map(([reason, count]) => `\n- ${reason}: ${count}`).join("")}\n${deploys.problem ? `\n${deploys.problem}\n` : ""}`);
      }
      checkDeadline();
      return result;
    };
    return await Promise.race([work(), deadline]);
  } catch (error) {
    controller.abort();
    try { rmSync(out, { force: true }); } catch {}
    warning(`Fork entries unavailable for this build: ${error.message}`);
    if (summaryPath) {
      try { appendFileSync(summaryPath, "### Fork changelog\n\nFork entries unavailable for this build.\n"); } catch {}
    }
    return null;
  } finally {
    clearTimeout(timer);
  }
}

export async function main(argv, env, { fetchImpl = fetch, cwd = process.cwd() } = {}) {
  const started = performance.now();
  const args = {};
  let out = "apps/web/.fork-changelog/entries.json";
  try {
    for (let index = 0; index < argv.length; index += 2) {
      if (!argv[index].startsWith("--") || !argv[index + 1]) throw new Error("Invalid argument");
      args[argv[index].slice(2)] = argv[index + 1];
    }
    out = args.out ?? out;
    rmSync(out, { force: true });
    if (!env.GH_TOKEN) {
      await fetchChangelog({ token: env.GH_TOKEN, out, firstParent: [], summaryPath: env.GITHUB_STEP_SUMMARY, fetchImpl });
      return;
    }
    const options = { backfill: loadBackfill(), ...optionsFromEnv(env) };
    if (args.start) options.startDate = args.start;
    if (args["sync-prefix"]) options.syncPrefix = args["sync-prefix"];
    const sha = args.sha ?? env.GITHUB_SHA;
    if (!/^[a-f0-9]{40}$/.test(sha ?? "")) throw new Error("A qualified source SHA is required");
    const history = execFileSync("git", ["-C", cwd, "log", "--first-parent", "--format=%H%x00%cI%x00%B%x00", sha], {
      encoding: "utf8", timeout: FETCH_DEADLINE_MS, maxBuffer: 32 * 1024 * 1024,
    }).split("\0");
    const firstParent = [];
    for (let index = 0; index + 2 < history.length; index += 3) firstParent.push({ sha: history[index].trim(), time: history[index + 1], message: history[index + 2] });
    const repository = env.GITHUB_REPOSITORY;
    await fetchChangelog({ token: env.GH_TOKEN, out, firstParent, repository, fetchImpl,
      versionOf: (commit) => versionLabel(commit, { cwd }),
      deployments: (signal) => fetchDeployments({ token: env.GH_TOKEN, repository, fetchImpl, signal }),
      summaryPath: env.GITHUB_STEP_SUMMARY, deadlineMs: FETCH_DEADLINE_MS - (performance.now() - started), ...options });
  } catch (error) {
    try { rmSync(out, { force: true }); } catch {}
    annotate(`Fork entries unavailable for this build: ${error.message}`);
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) await main(process.argv.slice(2), process.env);
