import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const workflow = readFileSync(new URL("../.github/workflows/ci.yml", import.meta.url), "utf8");
const job = workflow.match(/^  backend-darwin-vet:\n([\s\S]*?)(?=^  [\w-]+:)/m)[1];

test("Darwin vet reuses isolated compiler objects but always executes vet", () => {
  assert.match(job, /id: go\n/);
  assert.match(job, /prefix=go-build-darwin-arm64-\$\{\{ runner.os }}-\$\{\{ runner.arch }}-\$ImageOS-\$\{\{ steps.go.outputs.go-version }}-/);
  assert.match(job, /uses: actions\/cache\/restore@/);
  assert.match(job, /key: \$\{\{ steps.gocache.outputs.prefix }}\$\{\{ github.sha }}/);
  assert.match(job, /restore-keys: \$\{\{ steps.gocache.outputs.prefix }}/);
  const vet = job.match(/      - name: Vet darwin build\n([\s\S]*?)(?=\n      - name:|$)/)[1];
  assert.doesNotMatch(vet, /\bif:/);
  assert.match(vet, /GOOS: darwin\n          GOARCH: arm64\n        run: go vet \.\/\.\.\./);
});

test("only a successful main push publishes pruned Darwin objects", () => {
  const prune = job.match(/      - name: Prune Darwin build cache\n([\s\S]*?)(?=\n      - name:)/)[1];
  const save = job.match(/      - name: Save Darwin build cache\n([\s\S]*)/)[1];
  for (const step of [prune, save]) {
    assert.match(step, /if: \$\{\{ github.event_name == 'push' && steps.gocache.outcome == 'success' }}/);
    assert.doesNotMatch(step, /always\(\)|!cancelled\(\)/);
  }
  assert.match(job, /touch -d '-1 hour' "\$RUNNER_TEMP\/darwin-build-epoch"/);
  assert.match(prune, /! -newer "\$RUNNER_TEMP\/darwin-build-epoch"/);
  assert.match(save, /uses: actions\/cache\/save@/);
});
