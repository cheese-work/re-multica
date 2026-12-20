#!/usr/bin/env node
// Builds the fork changelog: every commit on the first-parent history of the
// current branch since the fork pin recorded in FORK-FEATURES.md, newest first,
// split into upstream syncs and fork deltas. Each entry carries its fork version
// (see release-stamp.mjs), PR and issue keys, a link and its diff size against
// the previous main commit. The web `/changelog` page renders the JSON.
//
//   node scripts/fork-changelog.mjs --out <file> [--optional]
//
// --optional turns "no git history here" (a shallow clone without the pin, a
// checkout without git) into a warning and removes any earlier output, so a
// build never shows another commit's changelog. FORK_ISSUE_URL, an https
// template such as https://tracker.example/issues/{key}, links issue keys.
import { execFileSync } from "node:child_process";
import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { releaseAt, stamp } from "./release-stamp.mjs";

const LOG_FORMAT = "%x1e%H%x1f%P%x1f%cI%x1f%s%x1f%b%x1f";
const SYNC = /\b(sync(ed)? upstream|upstream sync)\b/i;
const ISSUE_KEY = /\(([A-Z][A-Z0-9]+-\d+)\)/g;

const count = (text, word) => Number(text.match(new RegExp(`(\\d+) ${word}`))?.[1] ?? 0);

export function parseLog(text) {
  return text
    .split("\x1e")
    .filter((r) => r.trim())
    .map((r) => {
      const [sha, parents, date, subject, body, stat = ""] = r.split("\x1f");
      return {
        sha,
        parents: parents.split(" ").filter(Boolean),
        date,
        subject,
        body: body.trim(),
        stats: { files: count(stat, "files? changed"), insertions: count(stat, "insertions?"), deletions: count(stat, "deletions?") },
      };
    });
}

// A GitHub merge commit names the branch; its body's first line is the PR title.
function describe(c) {
  const merge = c.subject.match(/^Merge pull request #(\d+) from /);
  const raw = merge ? c.body.split("\n")[0] || c.subject : c.subject;
  const pr = merge ? Number(merge[1]) : Number(raw.match(/\(#(\d+)\)\s*(\[\w+\])?\s*$/)?.[1] ?? 0) || null;
  const title = raw
    .replace(/^\[\w+\]\s*/, "")
    .replace(/(\s*\(#\d+\)|\s*\[\w+\])+\s*$/, "")
    .trim();
  return { pr, title };
}

export function buildChangelog(commits, { baseRelease, releaseAt: releaseOf, repository, issueUrl = null }) {
  if (issueUrl !== null && !/^https:\/\/[^\s/@]+\/[^\s@]*\{key\}[^\s@]*$/.test(issueUrl)) {
    throw new Error("issue URL must be an https template with {key} and no credentials");
  }
  let release = baseRelease;
  const entries = [...commits].reverse().map((c) => {
    const { pr, title } = describe(c);
    const kind = SYNC.test(title) ? "upstream" : "fork";
    if (kind === "upstream") release = releaseOf(c.sha);
    return {
      sha: c.sha,
      date: c.date,
      version: stamp(release, c.date),
      kind,
      title,
      pr,
      issues: [...new Set([...title.matchAll(ISSUE_KEY)].map((m) => m[1]))],
      url: pr ? `${repository}/pull/${pr}` : `${repository}/commit/${c.sha}`,
      stats: c.stats,
    };
  });
  entries.reverse();
  return {
    schema: 1,
    repository,
    issue_url: issueUrl,
    head: entries[0] ? { sha: entries[0].sha, version: entries[0].version } : null,
    counts: { upstream: entries.filter((e) => e.kind === "upstream").length, fork: entries.filter((e) => e.kind === "fork").length },
    entries,
  };
}

export function forkPin(ledger) {
  const pin = ledger.match(/Fork `main` pin: `([0-9a-f]{40})`/)?.[1];
  if (!pin) throw new Error("FORK-FEATURES.md has no fork `main` pin");
  return pin;
}

// Rebuilt from host, owner and name only, so a token embedded in origin never
// reaches the public page.
export function repositoryUrl(remote) {
  const raw = remote.trim().replace(/^([^/:@]+@[^/:]+):(?!\/)/, "ssh://$1/");
  let url;
  try {
    url = new URL(raw);
  } catch {
    // Not a URL: refused below.
  }
  const path = url?.pathname.replace(/\.git$/, "").split("/").filter(Boolean) ?? [];
  if (!["https:", "ssh:"].includes(url?.protocol) || !url.hostname || path.length !== 2) {
    throw new Error("origin is not a browsable repository URL");
  }
  return `https://${url.hostname}/${path.join("/")}`;
}

function generate(cwd) {
  const git = (...args) => execFileSync("git", args, { cwd, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], maxBuffer: 64 << 20 });
  const root = git("rev-parse", "--show-toplevel").trim();
  const pin = forkPin(git("show", "HEAD:FORK-FEATURES.md"));
  const text = git("log", "--first-parent", "--diff-merges=first-parent", "--shortstat", `--format=${LOG_FORMAT}`, `${pin}..HEAD`);
  const log = buildChangelog(parseLog(text), {
    baseRelease: releaseAt(pin, root),
    releaseAt: (sha) => releaseAt(sha, root),
    repository: repositoryUrl(git("remote", "get-url", "origin")),
    issueUrl: process.env.FORK_ISSUE_URL || null,
  });
  return { ...log, base: pin };
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const args = process.argv.slice(2);
  const out = args[args.indexOf("--out") + 1];
  if (!args.includes("--out") || !out) throw new Error("usage: fork-changelog.mjs --out <file> [--optional]");
  let log;
  try {
    log = generate(process.cwd());
  } catch (err) {
    if (!args.includes("--optional")) throw err;
    rmSync(out, { force: true });
    console.warn(`fork-changelog: skipped, no usable git history (${String(err.message).split("\n")[0]})`);
    process.exit(0);
  }
  mkdirSync(dirname(resolve(out)), { recursive: true });
  writeFileSync(out, `${JSON.stringify(log, null, 2)}\n`);
}
