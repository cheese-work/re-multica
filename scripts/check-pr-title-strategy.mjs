#!/usr/bin/env node
// A PR title names its merge strategy with exactly one `[squash]` or `[merge]`,
// as its first or last word, so whoever merges never guesses.
// Exit 0 pass, 1 rejected title, 2 unusable input (fails closed).
// Usage: node scripts/check-pr-title-strategy.mjs (--pr <pr.json> | --title <text>)
import { appendFileSync, readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

// A marker is a whole word: whitespace or the title's edge on both sides.
const MARKER_RE = /(^|\s)\[(squash|merge)\](?=\s|$)/g;
// Anything else in brackets that names a strategy: wrong case, padding,
// an unknown strategy, a nested or lone bracket.
// Underscores separate words here too, so `[squash_merge]` is caught like `[squash-merge]`.
const MALFORMED_RE =
  /\[[^[\]]*(?<![a-z0-9])(squash|merge|rebase)(?![a-z0-9])[^[\]]*\]?|(?<![a-z0-9])(squash|merge|rebase)(?![a-z0-9])[^[\]]*\]/i;
// A marker an unmatched bracket opens before or closes after, as in `fix [ [merge]`.
// The title holds no control characters by then, so NUL stands in for each marker.
const ENCLOSED_RE = /\[[^[\]\0]*\0|\0[^[\]\0]*\]/;
const hasControl = (text) => [...text].some((ch) => ch.charCodeAt(0) < 0x20 || ch.charCodeAt(0) === 0x7f);

export function evaluateTitleStrategy(title) {
  if (typeof title !== "string" || !title.trim() || hasControl(title)) {
    return {
      ok: false,
      strategy: null,
      errors: [{ code: "invalid-title", message: "PR title is missing, empty or holds control characters." }],
    };
  }
  const errors = [];
  const markers = [...title.matchAll(MARKER_RE)].map((m) => m[2]);
  const malformed = MALFORMED_RE.exec(title.replace(MARKER_RE, "$1 "));
  if (malformed) {
    errors.push({
      code: "malformed-strategy",
      message: `"${malformed[0].trim()}" is not a strategy marker; write exactly [squash] or [merge].`,
    });
  } else if (ENCLOSED_RE.test(title.replace(MARKER_RE, "$1\0"))) {
    errors.push({ code: "malformed-strategy", message: "A strategy marker sits inside an unmatched bracket." });
  }
  const kinds = [...new Set(markers)];
  const trimmed = title.trim();
  if (kinds.length > 1) {
    errors.push({ code: "conflicting-strategy", message: `Title names both ${kinds.map((k) => `[${k}]`).join(" and ")}.` });
  } else if (markers.length > 1) {
    errors.push({ code: "duplicate-strategy", message: `Title repeats [${kinds[0]}] ${markers.length} times.` });
  } else if (markers.length === 1 && !trimmed.startsWith(`[${kinds[0]}]`) && !trimmed.endsWith(`[${kinds[0]}]`)) {
    errors.push({ code: "strategy-misplaced", message: `[${kinds[0]}] must start or end the title.` });
  } else if (markers.length === 0 && !errors.length) {
    errors.push({ code: "missing-strategy", message: "Title must start or end with [squash] or [merge]." });
  }
  return errors.length ? { ok: false, strategy: null, errors } : { ok: true, strategy: kinds[0], errors };
}

function readTitle(argv) {
  const opts = {};
  for (let i = 0; i < argv.length; i++) {
    const flag = argv[i];
    if (flag !== "--pr" && flag !== "--title") throw new Error(`Unknown flag: ${flag}`);
    if (flag in opts) throw new Error(`Repeated flag: ${flag}`);
    if (i + 1 >= argv.length) throw new Error(`Missing value for ${flag}`);
    opts[flag] = argv[++i];
  }
  if ("--pr" in opts === "--title" in opts) throw new Error("Pass exactly one of --pr <file> or --title <text>");
  if ("--title" in opts) return opts["--title"];
  const pr = JSON.parse(readFileSync(opts["--pr"], "utf8"));
  if (!pr || typeof pr !== "object" || Array.isArray(pr) || typeof pr.title !== "string") {
    throw new Error('PR file must be a JSON object with a string "title"');
  }
  return pr.title;
}

export function main(argv = process.argv.slice(2)) {
  let title;
  try {
    title = readTitle(argv);
  } catch (err) {
    console.error(`pr-title-strategy: ${err instanceof Error ? err.message : String(err)}`);
    return 2;
  }
  const res = evaluateTitleStrategy(title);
  const report = [
    `pr-title-strategy: ${res.ok ? `PASS (${res.strategy})` : "FAIL"}`,
    ...res.errors.map((e) => `  ERROR [${e.code}] ${e.message}`),
  ].join("\n");
  console.log(report);
  if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, `${report}\n`);
  return res.ok ? 0 : 1;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  process.exitCode = main();
}
