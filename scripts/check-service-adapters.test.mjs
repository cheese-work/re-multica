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
  [router]: 'package main\nfunc routes() { r.Get("/apps", h.ListApps); r.Route("/apps", func(r chi.Router) {}) }\n',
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
  put(router, baseline[router].replace("func(r chi.Router) {}", 'func(r chi.Router) { r.Get("/team/access/{memberId}", h.TeamConnectionAccess) }') +
    'func link() { r.\n Get("/connectors/{slug}/project", h.ConnectorProject) }\n');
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
  ["remote registry writes from a router", router, 'func install() { connectedapps.BuiltinRemoteApps = append(connectedapps.BuiltinRemoteApps, connectedapps.RemoteApp{Slug: "sample"}) }'],
  ["remote registry writes from a handler", "server/internal/handler/setup.go", 'func install() { connectedapps.BuiltinRemoteApps[0] = sample }'],
  ["remote registry replacement", "server/internal/handler/setup.go", 'func install() { connectedapps.BuiltinRemoteApps = externalApps }'],
  ["backend dispatch in agent.New", "server/pkg/agent/agent.go", 'func New(agentType string, cfg Config) (Backend, error) { switch agentType { case "sample": return newSample(cfg) }; return nil, nil }'],
  ["renamed channel router", router, 'import channels "github.com/multica-ai/multica/server/internal/integrations/channel/engine"\nfunc install() { cr := channels.NewRouter(issues, tasks, reader, cfg); cr.Register(kind, resolver) }'],
  ["typed channel registry parameter", "server/internal/handler/setup.go", 'import "github.com/multica-ai/multica/server/internal/integrations/channel"\nfunc install(cr *channel.Registry) { cr.Register(kind, factory) }'],
  ["invalid JSON manifest", "examples/plugins/sample/multica.plugin.json", '{"scopes": ['],
  ["non-object manifest", "examples/plugins/sample/multica.plugin.json", "[]"],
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

for (const [name, path, code] of [
  ["ordinary router config and HTTP setup", router, 'func configure() { level := os.Getenv("LOG_LEVEL"); client.Do(req); logger.SetLevel(level) }'],
  ["connector builder iteration", "server/internal/connectedapps/connector.go", 'func connectors() { for _, build := range connectorBuilders { logger.Debug("loading"); add(build()) } }'],
  ["connector-returning helper", "server/internal/connectedapps/connector.go", 'func first(c Connector) Connector { return c }'],
  ["generic backend processing", "server/pkg/agent/agent.go", 'func New(agentType string, cfg Config) (Backend, error) { switch agentType { default: return configure(cfg) } }'],
  ["unrelated registration", router, 'func install(cr *metrics.Registry) { cr.Register(kind, collector) }'],
  ["generic handler map", "server/internal/handler/setup.go", 'func install() { factories := map[string]func(){}; factories["generic"] = build }'],
]) {
  test(`allows ${name} in the worktree and committed tree`, (t) => {
    const { put, check, commit } = fixture(t);
    put(path, (baseline[path] ?? "package fixture\n") + code + "\n");
    for (const args of [[], [commit()]]) {
      const result = check(...args);
      assert.equal(result.status, 0, result.stderr);
    }
  });
}

test("existing connector can gain generic run visibility", (t) => {
  const { put, git, commit } = fixture(t);
  const path = "server/internal/connectedapps/connector.go";
  const code = 'package connectedapps\nvar c = Connector{Slug: "legacy"}\n';
  put(path, code);
  const base = commit();
  put(path, code.replace('Slug: "legacy"', 'Slug: "legacy", RunReadable: true'));
  const result = spawnSync(process.execPath, [script, base, commit()], {
    cwd: git("rev-parse", "--show-toplevel"), encoding: "utf8",
  });
  assert.equal(result.status, 0, result.stderr);
});

const manifest = "packages/dashboard-plugin/multica.plugin.json";
const dashboard = {
  manifest_version: 1,
  key: "example.dashboard",
  name: "Dashboard cards",
  version: "1.0.0",
  author: { name: "Example", url: "https://example.invalid" },
  scopes: ["metrics:read"],
  contributes: {
    surfaces: [{ key: "dashboard", type: "workspace_page", platforms: ["web"], name: "Dashboard cards", entry: "dashboard.js" }],
  },
};

const httpHook = { key: "sync", transport: { type: "http", url: "https://sample.invalid/sync" } };
const mcpHook = { key: "sync", transport: { type: "mcp", url: "https://sample.invalid/mcp" } };
const withHook = (hook) => ({ contributes: { ...dashboard.contributes, hooks: [hook] } });
for (const [name, addition] of [
  ["network scope", { scopes: [...dashboard.scopes, "net:sample.invalid"] }],
  ["secret config field", { config: { token: { type: "secret" } } }],
  ["HTTP hook URL", withHook(httpHook)],
  ["MCP hook URL", withHook(mcpHook)],
]) {
  for (const existing of [false, true]) {
    test(`rejects a new ${name} in a ${existing ? "tracked" : "new"} manifest`, (t) => {
      const { put, git, commit, base: initial } = fixture(t);
      if (existing) put(manifest, JSON.stringify(dashboard));
      const base = existing ? commit() : initial;
      put(manifest, JSON.stringify({ ...dashboard, ...addition }));
      assertManifestCheck(git, base, commit, 1);
    });
  }
}

function assertManifestCheck(git, base, commit, expected) {
  const cwd = git("rev-parse", "--show-toplevel");
  for (const args of [[], [commit()]]) {
    const result = spawnSync(process.execPath, [script, base, ...args], { cwd, encoding: "utf8" });
    assert.equal(result.status, expected, result.stderr);
    if (expected === 1) assert.ok(result.stderr.includes(manifest), result.stderr);
  }
}

test("allows a new metrics-only dashboard manifest", (t) => {
  const { put, git, commit, base } = fixture(t);
  put(manifest, JSON.stringify(dashboard));
  assertManifestCheck(git, base, commit, 0);
});

test("allows a version bump with existing service links", (t) => {
  const { put, git, commit } = fixture(t);
  const previous = { ...dashboard, ...withHook(httpHook), scopes: ["net:sample.invalid"], config: { token: { type: "secret" } } };
  put(manifest, JSON.stringify(previous));
  const base = commit();
  put(manifest, JSON.stringify({ ...previous, version: "1.0.1" }));
  assertManifestCheck(git, base, commit, 0);
});

test("compares curated catalog entries by slug", (t) => {
  const { put, check, commit } = fixture(t);
  const renamed = 'package connectedapps\nvar curatedApps = []CuratedApp{{Name: "Renamed", Slug: "legacy"}}\n';
  put(catalog, renamed);
  assert.equal(check(commit()).status, 0);
  put(catalog, renamed.replace('"legacy"', '"sample"'));
  const result = check(commit());
  assert.equal(result.status, 1, result.stderr);
  assert.ok(result.stderr.includes(catalog), result.stderr);
});
