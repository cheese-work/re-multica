import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

import { parseChangelogLine, sectionFor } from "./fork-changelog.mjs";

const sha = /^[0-9a-f]{40}$/;
const numericId = /^[1-9][0-9]{0,19}$/;
const repository = "cheese-work/re-multica";
const notesPath = "apps/web/features/landing/i18n/en.ts";
const maxFeatures = 100;

function git(cwd, source, ...args) {
  try {
    return execFileSync("git", args, {
      cwd, encoding: "utf8", maxBuffer: 16 * 1024 * 1024, timeout: 60_000,
      stdio: ["ignore", "pipe", "pipe"],
    });
  } catch {
    throw new Error(`${source} unavailable. Check the complete checkout and both served revisions.`);
  }
}

function releaseNotes(cwd, revision) {
  const source = git(cwd, "Release notes", "show", `${revision}:${notesPath}`);
  const versions = [...source.matchAll(/^[ \t]*version: "(\d+\.\d+\.\d+)",[ \t]*$/gm)];
  if (!versions.length) throw new Error("Release notes format is unrecognized");
  const entries = new Map();
  for (const [index, version] of versions.entries()) {
    const entry = source.slice(version.index, versions[index + 1]?.index);
    const features = /^( +)features: \[(?:\],|\n([^]*?)^\1\],)/m.exec(entry);
    if (entries.has(version[1])) throw new Error("Duplicate release notes version");
    const lines = new Map();
    if (features?.[2]) {
      const firstLine = source.slice(0, version.index + features.index).split("\n").length + 1;
      for (const [offset, line] of features[2].split("\n").entries()) {
        if (!line.trim()) continue;
        const item = /^[ \t]*("(?:[^"\\]|\\.)*"),?[ \t]*$/.exec(line);
        if (!item) throw new Error(`Unrecognized feature note format for ${version[1]}`);
        const note = JSON.parse(item[1]).normalize("NFC").trim();
        if (!note) throw new Error(`Empty feature note for ${version[1]}`);
        lines.set(note, firstLine + offset);
      }
    }
    entries.set(version[1], { lines, sectioned: Boolean(features), entry });
  }
  return entries;
}

function noteFeatures(cwd, previous, served, repoUrl) {
  const before = releaseNotes(cwd, previous);
  const after = releaseNotes(cwd, served);
  const features = [];
  for (const [version, current] of after) {
    const old = before.get(version);
    if (!current.sectioned && current.entry.trim() !== old?.entry.trim()) {
      throw new Error(`Release notes ${version} changed without a feature section`);
    }
    for (const [note, line] of current.lines) {
      if (old?.lines.has(note)) continue;
      const digest = createHash("sha256").update(note).digest("hex").slice(0, 20);
      features.push({ id: `note:${version}:${digest}`, ref: `${repoUrl}/blob/${served}/${notesPath}#L${line}` });
    }
  }
  return features;
}

function mergedFeatures(cwd, previous, served, repoUrl, pulls) {
  const fields = git(cwd, "Merged changes", "log", "-z",
    "--format=%H%x00%s%x00%b", `${previous}..${served}`).split("\0");
  fields.pop();
  const bySha = new Map(pulls.map((pr) => [pr.merge_commit_sha, pr]));
  const features = [];
  for (let i = 0; i < fields.length; i += 3) {
    const [commit, title, body] = fields.slice(i, i + 3);
    const pr = bySha.get(commit);
    const changelog = parseChangelogLine(pr?.body ?? body);
    if (changelog.status === "parse-error") {
      throw new Error(`Invalid merged changelog metadata in ${commit}`);
    }
    if (sectionFor((pr?.title ?? title).replace(/^MUL-\d+\s+/i, ""), changelog.override) === "New Features") {
      features.push({
        id: `commit:${commit}`, ref: `${repoUrl}/commit/${commit}`,
        ...(pr && { pull: `https://github.com/${pr.repository}/pull/${pr.number}` }),
      });
    }
  }
  return features;
}

const repoUrl = `https://github.com/${repository}`;
const verified = (record) => record?.environment === "live" && sha.test(record.sha ?? "") &&
  numericId.test(record.id ?? "") && record.success?.state === "success" &&
  Number.isFinite(Date.parse(record.success.created_at)) &&
  new RegExp(`^${repoUrl.replaceAll(".", "\\.")}/actions/runs/[1-9][0-9]{0,19}$`).test(record.success.log_url);

export function eligibilityReport(input, { cwd = process.cwd() } = {}) {
  const { previous, served, target, observations = {}, pulls, releaseIssue, closingLine } = input;
  if (input.repository !== repository || !verified(previous) || !verified(served) ||
      previous.id === served.id || previous.success.log_url === served.success.log_url ||
      Date.parse(previous.success.created_at) >= Date.parse(served.success.created_at)) {
    throw new Error("Missing or invalid ordered pair of verified live deployment records");
  }
  if (!target?.workspace?.trim() || !target?.agent?.trim()) throw new Error("Missing target workspace or agent");

  const eligible = [];
  const unavailable = [];
  const unknown = [];
  const missingSources = [];
  const load = (source, read) => {
    try {
      return read();
    } catch (error) {
      missingSources.push({ source, problem: error.message });
      return [];
    }
  };

  if (served.sha !== previous.sha) {
    const history = git(cwd, "Checkout history", "rev-parse", "--is-shallow-repository").trim();
    if (history !== "false") throw new Error("Merged changes unavailable in a shallow checkout");
    const direction = execFileSync("git", ["rev-list", "--left-right", "--count", `${previous.sha}...${served.sha}`],
      { cwd, encoding: "utf8" }).trim().split(/\s+/).map(Number);
    if (direction[0] && !direction[1]) {
      return { target, state: "rollback", eligible, unavailable, unknown, missingSources,
        mayClose: checkCloseLine(closingLine, eligible, releaseIssue) };
    }
    if (direction[0]) throw new Error("Served revisions have divergent histories");

    const references = Array.isArray(pulls) ? pulls.filter((pr) => pr?.merged_at &&
      sha.test(pr.merge_commit_sha ?? "") && numericId.test(pr.number ?? "") &&
      [repository, "multica-ai/multica"].includes(pr.repository)) : [];
    if (!Array.isArray(pulls) || references.length !== pulls.length || input.pullsComplete !== true) {
      missingSources.push({ source: "Merged PR metadata", problem: "PR metadata is incomplete; committed metadata fills known gaps." });
    }
    const features = [
      ...load("Release notes", () => noteFeatures(cwd, previous.sha, served.sha, repoUrl)),
      ...load("Merged history", () => mergedFeatures(cwd, previous.sha, served.sha, repoUrl, references)),
    ];
    if (features.length > maxFeatures) throw new Error(`Feature inventory exceeds ${maxFeatures}`);
    features.sort((a, b) => a.id.localeCompare(b.id));
    for (const feature of features) {
      const observation = observations[feature.id];
      const scoped = observation?.revision === served.sha && observation.workspace === target.workspace &&
        observation.agent === target.agent && typeof observation.evidence === "string" && observation.evidence.trim();
      const flag = scoped && ["on", "off", "not-required"].includes(observation.flag) ? observation.flag : "unknown";
      const rights = scoped && ["allowed", "denied"].includes(observation.rights) ? observation.rights : "unknown";
      const entry = { ...feature, flag, rights, ...(scoped && { evidence: observation.evidence }) };
      if (flag === "off" || rights === "denied") unavailable.push(entry);
      else if (flag === "unknown" || rights === "unknown") unknown.push(entry);
      else eligible.push(entry);
    }
  }
  const state = eligible.length ? "eligible" : unknown.length || missingSources.length ? "unknown" : "none";
  return { target, state, eligible, unavailable, unknown, missingSources,
    mayClose: checkCloseLine(closingLine, eligible, releaseIssue) };
}

function checkCloseLine(line, eligible, releaseIssue) {
  if (line === "none") return true;
  if (typeof line !== "string" || !/^trial: [A-Z][A-Z0-9]*-[1-9]\d*$/.test(line)) return false;
  return eligible.length > 0 && line.slice(7) !== releaseIssue;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    const input = JSON.parse(readFileSync(process.argv[2] ?? 0, "utf8"));
    console.log(JSON.stringify(eligibilityReport(input), null, 2));
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
