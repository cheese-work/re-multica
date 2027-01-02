import assert from "node:assert/strict";
import { spawnSync, execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

const script = fileURLToPath(new URL("./check-service-adapters.mjs", import.meta.url));
const catalog = "server/internal/connectedapps/catalog.go";
const router = "server/cmd/server/router.go";
const registry = "server/internal/integrations/channel/registry.go";
const baseline = {
  [catalog]: 'package connectedapps\nvar curatedApps = []CuratedApp{{Slug: "legacy"}}\n',
  [router]: 'package main\nfunc routes() { r.Get("/apps", h.ListApps) }\n',
  [registry]: 'package channel\nfunc (r *Registry) Register(t Type, f Factory) { r.factories[t] = f }\n',
};

function fixture(t) {
  const cwd = mkdtempSync(join(tmpdir(), "service-adapters-"));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const git = (...args) => execFileSync("git", args, { cwd, encoding: "utf8" }).trim();
  const put = (path, contents) => {
    mkdirSync(join(cwd, dirname(path)), { recursive: true });
    writeFileSync(join(cwd, path), contents);
  };
  const commit = () => {
    git("add", ".");
    git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture");
    return git("rev-parse", "HEAD");
  };
  git("init", "-q");
  for (const [path, contents] of Object.entries(baseline)) put(path, contents);
  const base = commit();
  const check = (...args) => spawnSync(process.execPath, [script, base, ...args], { cwd, encoding: "utf8" });
  return { put, git, commit, check, base };
}

test("current baseline, generic project link, and deletion pass", (t) => {
  const { put, check, commit } = fixture(t);
  assert.equal(check("HEAD").status, 0);
  put(router, baseline[router] + 'func link() { r.\n Get("/connectors/{slug}/project", h.ConnectorProject) }\n');
  put(catalog, "package connectedapps\nvar curatedApps = []CuratedApp{}\n");
  for (const args of [[], [commit()]]) {
    const result = check(...args);
    assert.equal(result.status, 0, result.stderr);
  }
});

for (const [name, path, code] of [
  ["catalog", catalog, 'var more = []CuratedApp{{Slug: "sample"}}'],
  ["connector builder", "server/internal/connectedapps/connector.go", "var connectorBuilders = []func() Connector{sampleConnector}"],
  ["remote MCP", "server/internal/connectedapps/remote.go", 'var app = RemoteApp{Slug: "sample", Endpoint: "https://sample.invalid/mcp"}'],
  ["channel registry bypass", registry, 'func bypass(r *Registry) { r.factories[Type("sample")] = factory }'],
  ["channel package", "server/internal/integrations/sample/channel.go", "package sample"],
  ["model provider", "server/pkg/agent/models.go", 'var x = map[string]ModelProvider{"sample": provider}'],
  ["model provider dispatch", "server/pkg/agent/models.go", 'func models() { switch providerType { case "sample": discover() } }'],
  ["registry append", catalog, 'func register() { curatedApps = append(curatedApps, sample) }'],
  ["manifest", "examples/plugins/sample/multica.plugin.json", '{"id":"sample"}'],
  ["route", router, 'func sample() { r.With(auth).\nPost("/apps/sample/sync", h.SampleSync) }'],
  ["credential", "server/internal/connectedapps/sample.go", 'var secret = os.Getenv("SAMPLE_TOKEN")'],
  ["network", "server/internal/connectedapps/sample.go", "func sync() { client.Do(req) }"],
  ["ledger", "fork-features/service-adapter-exceptions.json", '{"sample":true}'],
  ["baseline", "scripts/service-adapter-baseline.json", '{"sample":true}'],
]) {
  test(`rejects ${name} in the worktree and committed tree`, (t) => {
    const { put, check, commit } = fixture(t);
    put(path, (baseline[path] ?? "") + code + "\n");
    for (const args of [[], [commit()]]) {
      const result = check(...args);
      assert.equal(result.status, 1, result.stderr);
      assert.ok(result.stderr.includes(path), result.stderr);
    }
  });
}

test("a ledger already in base cannot authorize a new adapter", (t) => {
  const { put, git, commit } = fixture(t);
  put("fork-features/service-adapter-exceptions.json", '{"sample":true}');
  const base = commit();
  put(catalog, baseline[catalog] + 'var sample = CuratedApp{Slug: "sample"}\n');
  const head = commit();
  const result = spawnSync(process.execPath, [script, base, head], {
    cwd: git("rev-parse", "--show-toplevel"), encoding: "utf8",
  });
  assert.equal(result.status, 1, result.stderr);
  assert.ok(result.stderr.includes(catalog), result.stderr);
});

test("a deletion on the base branch is not misattributed to the PR", (t) => {
  const { put, git, commit, base } = fixture(t);
  put(catalog, "package connectedapps\nvar curatedApps = []CuratedApp{}\n");
  const newBase = commit();
  git("switch", "--detach", base);
  put("README.md", "Generic documentation\n");
  const head = commit();
  const result = spawnSync(process.execPath, [script, newBase, head], {
    cwd: git("rev-parse", "--show-toplevel"), encoding: "utf8",
  });
  assert.equal(result.status, 0, result.stderr);
});
