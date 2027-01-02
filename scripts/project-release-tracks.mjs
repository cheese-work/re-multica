// Preview: node scripts/project-release-tracks.mjs --config <file.json> [--project <repo-name>]
// Write: add --apply using a Multica CLI login allowed to edit the project.
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

const start = "## Release tracks (generated)";
const end = "End of generated release tracks.";
const stale = "Stale — GitHub read failed.";
const refresh = /\n\nLast successful change: [^\n]+$/;
const dormantAge = 14 * 24 * 60 * 60 * 1000;

export function releaseSummary(github, repo, now, processLinks) {
  const pulls = github(`repos/${repo}/pulls?state=open&per_page=100`, true);
  const lines = [];
  for (const pr of pulls.toSorted((a, b) => a.number - b.number)) {
    const version = /^Release (\d+\.\d+\.\d+)(?: \[[^\[\]\r\n]+\])?$/.exec(pr.title)?.[1];
    if (!version || pr.head.ref !== `release/${version}` ||
        pr.head.repo?.full_name.toLowerCase() !== repo.toLowerCase()) continue;

    const tags = github(`repos/${repo}/git/matching-refs/tags/${version}-rc`);
    const rc = tags.map(({ ref }) => ref.slice("refs/tags/".length))
      .filter((tag) => /^\d+$/.test(tag.slice(version.length + 3)))
      .sort((a, b) => b.localeCompare(a, "en", { numeric: true }))[0];
    const detail = rc
      ? github(`repos/${repo}/compare/${rc}...${pr.head.sha}?per_page=1`)
      : null;
    const after = detail && detail.behind_by === 0 ? `${detail.ahead_by} commits after RC` :
      "commits after RC unavailable";
    const incoming = pulls.filter((candidate) => candidate.base.ref === pr.head.ref)
      .toSorted((a, b) => a.number - b.number);
    const link = ({ number }) => `[#${number}](https://github.com/${repo}/pull/${number})`;
    const holds = [pr, ...incoming].filter(({ labels }) => labels.some(({ name }) => name === "hold"));
    const dormant = now - Date.parse(pr.updated_at) >= dormantAge ? " · dormant" : "";
    const rcLink = rc ? `[${rc}](https://github.com/${repo}/releases/tag/${rc})` : "none";
    lines.push(`- **${version}** ${link(pr)}${dormant} · last RC ${rcLink} · ${after}` +
      ` · open PRs into track: ${incoming.map(link).join(", ") || "none"}` +
      ` · holds: ${holds.map(link).join(", ") || "none"}`);
  }
  if (lines.length === 0) lines.push("No open release tracks.");
  return `${processLinks}\n\n${lines.join("\n")}`;
}

function isMarkerLine(description, marker, offset) {
  const after = offset + marker.length;
  return (offset === 0 || description[offset - 1] === "\n") &&
    (after === description.length || description[after] === "\n" || description.startsWith("\r\n", after));
}

export function planEdit(description, summary, now) {
  const first = description.indexOf(start);
  const last = description.indexOf(end);
  const exists = first !== -1 || last !== -1;
  if (exists && (first === -1 || last < first ||
      description.lastIndexOf(start) !== first || description.lastIndexOf(end) !== last ||
      !isMarkerLine(description, start, first) || !isMarkerLine(description, end, last))) {
    throw new Error("missing, duplicated, out-of-order, or inline release markers");
  }
  const old = exists ? description.slice(first, last + end.length) : description;
  const previous = exists ? old.slice(start.length, -end.length).replaceAll("\r\n", "\n").trim() : "";
  const wasStale = previous.startsWith(`${stale}\n\n`);
  if (summary === null && wasStale) return null;
  if (summary !== null && !wasStale && previous.replace(refresh, "") === summary) return null;

  const body = summary === null
    ? `${stale}\n\n${previous || "No successful refresh yet."}`
    : `${summary}\n\nLast successful change: ${now.toISOString()}`;
  const block = `${start}\n\n${body}\n\n${end}`;
  const separator = description.endsWith("\n\n") ? "" : description.endsWith("\n") ? "\n" : "\n\n";
  return { old, replacement: exists || !description ? block : description + separator + block, block };
}

export function syncProject({ get, edit, read, now, apply }) {
  const project = get();
  let summary;
  try {
    summary = read();
  } catch {
    summary = null;
  }
  const plan = planEdit(project.description ?? "", summary, now);
  if (plan && apply) {
    if (!Number.isSafeInteger(project.description_revision) || project.description_revision < 0) {
      throw new Error("missing Overview revision");
    }
    edit(plan, project.description_revision);
  }
  return { changed: Boolean(plan), stale: summary === null, block: plan?.block };
}

function cli(executable, args, globalArgs = []) {
  try {
    return execFileSync(executable, [...globalArgs, ...args], {
      encoding: "utf8", maxBuffer: 64 * 1024 * 1024, timeout: 60_000,
      stdio: ["ignore", "pipe", "pipe"],
    });
  } catch {
    // CLI errors can include the current human-written Overview on a revision conflict.
    throw new Error(`${args.slice(0, 2).join(" ")} failed; retry on the next refresh`);
  }
}

export function editProject(multica, api, id, { old, replacement }, revision) {
  const directory = mkdtempSync(join(tmpdir(), "project-release-tracks-"));
  try {
    if (old === "") {
      // The targeted endpoint requires nonempty old text. The scheduled CLI login
      // can initialize an empty Overview with a revision-checked project update.
      const input = join(directory, "initialize.json");
      writeFileSync(input, JSON.stringify({
        description: replacement, expected_description_revision: revision,
      }), { mode: 0o600 });
      api("PUT", `/api/projects/${id}`, "--input", input, "--yes");
      return;
    }
    const oldFile = join(directory, "old.md");
    const newFile = join(directory, "new.md");
    writeFileSync(oldFile, old, { mode: 0o600 });
    writeFileSync(newFile, replacement, { mode: 0o600 });
    multica("project", "edit-description", id, "--expected-revision", String(revision),
      "--old-file", oldFile, "--new-file", newFile);
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

function main() {
  const { values } = parseArgs({ options: {
    apply: { type: "boolean" }, config: { type: "string" }, project: { type: "string" },
  } });
  if (!values.config) throw new Error("--config is required");
  const { owner, repositories, processDocs } = JSON.parse(readFileSync(values.config, "utf8"));
  const repoName = /^[a-z0-9_.-]+$/i;
  if (typeof owner !== "string" || !repoName.test(owner) ||
      !Array.isArray(repositories) || !repositories.length ||
      !repositories.every((name) => typeof name === "string" && repoName.test(name)) ||
      !Array.isArray(processDocs) || processDocs.length !== 2 ||
      !processDocs.every((url) => typeof url === "string" && /^mention:\/\/doc\/[a-f0-9-]{36}$/i.test(url))) {
    throw new Error("expected config with owner, repositories and two processDocs links");
  }
  const processLinks = `Release process: [setup and releases](${processDocs[0]}) · [playbook](${processDocs[1]}).`;
  const profile = process.env.METRICS_CLI_PROFILE;
  const profileArgs = profile ? ["--profile", profile] : [];
  const projectCLI = (...args) => cli(process.env.MULTICA_CLI_PATH || "multica", args, profileArgs);
  const multica = (...args) => JSON.parse(projectCLI(...args, "--output", "json"));
  const gh = process.env.MULTICA_GH_PATH || "gh";
  const github = (route, pages) => {
    const result = cli(gh, ["api", route, ...(pages ? ["--paginate", "--slurp"] : [])]);
    return pages ? JSON.parse(result).flat() : JSON.parse(result);
  };
  const allowed = repositories.map((name) => name.toLowerCase())
    .filter((name) => !values.project || name === values.project.toLowerCase());
  const projects = multica("project", "list").filter(({ title }) => allowed.includes(title.toLowerCase()));
  const matched = new Set(projects.map(({ title }) => title.toLowerCase()));
  for (const name of new Set(allowed)) {
    if (!matched.has(name)) console.warn(`${owner}/${name}: no matching project`);
  }
  if (values.project && projects.length !== 1) throw new Error("expected one matching configured project");
  const now = new Date();
  for (const { id, title } of projects) {
    try {
      const resources = multica("project", "resource", "list", id);
      const repo = `${owner}/${title}`;
      const url = `https://github.com/${repo.toLowerCase()}`;
      if (!resources.some((resource) => resource.resource_type === "github_repo" &&
          resource.resource_ref.url.toLowerCase().replace(/\.git$/, "") === url)) {
        throw new Error("canonical GitHub resource is missing");
      }
      const result = syncProject({
        get: () => multica("project", "get", id),
        edit: (plan, revision) => editProject(multica, (...args) => projectCLI("api", ...args), id, plan, revision),
        read: () => releaseSummary(github, repo, now, processLinks),
        now, apply: values.apply,
      });
      console.log(`${title}: ${result.changed ? (values.apply ? "updated" : "preview") : "unchanged"}`);
      if (!values.apply && result.block) console.log(result.block);
      if (result.stale) {
        console.error(`${title}: GitHub data stale`);
        process.exitCode = 1;
      }
    } catch (error) {
      console.error(`${title}: ${error.message}`);
      process.exitCode = 1;
    }
  }
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
