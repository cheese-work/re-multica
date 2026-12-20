#!/usr/bin/env node
// Prints the fork version of a commit: `<release>-<YYYYMMDD-HHMM>`, for example
// `0.17.0-20261221-0015`. The release is the upstream release this fork tracks
// (the web package version, bumped by each upstream sync); the suffix is the
// commit time in ICT (fixed UTC+7). The commit time, not the build time, keeps
// every rebuild of one commit on one version, and versions of one release sort
// by commit time as plain strings. The full commit SHA is reported separately.
//
//   node scripts/release-stamp.mjs [ref]     # default HEAD
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const ICT_OFFSET_MS = 7 * 3600e3;

export function stamp(release, date) {
  if (!/^\d+\.\d+\.\d+$/.test(release ?? "")) throw new Error(`release ${release} is not X.Y.Z`);
  const zoned = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(Z|[+-]\d{2}:\d{2})$/.test(date ?? "");
  const ms = zoned ? Date.parse(date) : NaN;
  if (Number.isNaN(ms)) throw new Error(`commit date ${date} is not an ISO 8601 time with a zone`);
  const [day, time] = new Date(ms + ICT_OFFSET_MS).toISOString().split("T");
  return `${release}-${day.replaceAll("-", "")}-${time.slice(0, 5).replace(":", "")}`;
}

const git = (args, cwd) => execFileSync("git", args, { cwd, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }).trim();

// The release tracked at a commit, read from the commit itself rather than the work tree.
export function releaseAt(ref, cwd) {
  return JSON.parse(git(["show", `${ref}:apps/web/package.json`], cwd)).version;
}

export function stampRef(ref = "HEAD", cwd) {
  return stamp(releaseAt(ref, cwd), git(["log", "-1", "--format=%cI", ref], cwd));
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  console.log(stampRef(process.argv[2] ?? "HEAD"));
}
