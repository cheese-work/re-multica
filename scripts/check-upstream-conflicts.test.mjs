import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

const script = fileURLToPath(new URL("./check-upstream-conflicts.mjs", import.meta.url));

test("only conflicts the branch adds fail, unless a trailer explains them", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "upstream-conflicts-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const env = {
    ...process.env,
    GIT_CONFIG_NOSYSTEM: "1", GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_AUTHOR_NAME: "CI test", GIT_AUTHOR_EMAIL: "ci@example.invalid",
    GIT_COMMITTER_NAME: "CI test", GIT_COMMITTER_EMAIL: "ci@example.invalid",
  };
  delete env.GITHUB_ACTIONS;
  const git = (...args) => execFileSync("git", args, { cwd: dir, env, encoding: "utf8", stdio: "pipe" });
  const commit = (files, ...message) => {
    for (const [name, body] of Object.entries(files)) writeFileSync(join(dir, name), body);
    git("add", "-A");
    git("commit", "-q", ...message.flatMap((m) => ["-m", m]));
  };
  const check = (head, upstream = "upstream") =>
    spawnSync("node", [script, "--base", "main", "--head", head, "--upstream", upstream], { cwd: dir, env, encoding: "utf8" });
  const lines = (first, last) => [first, ..."abcdefgh", last].join("\n") + "\n";

  git("init", "-q", "-b", "main");
  commit({ "old.txt": lines("1", "2"), "shared.txt": "base\n" }, "base");
  git("switch", "-q", "-c", "upstream");
  commit({ "old.txt": lines("up", "up"), "shared.txt": "upstream\n" }, "upstream moves");
  git("switch", "-q", "main");
  commit({ "old.txt": lines("fork", "2") }, "fork already conflicts here");

  git("switch", "-q", "-c", "own-file", "main");
  commit({ "fork-only.txt": "fork\n" }, "own file");
  const clear = check("own-file");
  assert.equal(clear.status, 0, clear.stderr);
  assert.match(clear.stdout, /1 file\(s\) already conflicted/);

  git("switch", "-q", "-c", "new-file-conflict", "main");
  commit({ "shared.txt": "fork\n" }, "edit upstream file");
  const added = check("new-file-conflict");
  assert.equal(added.status, 1);
  assert.match(added.stdout, /shared\.txt: 1 conflict\(s\) with upstream, 0 before/);
  assert.doesNotMatch(added.stdout, /old\.txt/);

  git("switch", "-q", "-c", "more-in-old-file", "main");
  commit({ "old.txt": lines("fork", "fork") }, "second conflict in the same file");
  assert.match(check("more-in-old-file").stdout, /old\.txt: 2 conflict\(s\) with upstream, 1 before/);

  git("switch", "-q", "new-file-conflict");
  commit({ "fork-only.txt": "x\n" }, "explain", "Upstream-Conflict: security fix upstream has not taken");
  const accepted = check("new-file-conflict");
  assert.equal(accepted.status, 0);
  assert.match(accepted.stdout, /Accepted by Upstream-Conflict: security fix/);

  assert.equal(check("own-file", "missing-ref").status, 2);
});
