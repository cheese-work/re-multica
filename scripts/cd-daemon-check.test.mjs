import assert from "node:assert/strict";
import { mkdtempSync, writeFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
const { assess, observe, GRACE_SECONDS } = await import(process.env.CD_DAEMON_CHECK_MODULE ?? "./cd-daemon-check.mjs");
const pin = "0.17.4-20261226-1938";
const host = { name: "worker-a", daemonID: "daemon-a" };
const runtime = (v = pin, extra = {}) => ({ daemon_id: host.daemonID, status: "online", last_seen_at: "2026-12-27T00:00:00Z", metadata: { cli_version: v, update_source: "server" }, ...extra });
const input = (extra = {}) => ({ pin, hosts: [host], runtimes: [runtime()], mirror: { version: pin, assets: [{os:"linux", arch:"amd64", name:"multica-linux-amd64.tar.gz", sha256:"a".repeat(64)}] }, elapsed: 1800, now: Date.parse("2026-12-27T00:00:30Z"), ...extra });
test("lagging daemon names host, installed version and pin after grace", () => {
  const r = assess(input({ runtimes: [runtime("0.17.4-20261225-1938")] }));
  assert.equal(r.red, true);
  assert.match(r.lines.join("\n"), /worker-a.*0.17.4-20261225-1938.*0.17.4-20261226-1938/);
});
for (const [name, mirror] of [["missing manifest", null], ["wrong-version manifest", {version:"0.17.4-20261225-1938",assets:[]}], ["missing Linux asset", {version:pin,assets:[]}]]) {
  test(`${name} is red even within grace`, () => {
    assert.equal(assess(input({mirror,elapsed:0})).red, true);
  });
}

test("idle-only grace is pending, never a silent pass; expired offline host is red", () => {
  for (const runtimes of [[], [runtime(pin, {status:"offline"})], [runtime(pin, {last_seen_at:"2026-12-26T00:00:00Z"})]]) {
    const early = assess(input({runtimes, elapsed:GRACE_SECONDS - 1}));
    assert.equal(early.red, false);
    assert.equal(early.pending, true);
    assert.match(early.lines.join(), /worker-a.*offline/);
    assert.equal(assess(input({runtimes})).red, true);
  }
});
test("current and proved containing builds pass; unrelated newer builds do not", () => {
  assert.equal(assess(input()).red, false);
  const newer = "0.17.4-20261227-1938";
  assert.equal(assess(input({runtimes:[runtime(newer)], contains:v => v === newer})).red, false);
  assert.equal(assess(input({runtimes:[runtime(newer)]})).red, true);
});
test("inventory includes both hosts and checks all versions and source on each daemon", () => {
  assert.equal(assess(input({hosts:[]})).red, true);
  assert.equal(assess(input({hosts:[host,{name:"worker-b",daemonID:"daemon-b"}]})).red, true);
  assert.equal(assess(input({runtimes:[runtime(),runtime("old")]})).red, true);
  assert.equal(assess(input({runtimes:[runtime(pin,{metadata:{cli_version:pin,update_source:"release"}})]})).red, true);
});

for (const status of ["offline", "stale heartbeat"]) {
  for (const metadata of [
    {cli_version:"0.17.4-20261225-1938",update_source:"server"},
    {cli_version:pin},
  ]) {
    test(`fresh current daemon ignores ${status} row with ${metadata.update_source ? "old version" : "missing source"}`, () => {
      const historical = runtime(undefined, {metadata, ...(status === "offline" ? {status:"offline"} : {last_seen_at:"2026-12-26T00:00:00Z"})});
      const result = assess(input({runtimes:[runtime(),historical]}));
      assert.equal(result.red, false);
      assert.equal(result.pending, false);
      assert.match(result.lines.join(), /PASS worker-a/);
      assert.doesNotMatch(result.lines.join(), /20261225/);
    });
  }
}
test("fresh online old runtime still makes a current host red", () => {
  const result = assess(input({runtimes:[runtime(),runtime("0.17.4-20261225-1938")]}));
  assert.equal(result.red, true);
  assert.match(result.lines.join(), /worker-a.*20261225-1938.*pin/);
});
test("fresh online runtime missing update source still makes a current host red", () => {
  const result = assess(input({runtimes:[runtime(),runtime(pin,{metadata:{cli_version:pin}})]}));
  assert.equal(result.red, true);
  assert.match(result.lines.join(), /server update source not reported/);
});

for (const scenario of ["current", "lagging", "missing mirror", "bad checksum", "changed deployment"]) {
  test(`observer command boundary: ${scenario}`, async () => {
    const dir = mkdtempSync(join(tmpdir(), "daemon-observe-"));
    const sha = "a".repeat(40), cfg = join(dir,"host.conf");
    writeFileSync(cfg, `HEALTH_URL=http://localhost/health\nBACKEND_CONTAINER=backend\nDAEMON_CHECK_CLI=/fake/multica\nDAEMON_CHECK_PROFILE=observer\nDAEMON_CHECK_HOSTS=${JSON.stringify([host])}\n`);
    let waited = false;
    const commands = [], logs = [];
    const mirror = input().mirror;
    mirror.source = "example/fork";
    try {
      const code = await observe({HOST_CONFIG:cfg, CANDIDATE_SHA:sha, GITHUB_REPOSITORY:"example/fork"}, {
        sleep: async ms => { assert.equal(ms, GRACE_SECONDS * 1000); waited = true; },
        log: line => logs.push(line),
        fetchImpl: async () => ({ok:true,json:async () => ({status:"ok",version:pin,commit:scenario === "changed deployment" ? "b".repeat(40) : sha})}),
        run: (cmd,args) => {
          commands.push([cmd,...args]);
          let stdout;
          if (cmd === "/fake/multica") {
            const old = scenario === "lagging" || scenario === "recovers" && !waited;
            stdout = JSON.stringify([runtime(old ? "0.17.4-20261225-1938" : pin, {last_seen_at:new Date().toISOString()})]);
          } else if (args.includes("cat")) {
            if (scenario === "missing mirror") return {status:1,stderr:"secret-token"};
            stdout = JSON.stringify(mirror);
          } else if (args.includes("sha256sum")) stdout = `${(scenario === "bad checksum" ? "b" : "a").repeat(64)}  archive`;
          else if (cmd === "git") stdout = "";
          else assert.fail("unexpected observation command");
          return {status:0,stdout};
        },
      });
      assert.equal(code, scenario === "current" ? 0 : 1);
      assert.equal(waited, false);
      assert.doesNotMatch(logs.join(), /secret-token/);
      assert.ok(commands.every(c => c[0] === "/fake/multica" || c[0] === "git" || ["cat","sha256sum"].includes(c[3])));
    } catch (e) {
      if (scenario !== "changed deployment") throw e;
      assert.match(e.message, /deployment changed/);
    } finally { rmSync(dir,{recursive:true,force:true}); }
  });
}
