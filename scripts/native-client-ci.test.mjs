// RC-251: this fork ships the web client (desktop browsers and mobile PWA)
// only. No CI, release or promotion path may build, test, package or
// require the native desktop (Electron) or mobile (Expo) apps.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { parse } from "yaml";

const read = (path) => readFileSync(new URL(`../${path}`, import.meta.url), "utf8");
const workflow = (name) => parse(read(`.github/workflows/${name}`));
const NATIVE = ["@multica/desktop", "@multica/mobile"];
const NATIVE_PATH = /(^|[\s'"=/])apps\/(desktop|mobile)(\/|\b)/;
const UPSTREAM_ONLY = "github.repository == 'multica-ai/multica'";

// Returns why a turbo command line would select a native package, or null.
export function nativeSelection(line) {
  const filters = [...line.matchAll(/--filter[= ]+['"]?([^'"\s]+)/g)].map((m) => m[1]);
  const positive = filters.filter((f) => !f.startsWith("!"));
  if (positive.length) {
    const hit = positive.find((f) => NATIVE.some((pkg) => f.replace(/\.+$/, "") === pkg));
    return hit ? `selects ${hit}` : null;
  }
  const missing = NATIVE.filter((pkg) => !filters.includes(`!${pkg}`));
  return missing.length ? `does not exclude ${missing.join(", ")}` : null;
}

function turboTaskLines(text) {
  return text.split("\n").filter((l) => /\bturbo\s+(run\s+)?(build|typecheck|lint|test)\b/.test(l));
}

test("filter helper rejects any turbo selection that reaches a native app", () => {
  assert.match(nativeSelection("turbo build --filter='!@multica/docs'"), /desktop.*mobile/);
  assert.match(nativeSelection("turbo test --filter='!@multica/mobile'"), /desktop/);
  assert.match(nativeSelection("turbo build --filter=@multica/desktop"), /selects/);
  assert.match(nativeSelection("turbo test"), /does not exclude/);
  assert.equal(nativeSelection("turbo test --filter='@multica/views' -- --shard=1/3"), null);
  assert.equal(nativeSelection("turbo lint --filter='!@multica/desktop' --filter='!@multica/mobile'"), null);
});

test("CI turbo tasks never build, type check, lint or test a native app", () => {
  const ci = workflow("ci.yml");
  const lines = Object.values(ci.jobs).flatMap((job) =>
    (job.steps ?? []).flatMap((step) => turboTaskLines(step.run ?? "")));
  assert.ok(lines.length >= 3, "expected the frontend turbo steps");
  for (const line of lines) assert.equal(nativeSelection(line), null, line.trim());
  assert.doesNotMatch(read(".github/workflows/ci.yml"), NATIVE_PATH);
});

test("root verification scripts used by CI and check.sh skip native apps", () => {
  const { scripts } = JSON.parse(read("package.json"));
  for (const name of ["build", "typecheck", "lint", "test"]) {
    assert.equal(nativeSelection(scripts[name]), null, `${name}: ${scripts[name]}`);
  }
});

test("release packages no native app and promotion waits only on shipped artifacts", () => {
  const text = read(".github/workflows/release.yml");
  assert.doesNotMatch(text, NATIVE_PATH);
  assert.doesNotMatch(text, /electron|package\.mjs/i);
  const { jobs } = parse(text);
  for (const [id, job] of Object.entries(jobs)) {
    for (const need of [job.needs ?? []].flat()) assert.ok(jobs[need], `${id} needs missing job ${need}`);
  }
  const needs = [jobs.promote.needs].flat();
  assert.ok(needs.includes("verify"));
  assert.ok(needs.includes("release"), "promotion must still wait for the CLI release upload");
  assert.equal(jobs.promote.uses, "./.github/workflows/promote-release.yml");
  assert.doesNotMatch(read("scripts/promote-release.mjs"), /desktop|latest-.*\.yml/i);
});

test("dedicated native workflows cannot run in this fork on any trigger", () => {
  for (const name of ["desktop-smoke.yml", "mobile-verify.yml"]) {
    const { jobs } = workflow(name);
    for (const [id, job] of Object.entries(jobs)) {
      assert.equal(job.if, UPSTREAM_ONLY, `${name} job ${id}`);
    }
  }
});
