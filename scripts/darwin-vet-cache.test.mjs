import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const workflow = readFileSync(new URL("../.github/workflows/ci.yml", import.meta.url), "utf8");
const job = workflow.match(/^  backend-darwin-vet:\n([\s\S]*?)(?=^  [\w-]+:)/m)[1];

test("Darwin vet reuses isolated compiler objects but always executes vet", () => {
  assert.match(job, /id: go\n/);
  assert.match(job, /key=go-build-darwin-arm64-\$\{\{ runner.os }}-\$\{\{ runner.arch }}-\$ImageOS-\$\{\{ steps.go.outputs.go-version }}-\$\{\{ hashFiles\('server\/go.sum'\) }}/);
  assert.match(job, /uses: actions\/cache\/restore@/);
  assert.match(job, /key: \$\{\{ steps.gocache.outputs.key }}/);
  assert.doesNotMatch(job, /github.sha|restore-keys:/);
  const vet = job.match(/      - name: Vet darwin build\n([\s\S]*?)(?=\n      - name:|$)/)[1];
  assert.doesNotMatch(vet, /\bif:/);
  assert.match(vet, /GOOS: darwin\n          GOARCH: arm64\n        run: go vet \.\/\.\.\./);
});

test("only a successful main push seeds a missing dependency cache", () => {
  const save = job.match(/      - name: Save Darwin build cache\n([\s\S]*)/)[1];
  assert.match(save, /if: \$\{\{ github.event_name == 'push' && steps.gocache.outcome == 'success' && steps.darwincache.outputs.cache-hit != 'true' }}/);
  assert.doesNotMatch(save, /always\(\)|!cancelled\(\)/);
  assert.match(save, /uses: actions\/cache\/save@/);
});
