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
  const tailnet = ["node", "sample", "ts", "net"].join(".");
  const home = ["", "home", "sample-user", "workspace"].join("/");
  const sharedIP = [100, 127, 32, 10].join(".");

  const tailnetIPv6 = ["fd7a", "115c", "a1e0", "", "10"].join(":");

  git("init", "-q");
  mkdirSync(join(cwd, "docs"));
  writeFileSync(join(cwd, "docs", "old.md"), `Existing sample ${tailnet}\n`);
  const base = commit();

  writeFileSync(join(cwd, "docs", "old.md"), `Existing sample ${tailnet}\nSafe edit\n`);
  writeFileSync(join(cwd, "docs", "safe.md"), "https://host.example.test\n100.128.32.10\n");
  const clean = commit();
  assert.equal(check(base, clean).status, 0, check(base, clean).stderr);

  writeFileSync(join(cwd, "docs", "old.md"), `Existing sample ${tailnet}\nExisting sample ${tailnet}\n`);
  writeFileSync(join(cwd, "docs", "new\nfixture.json"), `["${home}", "${sharedIP}", "${tailnetIPv6}"]\n`);
  writeFileSync(join(cwd, "docs", `${tailnet}.md`), "safe content\n");
  git("mv", "docs/safe.md", `docs/renamed-${sharedIP}.md`);
  const bad = commit();
  const result = check(clean, bad);
  assert.equal(result.status, 1, result.stderr);
  assert.match(result.stderr, /docs\/old\.md.*:2: tailnet host/);
  assert.match(result.stderr, /local home path/);
  assert.match(result.stderr, /shared IPv4 address/);
  assert.match(result.stderr, /tailnet IPv6 address/);
  assert.equal(result.stderr.match(/filename/g)?.length, 2);
  for (const value of [tailnet, home, sharedIP, tailnetIPv6]) assert.ok(!result.stderr.includes(value));

  writeFileSync(join(cwd, "docs", "old.md"), "Legacy example removed\n");
  git("rm", "docs/new\nfixture.json", `docs/${tailnet}.md`, `docs/renamed-${sharedIP}.md`);
  const fixed = commit();
  assert.equal(check(clean, fixed).status, 0);
  assert.equal(check("missing-base", fixed).status, 2);
});
