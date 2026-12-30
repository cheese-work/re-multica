#!/usr/bin/env node
// Usage: node scripts/doc-freshness.mjs [--repo checkout] file.md...
//        node scripts/doc-freshness.mjs [--repo checkout] --docs [--baseline file.json] [doc-id...]
// --docs without IDs reads workspace docs through MULTICA_CLI_PATH.
// Fetches origin's default branch once; never changes the checkout or documents.
import { execFileSync, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";

const uuid = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const githubRepo = /^[\w.-]+\/[\w.-]+$/;
const sha = /^[a-f0-9]{40}$/;
const headDigest = /^[a-f0-9]{64}$/;
const issueRef = /^[A-Z][A-Z0-9]*-[1-9][0-9]*$/;
const alias = /^[a-z][a-z0-9-]{0,47}$/;
const revision = value => Number.isSafeInteger(value) && value > 0;
const date = value => typeof value === "string" && /^\d{4}-\d{2}-\d{2}$/.test(value) &&
  Number.isFinite(Date.parse(value)) && new Date(value).toISOString().slice(0, 10) === value;
const display = value => typeof value === "string" && value.trim() && value.length <= 180 &&
  !/[\p{C}\p{Zl}\p{Zp}|]/u.test(value);
const record = value => value && uuid.test(value.id) && revision(value.revision);
const order = (left, right) => left.id.localeCompare(right.id);
const equal = (left, right) => JSON.stringify(left) === JSON.stringify(right);

function version(tag) {
  const match = /^v?(\d+)\.(\d+)\.(\d+)(?:[-+][\w.+-]+)?$/.exec(tag);
  const parts = match?.slice(1).map(Number);
  return parts?.every(Number.isSafeInteger) ? parts : null;
}

function atLeastVersion(tag, minimum) {
  const parts = version(tag);
  if (!parts) return false;
  const firstDifference = parts.findIndex((part, index) => part !== minimum[index]);
  return firstDifference === -1 || parts[firstDifference] > minimum[firstDifference];
}

function loadBaseline(path) {
  try {
    const { pages } = JSON.parse(readFileSync(path, "utf8"));
    if (!Array.isArray(pages) || !pages.length || pages.some(page => !page || !uuid.test(page.id)) ||
        new Set(pages.map(page => page.id)).size !== pages.length) throw new Error();
    return new Map(pages.map(page => [page.id, page]));
  } catch {
    throw new Error("missing or malformed Multica baseline file");
  }
}

function sourceCheck(source, cli, github) {
  if (!source || typeof source.id !== "string") return "malformed baseline";
  const { type, id } = source;
  if (type === "doc") {
    if (!uuid.test(id) || !revision(source.revision)) return "malformed baseline";
    const doc = cli("doc", "get", id);
    if (doc.id !== id || !revision(doc.revision) || doc.revision < source.revision) return "source unavailable";
    return doc.revision > source.revision ? "source changed" : null;
  }
  if (type === "releases") {
    const minimum = typeof source.minimumVersion === "string" && version(source.minimumVersion);
    if (!githubRepo.test(id) || !minimum || typeof source.assetSuffix !== "string" ||
        !/^\.[a-z0-9]+$/.test(source.assetSuffix) ||
        !Array.isArray(source.assets) || !source.assets.every(revision)) return "malformed baseline";
    const pages = github("repos/" + id + "/releases?per_page=100", "--paginate", "--slurp");
    if (!Array.isArray(pages) || !pages.every(Array.isArray)) return "source unavailable";
    const list = pages.flat();
    if (!list.every(item => typeof item.tag_name === "string" &&
        Array.isArray(item.assets) && item.assets.every(asset =>
          revision(asset.id) && typeof asset.name === "string" && typeof asset.state === "string"))) {
      return "source unavailable";
    }
    const assets = list.filter(item => atLeastVersion(item.tag_name, minimum))
      .flatMap(item => item.assets.filter(asset => asset.state === "uploaded" &&
        asset.name.toLowerCase().endsWith(source.assetSuffix)).map(asset => asset.id));
    return equal(assets.sort(), [...source.assets].sort()) ? null : "source changed";
  }
  if (!uuid.test(id) && !issueRef.test(id)) return "malformed baseline";
  if (type === "issue") {
    if (!display(source.status) || !Number.isSafeInteger(source.descriptionRevision) ||
        source.descriptionRevision < 0) return "malformed baseline";
    const issue = cli("issue", "get", id, "--fields", "id,identifier,status,description_revision");
    if ((issue.id !== id && issue.identifier !== id) || !display(issue.status) ||
        !Number.isSafeInteger(issue.description_revision) ||
        issue.description_revision < source.descriptionRevision) return "source unavailable";
    return issue.status !== source.status || issue.description_revision > source.descriptionRevision
      ? "source changed" : null;
  }
  if (type === "comments") {
    if ((source.anchor !== undefined && !uuid.test(source.anchor)) ||
        (source.pattern !== undefined && (typeof source.pattern !== "string" || !source.pattern.trim())) ||
        (!source.anchor && !source.pattern) ||
        !Array.isArray(source.records) || !source.records.every(record) ||
        new Set(source.records.map(item => item.id)).size !== source.records.length ||
        (source.anchor && !source.records.some(item => item.id === source.anchor))) return "malformed baseline";
    let match;
    try { if (source.pattern) match = new RegExp(source.pattern, "iu"); }
    catch { return "malformed baseline"; }
    const comments = cli("issue", "comment", "list", id, "--full", "--limit", "2000");
    if (!Array.isArray(comments) ||
        !comments.every(item => record(item) && typeof item.content === "string") ||
        (source.anchor && !comments.some(item => item.id === source.anchor))) return "source unavailable";
    const latest = comments.filter(item => item.id === source.anchor || match?.test(item.content))
      .map(({ id, revision }) => ({ id, revision })).sort(order);
    const previous = source.records.map(({ id, revision }) => ({ id, revision })).sort(order);
    return equal(latest, previous) ? null : "source changed";
  }
  if (type === "pull-requests") {
    if (!Array.isArray(source.records) || !source.records.every(item =>
      item && uuid.test(item.id) && display(item.state) && headDigest.test(item.headDigest))) return "malformed baseline";
    const { pull_requests: prs } = cli("issue", "pull-requests", id);
    if (!Array.isArray(prs)) return "source unavailable";
    const latest = [];
    for (const pr of prs) {
      const repo = pr.repo_owner + "/" + pr.repo_name;
      if (!uuid.test(pr.id) || pr.provider !== "github" || !githubRepo.test(repo) ||
          !revision(pr.number)) return "source unavailable";
      const { head, state, merged, draft } = github("repos/" + repo + "/pulls/" + pr.number,
        "--jq", "{head: .head.sha, state, merged, draft}");
      if (!sha.test(head) || !["open", "closed"].includes(state) ||
          typeof merged !== "boolean" || typeof draft !== "boolean") return "source unavailable";
      const checkedState = merged ? "merged" : state === "open" && draft ? "draft" : state;
      latest.push({ id: pr.id, state: checkedState, headDigest: createHash("sha256").update(head).digest("hex") });
    }
    const previous = source.records.map(({ id, state, headDigest }) => ({ id, state, headDigest }));
    return equal(latest.sort(order), previous.sort(order)) ? null : "source changed";
  }
  return "malformed baseline";
}

function main(args) {
  let repo = process.cwd();
  const index = args.indexOf("--repo");
  if (index !== -1) {
    if (!args[index + 1]) throw new Error("--repo requires a checkout");
    repo = args[index + 1];
    args.splice(index, 2);
  }
  const baselineIndex = args.indexOf("--baseline");
  let baseline = new Map();
  if (baselineIndex !== -1) {
    const path = args[baselineIndex + 1];
    if (!path || path.startsWith("--")) throw new Error("--baseline requires a file");
    baseline = loadBaseline(path);
    args.splice(baselineIndex, 2);
  }
  const git = (...rest) => execFileSync("git", ["-C", repo, ...rest],
    { encoding: "utf8", stdio: "pipe", maxBuffer: 1 << 26 }).trim();
  const docs = args[0] === "--docs";
  if (!args.length || (baseline.size && !docs) || args.some((arg, i) => arg.startsWith("--") && !(docs && i === 0))) {
    throw new Error("usage: doc-freshness.mjs [--repo checkout] file.md... | --docs [--baseline file.json] [doc-id...]");
  }
  const cache = new Map();
  const readJson = (command, args) => {
    const key = JSON.stringify([command, args]);
    if (!cache.has(key)) {
      const result = command && spawnSync(command, args,
          { encoding: "utf8", stdio: "pipe", maxBuffer: 1 << 26, timeout: 30_000 });
      let value;
      if (result?.status === 0 && !/Next comment cursor:/.test(result.stderr)) {
        try { value = JSON.parse(result.stdout); } catch { /* unreadable source */ }
      }
      cache.set(key, value);
    }
    if (cache.get(key) === undefined) throw new Error("Multica source unavailable");
    return cache.get(key);
  };
  const cli = (...args) => readJson(process.env.MULTICA_CLI_PATH, [...args, "--output", "json"]);
  const github = (...parameters) => {
    const args = ["api", ...parameters];
    return process.env.MULTICA_GH_PATH
      ? readJson(process.env.MULTICA_GH_PATH, args)
      : readJson(process.env.MULTICA_CLI_PATH, ["gh", ...args]);
  };
  const ids = docs && (args.length > 1 ? args.slice(1) :
    [...new Set([...cli("doc", "list", "--scope", "workspace").docs.map(d => d.id), ...baseline.keys()])]);
  const sources = docs
    ? ids.map(id => {
      const page = baseline.get(id);
      const safeName = display(page?.title) ? page.title : "Configured Doc";
      try {
        const d = cli("doc", "get", id);
        if (typeof d.content !== "string" || (page && d.id !== id)) throw new Error();
        return { name: page ? safeName : d.title + " (" + id + ")", body: d.content, page };
      } catch {
        return { name: page ? safeName : "Workspace Doc", pageUnavailable: true };
      }
    })
    : args.map(name => ({ name, body: readFileSync(name, "utf8") }));
  let tip;
  const target = () => {
    if (tip) return tip;
    const head = /^ref: refs\/heads\/(.+)\tHEAD$/m.exec(git("ls-remote", "--symref", "origin", "HEAD"));
    if (!head) throw new Error("origin has no default branch");
    git("fetch", "--quiet", "origin", "refs/heads/" + head[1]);
    tip = git("rev-parse", "FETCH_HEAD^{commit}");
    return tip;
  };
  let identity;
  let checked = 0, flags = 0;
  const flag = (name, path, commit, reason) => {
    flags++;
    console.log("FLAG " + name + " | " + path + " | newest commit: " + (commit || "-") + " | " + reason);
  };
  const flagSource = (name, source, reason) => {
    flags++;
    console.log("FLAG " + name + " | " + source + " | " + reason);
  };
  for (const { name, body, page, pageUnavailable } of sources) {
    if (pageUnavailable) {
      checked++;
      flagSource(name, "page", "source unavailable");
      continue;
    }
    const heading = /^## Nguồn[ \t]*\r?$/m.exec(body);
    const lines = heading ? body.slice(heading.index + heading[0].length).split(/^#{1,2} /m)[0].split(/\r?\n/) : [];
    const checks = lines.filter(line => line.trim().startsWith("Đã kiểm:"));
    if (page) {
      checked++;
      if (!display(page.title) || !display(page.owner) || !date(page.checked) ||
          !Array.isArray(page.sources) || !page.sources.length ||
          !page.sources.every(source => typeof source?.alias === "string" && alias.test(source.alias)) ||
          new Set(page.sources.map(source => source.alias)).size !== page.sources.length ||
          (page.git !== undefined && typeof page.git !== "boolean")) {
        flagSource(name, "page", "missing or malformed baseline");
      } else {
        for (const source of page.sources) {
          let reason;
          try { reason = sourceCheck(source, cli, github); } catch { reason = "source unavailable"; }
          if (reason) flagSource(name, source.alias, reason);
        }
      }
      if (page.git !== true && !checks.length) continue;
    }
    if (!heading) {
      if (page) flagSource(name, "git", "missing Git baseline");
      continue;
    }
    if (!page) checked++;
    const check = checks.length === 1 && /^Đã kiểm: (\d{4}-\d{2}-\d{2}) · ([\w.-]+\/[\w.-]+)@([a-fA-F0-9]{40})$/.exec(checks[0]);
    if (!check || !date(check[1])) {
      flag(name, "-", "", "malformed check line"); continue;
    }
    const paths = lines.filter(line => /^\s*[-*+] /.test(line))
      .flatMap(line => [...line.matchAll(/`([^`]+)`/g)].map(m => m[1]));
    if (!paths.length) { flag(name, "-", "", "no source paths"); continue; }
    identity ??= /(?:github\.com[/:])([^/]+\/[^/]+?)(?:\.git)?$/.exec(git("remote", "get-url", "origin"))?.[1];
    if (identity && identity.toLowerCase() !== check[2].toLowerCase()) {
      flag(name, "-", "", "repo mismatch: expected " + check[2]); continue;
    }
    const sha = check[3];
    const head = target();
    let known = true;
    try { git("cat-file", "-e", sha + "^{commit}"); } catch { known = false; }
    for (const path of paths.map(path => path.replace(/\/$/, ""))) {
      if (path.startsWith("/") || path.split("/").some(p => p === ".." || p === "") || path.includes("\0")) {
        flag(name, path, "", "invalid path"); continue;
      }
      const literal = ":(literal)" + path;
      const newest = git("log", "-1", "--format=%H %s", head, "--", literal);
      if (!known) { flag(name, path, newest, "unknown sha " + sha); continue; }
      if (!git("ls-tree", "--name-only", head, "--", literal)) {
        flag(name, path, newest, "missing path"); continue;
      }
      // History alone misses content recorded on an unmerged branch.
      if (git("diff", "--name-only", sha, head, "--", literal) ||
          git("log", "-1", "--format=%H", sha + ".." + head, "--", literal)) {
        flag(name, path, newest, "source changed");
      }
    }
  }
  console.log(checked + " docs checked, " + flags + " flags");
  return flags ? 1 : 0;
}
try { process.exitCode = main(process.argv.slice(2)); }
catch (error) { console.error("doc-freshness: " + (error.stderr?.toString().trim() || error.message)); process.exitCode = 1; }
