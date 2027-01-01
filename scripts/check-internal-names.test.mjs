import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const guard = fileURLToPath(new URL("./check-internal-names.mjs", import.meta.url));

test("checks committed text and paths against the selected base", (t) => {
  const cwd = mkdtempSync(join(tmpdir(), "internal-names-"));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const git = (...args) => execFileSync("git", args, { cwd, stdio: "pipe", encoding: "utf8" }).trim();
  const commit = () => {
    git("add", ".");
    git("-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "-qm", "fixture");
    return git("rev-parse", "HEAD");
  };
  const check = (base, head) => spawnSync(process.execPath, [guard, base, head], { cwd, encoding: "utf8" });
  const tailnet = ["node", "sample", "TS", "Net"].join(".");
  const homeRoot = ["", "home", "sample-user"].join("/");
  const macHomeRoot = ["", "Users", "sample-user"].join("/");
  const home = `${homeRoot}/workspace`;
  const wslHome = ["", "mnt", "c", macHomeRoot.slice(1)].join("/");
  const fileHome = `file://${home}`;
  const localFileHome = `FILE://localhost${macHomeRoot}`;
  const selfHostedCanvas = ["https:/", "doop.example.com", "c", "sample-canvas"].join("/");
  const sharedIP = [100, 127, 32, 10].join(".");

  const tailnetIPv6 = ["FD7A", "115c", "A1E0", "", "10"].join(":");

  git("init", "-q");
  mkdirSync(join(cwd, "docs"));
  writeFileSync(join(cwd, "docs", "old.md"), `Existing sample ${tailnet}\n`);
  const base = commit();

  writeFileSync(join(cwd, "docs", "old.md"), `Existing sample ${tailnet}\nSafe edit\n`);
  writeFileSync(join(cwd, "docs", "safe.md"), "https://host.example.test\n100.128.32.10\n");
  writeFileSync(join(cwd, "docs", "routes.md"), [
    "GET /api/users/me",
    "https://example.test/home/settings",
    "GET /users/me",
    "GET /api/home/settings",
    `https://example.test${wslHome}`,
    `GET /api${wslHome}`,
    "file:///etc/hosts",
    "https://doop.design/c/sample-canvas",
  ].join("\n"));
  const clean = commit();
  assert.equal(check(base, clean).status, 0, check(base, clean).stderr);

  writeFileSync(join(cwd, "docs", "old.md"), `Existing sample ${tailnet}\nExisting sample ${tailnet}\n`);
  writeFileSync(join(cwd, "docs", "new\nfixture.json"), `["${home}", "${sharedIP}", "${tailnetIPv6}"]\n`);
  writeFileSync(join(cwd, "docs", `${tailnet}.md`), "safe content\n");
  git("mv", "docs/safe.md", `docs/renamed-${sharedIP}.md`);
  writeFileSync(join(cwd, "docs", "home.md"), [
    `workDir: "${homeRoot}"`,
    `cd ${homeRoot} && ls`,
    `HOME=${macHomeRoot}'`,
    `${homeRoot}: denied`,
    `open ${fileHome}`,
    `src="${localFileHome}"`,
    `cd ${wslHome}/workspace`,
  ].join("\n"));
  mkdirSync(join(cwd, homeRoot.slice(1)), { recursive: true });
  writeFileSync(join(cwd, homeRoot.slice(1), "example.md"), "safe content\n");
  writeFileSync(join(cwd, "docs", "canvas.md"), `[Canvas](${selfHostedCanvas})\n`);
  const bad = commit();
  const result = check(clean, bad);
  assert.equal(result.status, 1, result.stderr);
  assert.match(result.stderr, /docs\/old\.md.*:2: tailnet host/);
  assert.match(result.stderr, /"docs\/new\\nfixture\.json":1: local home path/);
  assert.deepEqual(
    result.stderr.split("\n").filter((line) => line.startsWith('"docs/home.md":')),
    [1, 2, 3, 4, 5, 6, 7].map((line) => `"docs/home.md":${line}: local home path`),
  );
  assert.match(result.stderr, /Added filename \[redacted\]: local home path/);
  assert.match(result.stderr, /shared IPv4 address/);
  assert.match(result.stderr, /"docs\/canvas\.md":1: self-hosted Doop canvas link/);
  assert.match(result.stderr, /tailnet IPv6 address/);
  assert.equal(result.stderr.match(/filename/g)?.length, 3);
  for (const value of [tailnet, homeRoot, macHomeRoot, sharedIP, tailnetIPv6, selfHostedCanvas]) assert.ok(!result.stderr.includes(value));

  writeFileSync(join(cwd, "docs", "old.md"), "Legacy example removed\n");
  git("rm", "docs/new\nfixture.json", `docs/${tailnet}.md`, `docs/renamed-${sharedIP}.md`, "docs/canvas.md");
  git("rm", "docs/home.md", `${homeRoot.slice(1)}/example.md`);
  const fixed = commit();
  assert.equal(check(clean, fixed).status, 0);
  assert.equal(check("missing-base", fixed).status, 2);
});
