// Runs the real auto.mjs and run.sh. Only the outside world is faked: ssh (which runs the remote
// command here), docker, multica and /health.
import assert from "node:assert/strict";
import { execFile, execFileSync } from "node:child_process";
import { chmodSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

const scripts = join(dirname(fileURLToPath(import.meta.url)), "..");

const FAKES = {
  // "down" is a lost connection.
  ssh: `case " $* " in *" -O exit "*) exit 0;; esac
[ -e "$FAKE/down" ] && exit 255
case " $* " in *" -fN "*) exit 0;; esac
for command; do :; done
exec sh -c "$(printf %s "$command" | sed "s#/tmp/baseline-stack#$FAKE/stack#g")"`,
  // The connection drops while the images build, and the build fails.
  docker: `echo "$*" >> "$FAKE/docker.log"
case " $* " in *" down "*) [ ! -e "$FAKE/down-fails" ]; exit;; esac
case " $* " in *" up "*) [ -e "$FAKE/drop-on-build" ] && touch "$FAKE/down"; exit 1;; esac`,
  multica: `echo "$*" >> "$FAKE/multica.log"
[ ! -e "$FAKE/multica-fails" ]`,
};

async function setup(t) {
  const root = mkdtempSync(join(tmpdir(), "baseline-auto-"));
  const fake = join(root, "fake");
  const repo = join(root, "repo");
  const put = (path, text) => {
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, text);
  };
  for (const [name, body] of Object.entries(FAKES)) {
    put(join(fake, "bin", name), `#!/bin/sh\n${body}\n`);
    chmodSync(join(fake, "bin", name), 0o755);
  }
  mkdirSync(join(repo, "scripts/baseline"), { recursive: true });
  for (const file of ["doop-baseline.mjs", "baseline/auto.mjs", "baseline/run.sh", "baseline/titles.json"]) {
    copyFileSync(join(scripts, file), join(repo, "scripts", file));
  }
  chmodSync(join(repo, "scripts/baseline/run.sh"), 0o755);
  put(join(repo, "scripts/fork-changelog-fetch.mjs"), `import { writeFileSync } from "node:fs";\nwriteFileSync(process.argv.at(-1), "[]");\n`);
  put(join(repo, "apps/web/page.tsx"), "screen");
  const git = (...args) => execFileSync("git", ["-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", ...args], { cwd: repo, encoding: "utf8" }).trim();
  execFileSync("git", ["init", "-q", "--bare", join(root, "origin.git")]);
  git("init", "-q");
  git("add", "-A");
  git("commit", "-qm", "screen");
  git("remote", "add", "origin", join(root, "origin.git"));
  git("push", "-q", "origin", "HEAD:refs/heads/main");
  const sha = git("rev-parse", "HEAD");

  const server = createServer((_, res) => res.end(JSON.stringify({ commit: sha, version: "1.0.0" })));
  await new Promise((done) => server.listen(0, "127.0.0.1", done));
  t.after(() => {
    server.close();
    rmSync(root, { recursive: true, force: true });
  });

  const env = {
    ...process.env,
    PATH: `${join(fake, "bin")}:${process.env.PATH}`,
    FAKE: fake,
    GH_TOKEN: "unused",
    BASELINE_HOST: "fake-host",
    BASELINE_LIVE: `http://127.0.0.1:${server.address().port}`,
    BASELINE_STATE: join(root, "state"),
  };
  const job = () =>
    promisify(execFile)(process.execPath, [join(repo, "scripts/baseline/auto.mjs")], { env }).then(
      ({ stdout }) => ({ code: 0, out: stdout }),
      (error) => ({ code: error.code, out: error.stdout + error.stderr }),
    );
  const at = (name) => join(fake, name);
  const lines = (name) => (existsSync(at(name)) ? readFileSync(at(name), "utf8").trim().split("\n") : []);
  return { job, at, lines, git, sha, state: join(root, "state") };
}

test("removes its own stack after a dropped connection and captures again", async (t) => {
  const { job, at, lines } = await setup(t);
  writeFileSync(at("drop-on-build"), "");
  const dropped = await job();
  assert.match(dropped.out, /dropped during the capture step/);
  assert.equal(existsSync(at("stack")), true, "the stack could not be removed");

  rmSync(at("down"));
  rmSync(at("drop-on-build"));
  const again = await job();
  assert.doesNotMatch(again.out, /started by hand/);
  assert.match(again.out, /capture failed/, "reaches a new capture");
  assert.equal(lines("docker.log").filter((l) => / up /.test(l)).length, 2);
  assert.equal(existsSync(at("stack")), false);
});

test("keeps its stack until Docker has taken it down", async (t) => {
  const { job, at, lines, git } = await setup(t);
  const ups = () => lines("docker.log").filter((l) => / up /.test(l)).length;
  writeFileSync(at("drop-on-build"), "");
  await job();
  rmSync(at("down"));
  rmSync(at("drop-on-build"));

  writeFileSync(at("down-fails"), "");
  for (let run = 0; run < 2; run++) {
    const blocked = await job();
    assert.equal(blocked.code, 1);
    assert.match(blocked.out, /could not be removed/);
  }
  assert.equal(readFileSync(join(at("stack"), ".baseline-owner"), "utf8").trim(), "job");
  assert.equal(existsSync(join(at("stack"), "stack.yml")), true);
  assert.equal(ups(), 1, "no capture on a stack that is still there");
  assert.deepEqual(lines("multica.log"), []);
  assert.equal(git("ls-remote", "origin", "refs/heads/doop-baseline"), "");

  rmSync(at("down-fails"));
  assert.match((await job()).out, /capture failed/);
  assert.equal(ups(), 2);
  assert.equal(existsSync(at("stack")), false);
});

test("run.sh keeps the stack when its own teardown fails", async (t) => {
  const { job, at } = await setup(t);
  writeFileSync(at("down-fails"), "");
  assert.match((await job()).out, /stack not removed/);
  assert.equal(existsSync(join(at("stack"), ".baseline-owner")), true);
});

for (const delivered of [true, false]) {
  test(`cleans a failed commit's stack before ${delivered ? "skipping" : "retrying"} its report`, async (t) => {
    const { job, at, lines, sha, state, git } = await setup(t);
    writeFileSync(at("down-fails"), "");
    if (!delivered) writeFileSync(at("multica-fails"), "");
    assert.equal((await job()).code, 1);
    const failed = join(state, `failed-${sha}`);
    const reported = join(state, `reported-${sha}`);
    const failure = readFileSync(failed, "utf8");
    assert.equal(existsSync(reported), delivered);
    assert.equal(existsSync(at("stack")), true);

    rmSync(at("down-fails"));
    if (!delivered) rmSync(at("multica-fails"));
    const result = await job();
    assert.equal(result.code, 1);
    assert.match(result.out, /already failed/);
    assert.equal(existsSync(at("stack")), false, "retry removes the old stack");
    assert.equal(readFileSync(failed, "utf8"), failure);
    assert.equal(existsSync(reported), true);
    assert.equal(lines("docker.log").filter((l) => / up /.test(l)).length, 1, "no second capture");
    assert.equal(lines("multica.log").length, delivered ? 1 : 2);
    assert.equal(git("ls-remote", "origin", "refs/heads/doop-baseline"), "", "no publish or record");
  });
}

test("cleans a job-owned stack even when the commit is recorded", async (t) => {
  const { job, at, lines, git, sha } = await setup(t);
  git("push", "-q", "origin", `${sha}:refs/heads/doop-baseline`);
  mkdirSync(at("stack"));
  writeFileSync(join(at("stack"), ".baseline-owner"), "job");
  writeFileSync(join(at("stack"), "build.log"), "built");
  writeFileSync(at("down-fails"), "");
  assert.equal((await job()).code, 1);
  assert.equal(existsSync(at("stack")), true, "failed cleanup preserves ownership");
  rmSync(at("down-fails"));
  const result = await job();
  assert.equal(result.code, 0);
  assert.match(result.out, /nothing to do/);
  assert.equal(existsSync(at("stack")), false);
  assert.equal(lines("docker.log").length, 2, "only the two teardown attempts");
  assert.deepEqual(lines("multica.log"), []);
  assert.equal(git("ls-remote", "origin", "refs/heads/doop-baseline").split(/\s/)[0], sha);
});

test("removes a stack that never started without asking Docker", async (t) => {
  const { job, at } = await setup(t);
  mkdirSync(at("stack"));
  writeFileSync(join(at("stack"), ".baseline-owner"), "job");
  writeFileSync(at("down-fails"), "");
  assert.doesNotMatch((await job()).out, /could not be removed|started by hand/);
});

test("leaves a stack that a person started", async (t) => {
  const { job, at, lines } = await setup(t);
  mkdirSync(at("stack"));
  writeFileSync(join(at("stack"), ".baseline-owner"), "manual");
  assert.match((await job()).out, /started by hand/);
  assert.equal(existsSync(at("stack")), true);
  assert.deepEqual(lines("docker.log"), []);
});

test("sends a failure report until it is delivered, without capturing again", async (t) => {
  const { job, at, lines } = await setup(t);
  writeFileSync(at("multica-fails"), "");
  assert.match((await job()).out, /not delivered/);
  const builds = lines("docker.log").length;
  assert.match((await job()).out, /not delivered/);
  rmSync(at("multica-fails"));
  assert.equal((await job()).code, 1);
  assert.equal((await job()).code, 1);
  assert.equal(lines("multica.log").length, 3, "two failed sends, one delivered, then silence");
  assert.equal(lines("docker.log").length, builds);
});

test("does nothing for a recorded commit", async (t) => {
  const { job, lines, git, sha } = await setup(t);
  git("push", "-q", "origin", `${sha}:refs/heads/doop-baseline`);
  const result = await job();
  assert.equal(result.code, 0);
  assert.match(result.out, /nothing to do/);
  assert.deepEqual([...lines("docker.log"), ...lines("multica.log")], []);
});
