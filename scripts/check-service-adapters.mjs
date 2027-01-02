#!/usr/bin/env node
// Usage: node scripts/check-service-adapters.mjs <base> [head] [--fetch-upstream]
// With no head, examine the worktree, including untracked files (prepush).
// Initial inventory: cheese-work/re-multica ae47eff64ae67811d7be39c991f104dcf1312d16.
// The base tree supplies the remaining inventory. A deleted registration cannot
// be reintroduced after the deletion reaches the base. No PR ledger grants access.
import { execFileSync } from "node:child_process";
import { lstatSync, readFileSync } from "node:fs";
import { parseArgs } from "node:util";

const upstream = "88c2c27dfcafa429ed3a039a801a4921a18b630f";
const upstreamRepo = "https://github.com/multica-ai/multica.git";
const git = (...args) => execFileSync("git", args, {
  encoding: "utf8", maxBuffer: 32 << 20, stdio: ["ignore", "pipe", "pipe"],
});
const paths = (result) => result.split("\0").filter(Boolean);
const reserved = /(?:^|\/)(?:service-adapter|connector)-(?:baseline|exceptions|ledger)(?:[./-]|$)/i;
const appPath = /^(?:server\/internal\/connectedapps\/|server\/internal\/handler\/(?:connected_apps|plugin|runtime_model)|server\/pkg\/(?:remotemcp|plugincontract)\/)/;
const integrationPath = /^server\/internal\/integrations\//;
const modelPath = /^server\/(?:pkg\/agent\/(?:[^/]*(?:models?|provider|runtime_config)|thinking|builtin_runtimes)\.go|internal\/handler\/runtime_model[^/]*\.go)$/;
const routePath = /^server\/cmd\/server\//;
const testPath = /(?:_test\.go$|\/(?:testdata|fixtures|remotemcptest)\/)/;
const serviceRoute = /\/(?:apps|connected-apps|connectors|plugins|channels|integrations|(?:remote-)?mcp|providers|model-providers)(?:\/|$)/;
const projectLink = new Set([
  'Get ( "/connectors/{slug}/project" , h . ConnectorProject )',
  'Put ( "/connectors/{slug}/project/{projectId}" , h . ConnectorProject )',
  'Delete ( "/connectors/{slug}/project/{projectId}" , h . ConnectorProject )',
]);

// Retain string literals and delimiters, so multiline expressions compare
// without comments or formatting but changes inside strings remain visible.
function tokens(source) {
  return [...source.matchAll(/\/\/[^\n]*|\/\*[\s\S]*?\*\/|"(?:\\[\s\S]|[^"\\])*"|`[^`]*`|'(?:\\[\s\S]|[^'\\])*'|[\w\p{L}]+|:=|[^\s]/gu)]
    .map(([token]) => token).filter((token) => !token.startsWith("//") && !token.startsWith("/*"));
}

function matchingEnd(words, start) {
  const close = { "(": ")", "{": "}", "[": "]" };
  const stack = [close[words[start]]];
  for (let i = start + 1; i < words.length; i++) {
    if (Object.hasOwn(close, words[i])) stack.push(close[words[i]]);
    else if (words[i] === stack.at(-1)) {
      stack.pop();
      if (stack.length === 0) return i;
    }
  }
  return start;
}

function entries(words, start, end) {
  const result = [];
  let first = start + 1;
  for (let i = first; i <= end; i++) {
    if (["(", "[", "{"].includes(words[i])) i = matchingEnd(words, i);
    if (words[i] === "," || i === end) {
      if (i > first) result.push(words.slice(first, i).join(" "));
      first = i + 1;
    }
  }
  return result;
}

function inventory(path, source) {
  const words = tokens(source);
  const findings = [];
  const groups = [];
  const providerSwitches = [];
  const app = appPath.test(path);
  const channel = integrationPath.test(path);
  const model = modelPath.test(path);
  const router = routePath.test(path);
  for (let i = 0; i < words.length; i++) {
    const word = words[i];
    const next = words[i + 1];
    const receiver = words[i - 2];
    const selector = words[i - 1] === ".";
    const isCall = selector && next === "(";
    const end = () => matchingEnd(words, i + 1);
    const addCall = (kind) => findings.push([kind, words.slice(i - 2, end() + 1).join(" ")]);
    if (model) {
      while (providerSwitches.length && i > providerSwitches.at(-1)) providerSwitches.pop();
      if (word === "switch" && /^(?:provider|providerType|runtimeType|runtimeID)$/.test(next) && words[i + 2] === "{") {
        providerSwitches.push(matchingEnd(words, i + 2));
      }
      if (word === "case" && providerSwitches.length) {
        const colon = words.indexOf(":", i + 1);
        if (colon > i) findings.push(["model provider case", words.slice(i, colon).join(" ")]);
      }
    }
    const isCatalog = ["curatedApps", "curatedBySlug", "connectorBuilders", "BuiltinRemoteApps"].includes(word);
    const isRegistry = ["factories", "resolvers", "connectorBuilders", "curatedBySlug", "curatedApps", "BuiltinRemoteApps"].includes(word);
    if ((app || channel) && isRegistry && next === "=" && words[i + 2] === "append") {
      const start = i + 3;
      findings.push(["direct registry append", words.slice(i, matchingEnd(words, start) + 1).join(" ")]);
    }
    if (isRegistry && next === "[") {
      const bracket = end();
      if (["=", ":"].includes(words[bracket + 1])) {
        findings.push(["direct registry write", words.slice(i, bracket + 3).join(" ")]);
      }
    }
    if ((app && (isCatalog || ["CuratedApp", "RemoteApp", "Connector"].includes(word))) ||
        (model && /(?:provider|catalog|BuiltinRuntime)/i.test(word) && (next === "{" || next === "="))) {
      let literal = next === "{" ? i + 1 : -1;
      if (next === "=") {
        literal = words.slice(i + 2, i + 22).findIndex((token) => token === "{");
        if (literal !== -1) literal += i + 2;
      }
      if (literal !== -1) {
        for (const entry of entries(words, literal, matchingEnd(words, literal))) {
          // Typed runtime wiring with an already-configured connector.
          if (word === "RemoteApp" && entry === "connector : & c") continue;
          if (word === "RemoteApp" && /^(?:Slug : c \. Slug|Name : c \. Name|Category : c \. Category|Endpoint : endpoint)$/.test(entry)) continue;
          findings.push(["adapter registration", `${word} ${entry}`]);
        }
      }
    }
    if ((channel || router) && isCall &&
        ((channel || /^(?:reg|registry|channelRegistry|channelRouter)$/.test(receiver)) && word === "Register" ||
          /^Register[A-Z]/.test(word) && words[i + 2] === "channelRegistry")) addCall("channel registration");
    if (channel && word === "Type" && next === "=" && /^["`]/.test(words[i + 2] ?? "")) {
      findings.push(["channel type", words.slice(i - 3, i + 3).join(" ")]);
    }
    if ((app || channel || model || router) && isCall &&
        (/^(?:Getenv|LookupEnv|NewRequest|NewRequestWithContext|NewSecureHTTPClient|DialContext|LoadCredential|DecryptCredential)$/.test(word) ||
          /^(?:Do|Get|Post|Dial|RoundTrip)$/.test(word) && /client|transport|dialer|^http$/i.test(receiver))) addCall("network or credential call");
    if ((app || channel || model) && (
      /^["`]https?:\/\//.test(word) ||
      /^(?:getenv|lookupEnv)$/.test(word) && next === "("
    )) {
      findings.push(["endpoint or credential", next === "(" ? words.slice(i, end() + 1).join(" ") : word]);
    }
    if (router && isCall && /^(?:Route|Mount|Handle|HandleFunc|Get|Post|Put|Patch|Delete|Method|MethodFunc|Connect|Head|Options)$/.test(word)) {
      while (groups.length && i > groups.at(-1).end) groups.pop();
      const first = words[i + (/^Method/.test(word) ? 4 : 2)] ?? "";
      const route = /^["`]/.test(first) ? first.slice(1, -1) : "";
      const parent = groups.at(-1)?.path ?? "";
      const full = parent + route;
      if (word === "Route") groups.push({ path: full, end: end() });
      const call = word === "Route" ? "" : words.slice(i, end() + 1).join(" ");
      if (serviceRoute.test(full) && !projectLink.has(call)) {
        // Track a route group independently from registrations inside it.
        if (word === "Route") findings.push(["integration route group", full]);
        else findings.push(["integration route", `${full} ${call}`]);
      }
    }
  }
  return findings;
}

function additions(before, after) {
  const counts = new Map();
  for (const entry of before) {
    const key = JSON.stringify(entry);
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  return after.filter((entry) => {
    const key = JSON.stringify(entry);
    const count = counts.get(key) ?? 0;
    if (count === 0) return true;
    counts.set(key, count - 1);
    return false;
  });
}

function snapshot(ref, path) {
  if (!ref) {
    const stat = lstatSync(path, { throwIfNoEntry: false });
    if (!stat) return null;
    if (!stat.isFile()) throw new Error(`expected a regular file at ${path}`);
    return readFileSync(path, "utf8");
  }
  const entry = git("ls-tree", "--full-tree", ref, "--", `:(literal)${path}`);
  if (!entry) return null;
  if (!/^100(?:644|755) blob /.test(entry)) throw new Error(`expected a regular file at ${ref}:${path}`);
  return git("show", `${ref}:${path}`);
}

function check(baseRef, headRef, fetchUpstream) {
  const head = headRef && git("rev-parse", "--verify", `--end-of-options`, `${headRef}^{commit}`).trim();
  const base = git("merge-base", "--", baseRef, head ?? "HEAD").trim();
  const changed = paths(git("diff", "--no-renames", "--name-only", "-z", base, ...(head ? [head] : []), "--"));
  if (!head) changed.push(...paths(git("ls-files", "--others", "--exclude-standard", "-z")));

  let upstreamAvailable;
  function matchesUpstream(path, content) {
    if (upstreamAvailable === undefined) {
      try {
        git("cat-file", "-e", `${upstream}^{commit}`);
        upstreamAvailable = true;
      } catch {
        upstreamAvailable = false;
        if (fetchUpstream) {
          git("fetch", "--no-tags", "--depth=1", upstreamRepo, upstream);
          upstreamAvailable = true;
        }
      }
    }
    return upstreamAvailable && snapshot(upstream, path) === content;
  }

  const errors = [];
  for (const path of [...new Set(changed)].sort()) {
    const manifest = /(?:^|\/)multica\.plugin\.json$/.test(path);
    const source = path.endsWith(".go") && (appPath.test(path) || modelPath.test(path) || integrationPath.test(path) || routePath.test(path));
    if (!reserved.test(path) && !manifest && (!source || testPath.test(path))) continue;
    const after = snapshot(head, path);
    if (after === null) continue;
    if (reserved.test(path)) {
      errors.push(`${path}: a baseline or exception file cannot authorize an adapter`);
      continue;
    }
    const before = snapshot(base, path);
    const found = manifest ? [["built-in plugin manifest"]] : additions(inventory(path, before ?? ""), inventory(path, after));
    const adapterPackage = path.match(/^(server\/internal\/integrations\/[^/]+)\//)?.[1];
    if (adapterPackage && before === null && !git("ls-tree", base, "--", adapterPackage)) {
      found.push(["new integration package"]);
    }
    if (found.length && !matchesUpstream(path, after)) {
      errors.push(`${path}: ${[...new Set(found.map(([kind]) => kind))].join(", ")} (no exact match at upstream ${upstream})`);
    }
  }
  return errors;
}

try {
  const { positionals: [base, head], values } = parseArgs({
    allowPositionals: true, options: { "fetch-upstream": { type: "boolean" } },
  });
  if (!base) throw new Error("pass the base ref and optionally the head ref");
  const errors = check(base, head, values["fetch-upstream"]);
  if (errors.length) {
    console.error(["Service adapter guard refused the following changes:", ...errors].join("\n"));
    process.exitCode = 1;
  } else {
    console.log("Service adapter guard passed.");
  }
} catch (error) {
  console.error(`Service adapter guard: ${error.stderr || error.message}`);
  process.exitCode = 2;
}
