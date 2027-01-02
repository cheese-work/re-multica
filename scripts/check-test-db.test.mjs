import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { test } from "node:test";

// Scan logical commands so shell continuations and YAML run blocks are covered.
const startsDatabase = [
  /\b(?:podman|docker)["']?\s*(?:,\s*\[\s*["']|\s+)(?:container\s+)?(?:run|create)\b[^\n]*\b(?:postgres|pgvector)(?:[:/@\s"']|$)/i,
  /--tmpfs\s+\/var\/lib\/postgresql\/data[^\n]*\bpgvector\b/i,
  /\b(?:podman[- ]compose|docker[- ]compose)\b[^\n]*\b(?:up|run)\b[^\n]*\bpostgres\b/i,
];

function violation(source) {
  const logicalCommands = source.replace(/\\\r?\n/g, " ").replace(/^\s*#.*$/gm, "");
  return startsDatabase.some((pattern) => pattern.test(logicalCommands));
}

test("reject direct Postgres starts in repository scripts", () => {
  const exceptions = new Set([
    "scripts/test-db.sh",
    "scripts/check-test-db.test.mjs", // Deliberate violations below.
    "scripts/ensure-postgres.sh", // Persistent developer database.
    "scripts/baseline/run.sh", // Self-host stack used to capture the baseline.
    "scripts/cd-rehearse.mjs", // Rehearses the persistent production Compose stack.
    "server/internal/daemon/testdata/rc921-heredoc.command", // Parsed fixture, never executed.
  ]);
  const paths = execFileSync("git", ["ls-files", "-z"], {
    encoding: "utf8",
    cwd: new URL("..", import.meta.url),
  }).split("\0");
  const offenders = paths.filter((path) =>
    (/\.(?:sh|bash|command|js|mjs|ts|py)$/.test(path) || /^\.github\/workflows\/.*\.ya?ml$/.test(path)) &&
    !exceptions.has(path) &&
    violation(readFileSync(new URL(path, new URL("..", import.meta.url)), "utf8")));
  assert.deepEqual(offenders, [], "Start disposable PostgreSQL through scripts/test-db.sh");
});

test("the database start guard rejects a direct start and accepts the helper", () => {
  assert.ok(violation("podman run -d \\\n  docker.io/pgvector/pgvector:pg17"));
  assert.ok(violation('execFileSync("podman", ["run", "postgres:17"])'));
  assert.ok(violation("docker compose up -d postgres"));
  assert.ok(!violation("bash scripts/test-db.sh run -- go test ./..."));
});
