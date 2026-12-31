import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

const tag = "v0.17.4-20261228-1720";
const deploy = { tag_name: "deploy-123", draft: false, prerelease: false, assets: [] };
const cli = {
  ...deploy, tag_name: tag,
  assets: [
    ...["darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64"].map(
      (platform) => `multica-cli-${tag.slice(1)}-${platform}.tar.gz`,
    ),
    "checksums.txt",
  ].map((name) => ({ name, state: "uploaded", size: 1 })),
};
const incomplete = { ...cli, assets: cli.assets.slice(0, -1) };

function restore(t, latest, candidates) {
  const dir = mkdtempSync(join(tmpdir(), "fork-cli-latest-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  writeFileSync(join(dir, "gh"), `#!/usr/bin/env bash
case "$1 $2" in
  "api repos/cheese-work/re-multica/releases/latest") printf '%s\\n' "$LATEST" ;;
  "api --paginate") printf '%s\\n' "$CANDIDATES" ;;
  "release edit") printf 'Promoted %s (%s)\\n' "$3" "$4" ;;
  *) exit 4 ;;
esac
`, { mode: 0o755 });

  return spawnSync("bash", ["scripts/restore-fork-cli-latest.sh"], {
    encoding: "utf8",
    env: {
      ...process.env,
      PATH: `${dir}:${process.env.PATH}`,
      GH_REPO: "cheese-work/re-multica",
      LATEST: JSON.stringify(latest),
      CANDIDATES: candidates.map((release) => JSON.stringify(release)).join("\n"),
    },
  });
}

test("a deploy Latest is replaced by the first complete published CLI release", (t) => {
  const result = restore(t, deploy, [deploy, { ...cli, draft: true }, incomplete, cli]);
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stdout.trim(), `Promoted ${tag} (--latest)`);
});

test("a complete CLI Latest is left alone and an incomplete candidate cannot be promoted", (t) => {
  const healthy = restore(t, cli, []);
  assert.equal(healthy.status, 0, healthy.stderr);
  assert.doesNotMatch(healthy.stdout, /Promoted/);

  const invalid = restore(t, deploy, [incomplete]);
  assert.equal(invalid.status, 1, invalid.stderr);
  assert.match(invalid.stderr, /No complete fork CLI release/);
  assert.doesNotMatch(invalid.stdout, /Promoted/);
});
