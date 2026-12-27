#!/usr/bin/env node
// Usage: node scripts/doc-freshness.mjs [--repo checkout] file.md...
//        node scripts/doc-freshness.mjs [--repo checkout] --docs [doc-id...]
// --docs without IDs reads workspace docs through MULTICA_CLI_PATH.
// Fetches origin's default branch once; never changes the checkout or documents.
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";

function main(args) {
  let repo = process.cwd();
  const index = args.indexOf("--repo");
  if (index !== -1) {
    if (!args[index + 1]) throw new Error("--repo requires a checkout");
    repo = args[index + 1];
    args.splice(index, 2);
  }
  const git = (...rest) => execFileSync("git", ["-C", repo, ...rest],
    { encoding: "utf8", stdio: "pipe", maxBuffer: 1 << 26 }).trim();
  const docs = args[0] === "--docs";
  if (!args.length || args.some((arg, i) => arg.startsWith("--") && !(docs && i === 0))) {
    throw new Error("usage: doc-freshness.mjs [--repo checkout] file.md... | --docs [doc-id...]");
  }
  const cli = (...rest) => {
    if (!process.env.MULTICA_CLI_PATH) throw new Error("--docs requires MULTICA_CLI_PATH");
    return JSON.parse(execFileSync(process.env.MULTICA_CLI_PATH, [...rest, "--output", "json"],
      { encoding: "utf8", stdio: "pipe", maxBuffer: 1 << 26 }));
  };
  const sources = docs
    ? (args.length > 1 ? args.slice(1) : cli("doc", "list", "--scope", "workspace").docs.map(d => d.id))
      .map(id => { const d = cli("doc", "get", id); return { name: d.title + " (" + id + ")", body: d.content }; })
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
  const remote = git("remote", "get-url", "origin");
  const identity = /(?:github\.com[/:])([^/]+\/[^/]+?)(?:\.git)?$/.exec(remote)?.[1];
  let checked = 0, flags = 0;
  const flag = (name, path, commit, reason) => {
    flags++;
    console.log("FLAG " + name + " | " + path + " | newest commit: " + (commit || "-") + " | " + reason);
  };
  for (const { name, body } of sources) {
    const heading = /^## Nguồn[ \t]*\r?$/m.exec(body);
    if (!heading) continue;
    checked++;
    const section = body.slice(heading.index + heading[0].length).split(/^#{1,2} /m)[0];
    const lines = section.split(/\r?\n/);
    const checks = lines.filter(line => line.trim().startsWith("Đã kiểm:"));
    const check = checks.length === 1 && /^Đã kiểm: (\d{4}-\d{2}-\d{2}) · ([\w.-]+\/[\w.-]+)@([a-fA-F0-9]{40})$/.exec(checks[0]);
    if (!check || !Number.isFinite(Date.parse(check[1])) ||
        new Date(check[1]).toISOString().slice(0, 10) !== check[1]) {
      flag(name, "-", "", "malformed check line"); continue;
    }
    const paths = lines.filter(line => /^\s*[-*+] /.test(line))
      .flatMap(line => [...line.matchAll(/`([^`]+)`/g)].map(m => m[1]));
    if (!paths.length) { flag(name, "-", "", "no source paths"); continue; }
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
