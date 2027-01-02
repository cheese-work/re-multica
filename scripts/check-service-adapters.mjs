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
// Generic resource routes use the configured app or workspace member.
const genericRoutes = new Set([
  'Get ( "/team/access/{memberId}" , h . TeamConnectionAccess )',
  'Put ( "/team/access/{memberId}" , h . TeamConnectionAccess )',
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

const catalogLists = new Set(["curatedApps", "connectorBuilders", "BuiltinRemoteApps"]);
const registryNames = new Set([...catalogLists, "curatedBySlug", "factories", "resolvers"]);
const channelImport = /^(?:"|`)[^"`]+\/internal\/integrations\/(channel(?:\/engine)?)(?:"|`)$/;

function channelBindings(words) {
  const packages = new Map();
  const bindings = new Set();
  for (const [i, word] of words.entries()) {
    const path = word.match(channelImport)?.[1];
    if (!path) continue;
    const alias = words[i - 1];
    packages.set(/^[a-zA-Z_]\w*$/.test(alias ?? "") && alias !== "import" ? alias : path.split("/").at(-1), path);
  }
  for (const [i, word] of words.entries()) {
    if (!packages.has(word) || words[i + 1] !== ".") continue;
    const channel = packages.get(word) === "channel";
    const member = words[i + 2];
    const previous = words[i - 1];
    if ((channel ? member === "NewRegistry" : member === "NewRouter") && [":=", "="].includes(previous)) {
      bindings.add(words[i - 2]);
    }
    if ((channel ? member === "Registry" : member === "Router") && previous === "*") {
      bindings.add(words[i - 2]);
    }
  }
  return bindings;
}

function compositeOpening(words, index) {
  if (words[index + 1] !== "{") return -1;
  let start = words[index - 1] === "." ? index - 2 : index;
  if (words[start - 1] === "]") {
    const bracket = words.lastIndexOf("[", start - 1);
    if (bracket < 0) return -1;
    start = words[bracket - 1] === "map" ? bracket - 1 : bracket;
  }
  return ["=", ":=", "return", "&", "(", "{", ",", ":"].includes(words[start - 1]) ? index + 1 : -1;
}

function listOpening(words, index) {
  // A registration list may have a function element type with nested parameters.
  if (words[index - 1] !== "var" || words[index + 1] !== "=" || words[index + 2] !== "[") return -1;
  for (let i = index + 2; i < words.length; i++) {
    if (words[i] === "{") return i;
    if (words[i] === ";" || ["var", "const", "type", "="].includes(words[i])) break;
    if (words[i] === "[" || words[i] === "(") i = matchingEnd(words, i);
  }
  return -1;
}

function inventory(path, source) {
  const app = appPath.test(path);
  const channel = integrationPath.test(path);
  const model = modelPath.test(path);
  const router = routePath.test(path);
  const backend = path === "server/pkg/agent/agent.go";
  if (!app && !channel && !model && !router && !backend &&
      !/\b(?:BuiltinRemoteApps|connectorBuilders|curatedApps|curatedBySlug|factories|resolvers|Register)\b/.test(source)) return [];
  const words = tokens(source);
  const findings = [];
  const groups = [];
  const providerSwitches = [];
  const channels = channelBindings(words);
  for (let i = 0; i < words.length; i++) {
    const word = words[i];
    const next = words[i + 1];
    const receiver = words[i - 2];
    const selector = words[i - 1] === ".";
    const isCall = selector && next === "(";
    const end = () => matchingEnd(words, i + 1);
    const addCall = (kind) => findings.push([kind, words.slice(i - 2, end() + 1).join(" ")]);
    if (model || backend) {
      while (providerSwitches.length && i > providerSwitches.at(-1)) providerSwitches.pop();
      if (word === "switch" && (backend ? next === "agentType" : /^(?:provider|providerType|runtimeType|runtimeID)$/.test(next)) && words[i + 2] === "{") {
        providerSwitches.push(matchingEnd(words, i + 2));
      }
      if (word === "case" && providerSwitches.length) {
        const colon = words.indexOf(":", i + 1);
        if (colon > i) findings.push(["model provider case", words.slice(i, colon).join(" ")]);
      }
    }
    const isRegistry = registryNames.has(word) && (selector || app || channel);
    if (isRegistry && next === "=" && words[i - 1] !== "var") {
      const rhs = i + 2;
      const stop = words[rhs + 1] === "(" ? matchingEnd(words, rhs + 1) : rhs;
      findings.push(["direct registry assignment", words.slice(i, stop + 1).join(" ")]);
    }
    if (isRegistry && next === "[") {
      const bracket = end();
      if (words[bracket + 1] === "=") {
        findings.push(["direct registry write", words.slice(i, bracket + 3).join(" ")]);
      }
    }
    const isAppType = app && ["CuratedApp", "RemoteApp", "Connector"].includes(word);
    const isModelType = model && /(?:provider|catalog|BuiltinRuntime)/i.test(word);
    if (isAppType || isModelType || (app && catalogLists.has(word))) {
      const list = catalogLists.has(word) ? listOpening(words, i) : -1;
      const literal = list === -1 ? compositeOpening(words, i) : list;
      if (literal !== -1) {
        const members = entries(words, literal, matchingEnd(words, literal));
        const curatedSlug = word === "CuratedApp" && members.find((entry) => entry.startsWith("Slug : "));
        for (const entry of curatedSlug ? [curatedSlug] : members) {
          if (word === "curatedApps" || (word === "CuratedApp" && entry.startsWith("{"))) {
            const fields = tokens(entry);
            const opening = fields.indexOf("{");
            const slug = entries(fields, opening, matchingEnd(fields, opening)).find((field) => field.startsWith("Slug : "));
            if (slug) {
              findings.push(["adapter registration", `${word} ${slug}`]);
              continue;
            }
          }
          // Run visibility can change for an existing connector without a new registration.
          if (word === "Connector" && /^RunReadable : /.test(entry)) continue;
          // Typed runtime wiring with an already-configured connector.
          if (word === "RemoteApp" && entry === "connector : & c") continue;
          if (word === "RemoteApp" && /^(?:Slug : c \. Slug|Name : c \. Name|Category : c \. Category|Endpoint : endpoint)$/.test(entry)) continue;
          findings.push(["adapter registration", `${word} ${entry}`]);
        }
      }
    }
    if (isCall && word === "Register" && channels.has(receiver)) {
      findings.push(["channel registration", words.slice(i, end() + 1).join(" ")]);
    }
    if (isCall && /^Register[A-Z]/.test(word) && channels.has(words[i + 2])) addCall("channel registration");
    if (channel && word === "Type" && next === "=" && /^["`]/.test(words[i + 2] ?? "")) {
      findings.push(["channel type", words.slice(i - 3, i + 3).join(" ")]);
    }
    if ((app || channel || model) && isCall &&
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
      if (serviceRoute.test(full) && !genericRoutes.has(call)) {
        // Track a route group independently from registrations inside it.
        if (word === "Route") findings.push(["integration route group", full]);
        else findings.push(["integration route", `${full} ${call}`]);
      }
    }
  }
  return findings;
}

function manifestObject(value, field) {
  if (!value || typeof value !== "object" || Array.isArray(value)) {
    throw new Error(`${field} must be an object`);
  }
  return value;
}

function manifestField(object, name, fallback) {
  // The Go decoder also accepts case-insensitive struct field names.
  const keys = Object.keys(object).filter((key) => key.toLowerCase() === name);
  if (keys.length > 1) throw new Error(`ambiguous field ${name}`);
  return keys.length ? object[keys[0]] : fallback;
}

function manifestLinks(source) {
  if (source === null) return [];
  const manifest = manifestObject(JSON.parse(source), "manifest");
  const scopes = manifestField(manifest, "scopes", []);
  if (!Array.isArray(scopes) || scopes.some((scope) => typeof scope !== "string")) {
    throw new Error("scopes must be an array of strings");
  }
  const links = scopes.filter((scope) => scope.startsWith("net:")).map((scope) => ["plugin network scope", scope]);
  const config = manifestObject(manifestField(manifest, "config", {}), "config");
  for (const [key, value] of Object.entries(config)) {
    const type = manifestField(manifestObject(value, "config field"), "type");
    if (type === "secret") links.push(["plugin secret config field", key]);
  }
  const contributes = manifestObject(manifestField(manifest, "contributes", {}), "contributes");
  const hooks = manifestField(contributes, "hooks", []);
  if (!Array.isArray(hooks)) throw new Error("hooks must be an array");
  for (const value of hooks) {
    const hook = manifestObject(value, "hook");
    const transport = manifestObject(manifestField(hook, "transport", {}), "hook transport");
    const url = manifestField(transport, "url", "");
    if (typeof url !== "string") throw new Error("hook transport URL must be a string");
    if (url) links.push(["plugin hook transport URL", manifestField(hook, "key"), manifestField(transport, "type"), url]);
  }
  return links;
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
    const source = path.startsWith("server/") && path.endsWith(".go");
    if (!reserved.test(path) && !manifest && (!source || testPath.test(path))) continue;
    const after = snapshot(head, path);
    if (after === null) continue;
    if (reserved.test(path)) {
      errors.push(`${path}: a baseline or exception file cannot authorize an adapter`);
      continue;
    }
    const before = snapshot(base, path);
    let found;
    try {
      found = manifest ? additions(manifestLinks(before), manifestLinks(after)) :
        additions(inventory(path, before ?? ""), inventory(path, after));
    } catch (error) {
      if (!manifest) throw error;
      errors.push(`${path}: invalid plugin manifest: ${error.message}`);
      continue;
    }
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
