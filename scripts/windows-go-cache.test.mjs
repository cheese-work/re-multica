import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { parse } from "yaml";

const job = parse(readFileSync(new URL("../.github/workflows/ci.yml", import.meta.url), "utf8")).jobs["windows-execenv"];
const step = (name) => job.steps.find((item) => item.name === name);

test("Windows Go cache refreshes application objects from main with a compatible fallback", () => {
  const restore = step("Restore Go caches");
  const save = step("Save Go caches");
  assert.ok(restore.with.key.endsWith("-${{ github.sha }}"), "source changes must get a fresh main cache");
  const keys = restore.with["restore-keys"].trim().split("\n");
  assert.equal(keys.length, 2, "rolling namespace first, legacy static key last");
  assert.equal(keys[0], restore.with.key.slice(0, -"${{ github.sha }}".length));
  assert.match(keys[0], /^go-windows-v2-/);
  assert.ok(!keys[1].startsWith(keys[0]), "legacy exact match must not shadow rolling entries");
  assert.equal(save.with.key, restore.with.key);
  assert.equal(save.with.path, restore.with.path);
  assert.match(save.if, /success\(\).*github.event_name == 'push'/);
  assert.match(save.if, /steps.gocache.outputs.cache-hit != 'true'/);
  const prune = step("Prune Go build cache to this run's entries");
  assert.ok(job.steps.indexOf(prune) > job.steps.findLastIndex((item) => /go test/.test(item.run ?? "")));
  assert.ok(job.steps.indexOf(prune) < job.steps.indexOf(save));
  assert.match(prune.if, /success\(\).*github.event_name == 'push'/);
  assert.ok(prune.run.includes("${{ steps.gopaths.outputs.build }}"));
  assert.ok(!prune.run.includes("outputs.mod"), "never prune the module archive cache");
  assert.ok(step("Mark Go build cache epoch").run.includes("--mark"));
});

test("Windows cache hits never skip fresh tests", () => {
  const suites = job.steps.filter((item) => /go test/.test(item.run ?? ""));
  assert.ok(suites.length > 0);
  for (const suite of suites) {
    assert.match(suite.run, /-count=1/);
    assert.doesNotMatch(suite.if ?? "", /cache/);
  }
});
