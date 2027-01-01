import { spawnSync } from "node:child_process";

const canvasScheme = "[hH][tT][tT][pP][sS]?://";
const doopHostPrefix = "[dD][oO][oO][pP][.]";
const canvasRoute = "[a-zA-Z0-9.-]+(:[0-9]+)?/c/";

const rules = [
  ["tailnet host", "([a-zA-Z0-9_-]+[.])+[tT][sS][.][nN][eE][tT]([^a-zA-Z0-9_-]|$)"],
  ["local home path", "(^|[^a-zA-Z0-9_./%+-])([fF][iI][lL][eE]://[a-zA-Z0-9._-]*)?/(home|Users|mnt/[a-zA-Z]/Users)/[a-zA-Z0-9_][a-zA-Z0-9_.-]*"],
  ["shared IPv4 address", "(^|[^0-9.])100[.](6[4-9]|[789][0-9]|1[01][0-9]|12[0-7])[.](25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])[.](25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])([^0-9.]|[.]([^0-9]|$)|$)"],
  ["tailnet IPv6 address", "(^|[^a-fA-F0-9:])[fF][dD]7[aA][:]115[cC][:][aA]1[eE]0:"],
  // Git grep selects candidates with POSIX ERE. The JS check allows the public host.
  [
    "self-hosted Doop canvas link",
    `${canvasScheme}${doopHostPrefix}${canvasRoute}`,
    `${canvasScheme}${doopHostPrefix}(?![dD][eE][sS][iI][gG][nN]/)${canvasRoute}`,
  ],
].map(([label, pattern, exactPattern = pattern]) => ({ label, pattern, regex: new RegExp(exactPattern) }));

function git(args, operation, allowNoMatches = false) {
  const result = spawnSync("git", args, { encoding: "utf8", maxBuffer: 16 * 1024 * 1024 });
  if (result.status === 0) return result.stdout;
  if (allowNoMatches && result.status === 1) return "";
  throw new Error(`Git could not ${operation}`);
}

function commit(ref) {
  return git(["rev-parse", "--verify", "--end-of-options", `${ref}^{commit}`], "resolve the comparison commit").trim();
}

function matchingLines(tree) {
  const output = git([
    "grep", "--no-color", "-n", "-z", "-I", "-E",
    ...rules.flatMap(({ pattern }) => ["-e", pattern]),
    tree, "--",
  ], "scan tracked text", true);
  const rows = /([^\0]+)\0(\d+)\0([^\n]*)\n/g;
  return Array.from(output.matchAll(rows), ([, objectPath, line, content]) => ({
    path: objectPath.slice(tree.length + 1), line, content,
  }));
}

function check(base, head) {
  let failed = false;
  function report(message) {
    console.error(message);
    failed = true;
  }

  const additions = git(
    ["diff", "--no-renames", "--diff-filter=A", "--name-only", "-z", base, head, "--"],
    "list added paths",
  ).split("\0");
  for (const path of additions) {
    for (const rule of rules) {
      if (rule.regex.test(`/${path}`)) report(`Added filename [redacted]: ${rule.label}`);
    }
  }

  // The base only covers identical matching lines in the same file and only
  // up to their original count. Moves to a new file and duplicates are checked.
  const baseline = new Map();
  const keyFor = ({ path, content }) => `${path}\0${content}`;
  for (const row of matchingLines(base)) {
    const key = keyFor(row);
    baseline.set(key, (baseline.get(key) ?? 0) + 1);
  }
  for (const row of matchingLines(head)) {
    const key = keyFor(row);
    const remaining = baseline.get(key) ?? 0;
    if (remaining) {
      baseline.set(key, remaining - 1);
      continue;
    }
    const location = rules.some(({ regex }) => regex.test(`/${row.path}`)) ? "[redacted filename]" : JSON.stringify(row.path);
    for (const rule of rules) {
      if (rule.regex.test(row.content)) report(`${location}:${row.line}: ${rule.label}`);
    }
  }
  return failed ? 1 : 0;
}

try {
  const [base, head = "HEAD"] = process.argv.slice(2);
  if (!base || process.argv.length > 4) throw new Error("Usage: node scripts/check-internal-names.mjs <base> [<head>]");
  process.exitCode = check(commit(base), commit(head));
} catch (error) {
  console.error(error.message);
  process.exitCode = 2;
}
