#!/usr/bin/env node
// Says when upstream just shipped something that looks like work the fork still
// has open: an open pull request or a planned fork-features/ entry. It matches
// changed paths and title words only. No overlap, no output.
//
// Usage: node scripts/check-upstream-overlap.mjs [options], from the fork's checkout
//   --repo <owner/name>           fork on GitHub (default cheese-work/re-multica)
//   --upstream <ref>              fetched upstream branch (default upstream/main)
//   --upstream-repo <owner/name>  for links (default multica-ai/multica)
//   --since <git date>            upstream commits to look at (default "7 days ago")
//   --entries <dir|none>          planned entries (default fork-features)
//   --post                        comment each new overlap on its issue
// Fetch first:
//   git fetch https://github.com/multica-ai/multica.git +main:refs/remotes/upstream/main
// Running it daily with a window of days is safe: --post skips what an issue
// already says.

import { execFileSync } from "node:child_process";
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { parseArgs } from "node:util";

// Files every change touches in passing, so sharing one says nothing.
export const NOISE = /_test\.go$|\.(test|spec)\.|__tests__|testdata|fixtures|\.sql\.go$|(^|\/)(generated|locales|i18n|migrations)\/|\.(mdx?|lock|snap|sum)$|(^|\/)(package\.json|pnpm-lock\.yaml|pnpm-workspace\.yaml)$/;
const STOP = new Set(
  ("a an and as at be before after by can do does for from has have in into is it its no not of off on one only or so " +
    "than that the their them then this to up use uses via when which with without you your me my " +
    "add adds allow feat fix chore docs test refactor perf style ci build make makes show shows keep stop " +
    "agent agents issue issues run runs task tasks server daemon web ui core views api cli open page squash merge mul rc").split(" "),
);
// A title word in more than this share of recent upstream subjects is no signal.
const COMMON_WORD = 0.04;
// A file in more than this share of recent upstream commits is edited for wiring.
const HOT_PATH = 0.06;
const HISTORY = 500;

const words = (title) =>
  new Set(
    title
      .toLowerCase()
      .replace(/\((mul|rc)-\d+\)|#\d+|\[\w+\]/g, " ")
      .split(/[^a-z0-9]+/)
      .filter((word) => word.length > 2 && !STOP.has(word))
      .map((word) => word.replace(/(?<=[^s]{3})s$/, "")),
  );

// An overlap needs two signals: shared files and shared title words, at least
// one of them a word upstream does not use all the time. A planned entry has no
// files, so it needs three such words; so does a pull request that shares none,
// because upstream may build the same thing elsewhere.
export function findOverlaps(commits, targets, { hot = new Set(), common = new Set() } = {}) {
  const signal = (path) => !NOISE.test(path) && !hot.has(path);
  return targets.flatMap((target) => {
    const own = new Set(target.files.filter(signal));
    const titleWords = [...words(target.title)];
    return commits.flatMap((commit) => {
      const paths = commit.files.filter((path) => own.has(path));
      const theirs = words(commit.subject);
      const shared = titleWords.filter((word) => theirs.has(word));
      const rare = shared.filter((word) => !common.has(word)).length;
      const likely = rare >= 3 || (rare >= 1 && ((paths.length >= 1 && shared.length >= 2) || paths.length >= 3));
      return likely ? [{ target, commit, paths, words: shared }] : [];
    });
  });
}

const marker = ({ target, commit }) => `upstream-overlap ${commit.sha.slice(0, 12)} ${target.id}`;

function report(overlap, { repo, upstreamRepo }) {
  const { target, commit, paths, words: shared } = overlap;
  const name = target.id.startsWith("PR#")
    ? `https://github.com/${repo}/pull/${target.id.slice(3)}`
    : `planned entry \`fork-features/${target.id}.md\``;
  return [
    `Upstream may already have this. Compare before writing more code, and stop for a decision if it does.`,
    `- Upstream: https://github.com/${upstreamRepo}/commit/${commit.sha} ${commit.subject}`,
    `- Fork: ${name} — ${target.title}`,
    `- Shared words: ${shared.join(", ") || "none"}`,
    `- Shared files: ${paths.slice(0, 5).map((path) => `\`${path}\``).join(", ") || "none"}`,
    `\n\`${marker(overlap)}\``,
  ].join("\n");
}

// Returns how many comments it wrote. An overlap with no issue key stays in the
// log. A failure is reported after every other overlap has had its turn.
export function postReports(overlaps, multica, options) {
  let posted = 0;
  const failed = [];
  for (const overlap of overlaps) {
    const { issue } = overlap.target;
    try {
      if (!issue || multica.read(issue).includes(marker(overlap))) continue;
      multica.post(issue, report(overlap, options));
      posted++;
    } catch (error) {
      failed.push(`${issue}: ${error.message}`);
    }
  }
  if (failed.length) throw new Error(`posted ${posted}, failed ${failed.length}\n${failed.join("\n")}`);
  return posted;
}

const run = (command, args) => execFileSync(command, args, { encoding: "utf8", maxBuffer: 1 << 28 });

function commitsSince(upstream, limits) {
  const out = run("git", ["log", upstream, ...limits, "--no-merges", "--no-renames", "--name-only", "--format=%x01%H%x00%s"]);
  return out.split("\x01").filter(Boolean).map((block) => {
    const [head, ...files] = block.split("\n").filter(Boolean);
    const [sha, subject] = head.split("\0");
    return { sha, subject, files };
  });
}

function frequent(commits, items, share) {
  const count = new Map();
  for (const commit of commits) for (const item of items(commit)) count.set(item, (count.get(item) ?? 0) + 1);
  return new Set([...count].filter(([, n]) => n > share * commits.length).map(([item]) => item));
}

const issueKey = (text) => text.match(/\bRC-\d+\b/)?.[0];

function openPulls(repo) {
  const gh = process.env.MULTICA_GH_PATH || "gh";
  const list = JSON.parse(run(gh, ["pr", "list", "-R", repo, "--state", "open", "--limit", "200", "--json", "number,title,files"]));
  return list
    .filter((pull) => !/\[merge\]/.test(pull.title))
    .map((pull) => ({ id: `PR#${pull.number}`, issue: issueKey(pull.title), title: pull.title, files: pull.files.map((f) => f.path) }));
}

// A planned entry's issue is the one named by the commit that added it.
export function plannedEntries(dir) {
  if (dir === "none" || !existsSync(dir)) return [];
  return readdirSync(dir).filter((f) => f.endsWith(".md") && f !== "README.md").flatMap((file) => {
    const body = readFileSync(join(dir, file), "utf8");
    const title = body.match(/^### \S+ · (.*)$/m)?.[1];
    if (!title || !/^- \*\*Status:\*\* *planned *$/m.test(body)) return [];
    // Newest first, so the last block is the first time the file was added.
    const added = run("git", ["log", "--diff-filter=A", "--format=%B%x01", "--", join(dir, file)]).split("\x01");
    const issue = issueKey(added.filter((message) => message.trim()).at(-1) ?? "");
    const files = [...body.matchAll(/`([\w.-]+(?:\/[\w.-]+)+\.\w+)`/g)].map((m) => m[1]);
    return [{ id: file.slice(0, -3), issue, title, files }];
  });
}

export function multicaClient() {
  const cli = process.env.MULTICA_CLI_PATH || "multica";
  return {
    read: (issue) => run(cli, ["issue", "comment", "list", issue, "--full", "--output", "json"]),
    post: (issue, body) => {
      const dir = mkdtempSync(join(tmpdir(), "upstream-overlap-"));
      try {
        writeFileSync(join(dir, "comment.md"), body);
        run(cli, ["issue", "comment", "add", issue, "--content-file", join(dir, "comment.md"), "--allow-external-file"]);
      } finally {
        rmSync(dir, { recursive: true, force: true });
      }
    },
  };
}

function main() {
  const { values } = parseArgs({
    options: {
      repo: { type: "string", default: "cheese-work/re-multica" },
      upstream: { type: "string", default: "upstream/main" },
      "upstream-repo": { type: "string", default: "multica-ai/multica" },
      since: { type: "string", default: "7 days ago" },
      entries: { type: "string", default: "fork-features" },
      post: { type: "boolean", default: false },
    },
  });
  const history = commitsSince(values.upstream, ["-n", String(HISTORY)]);
  const overlaps = findOverlaps(
    commitsSince(values.upstream, [`--since=${values.since}`]),
    [...openPulls(values.repo), ...plannedEntries(values.entries)],
    {
      hot: frequent(history, (commit) => commit.files, HOT_PATH),
      common: frequent(history, (commit) => words(commit.subject), COMMON_WORD),
    },
  );
  const options = { repo: values.repo, upstreamRepo: values["upstream-repo"] };
  if (values.post) console.log(`posted ${postReports(overlaps, multicaClient(), options)} of ${overlaps.length} overlaps`);
  else for (const overlap of overlaps) console.log(`${overlap.target.issue ?? "no issue"}\n${report(overlap, options)}\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) main();
