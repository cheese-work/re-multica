import assert from "node:assert/strict";
import test from "node:test";
import { ensureChore } from "./doop-baseline-chore.mjs";

const sha = "a".repeat(40);
const next = "b".repeat(40);
const receipt = { from: "c".repeat(40), to: sha, report: "Shipped UI changes missing", files: ["packages/views/locales/en/agents.json"] };
function board(seed = []) {
  const rows = seed;
  const writes = [];
  const cli = (...args) => {
    const action = args[1];
    const value = (flag) => args[args.indexOf(flag) + 1];
    if (action === "list") return { issues: rows.slice(Number(value("--offset")), Number(value("--offset")) + 100), total: rows.length };
    if (action === "get") return rows.find((r) => r.id === args[2]);
    writes.push(action);
    if (action === "create") {
      rows.push({ id: `new-${rows.length + 1}`, identifier: `RC-${rows.length + 1}`, title: value("--title"), description: value("--description"), status_category: "todo", description_revision: 0 });
      assert.equal(value("--assignee-id"), "4fafa1d9-9de6-4f3f-91c5-ca09be6f7605");
      return rows.at(-1);
    }
    const row = rows.find((r) => r.id === args[2]);
    if (args.includes("--title")) row.title = value("--title");
    if (args.includes("--description")) row.description = value("--description");
    return row;
  };
  return { cli, rows, writes };
}

test("stale receipt creates one assigned chore; retry writes nothing; newer SHA reuses it", () => {
  const b = board();
  assert.match(ensureChore(receipt, "https://github.com/cheese-work/re-multica/actions/runs/1", b.cli), /created/);
  ensureChore(receipt, "retry", b.cli);
  assert.deepEqual(b.writes, ["create"]);
  b.rows[0].description += "\nManual checklist";
  ensureChore({ ...receipt, to: next }, "run2", b.cli);
  assert.equal(b.rows.length, 1);
  assert.match(b.rows[0].title, new RegExp(next));
  assert.match(b.rows[0].description, /Manual checklist/);
  assert.match(b.rows[0].description, new RegExp(sha));
  assert.match(b.rows[0].description, /JQmO0HcJLF/);
  assert.match(b.rows[0].description, /packages\/views\/locales\/en\/agents.json/);
  b.rows[0].status_category = "done";
  ensureChore(receipt, "retry old", b.cli);
  assert.equal(b.rows.length, 1, "closed records dedupe prior targets too");
});

test("A to B done, then B to A files a rollback target once", () => {
  const b = board();
  ensureChore({ ...receipt, from: sha, to: next }, "deploy-B", b.cli);
  b.rows[0].status_category = "done";
  ensureChore({ ...receipt, from: sha, to: next }, "retry-B", b.cli);
  assert.deepEqual(b.writes, ["create"], "closed B target still dedupes");

  assert.match(ensureChore({ ...receipt, from: next, to: sha }, "rollback-A", b.cli), /created/);
  assert.equal(b.rows.length, 2, "recorded ref and compare URL are not filed targets");
  assert.match(b.rows[1].title, new RegExp(sha));
  ensureChore({ ...receipt, from: next, to: sha }, "retry-A", b.cli);
  assert.deepEqual(b.writes, ["create", "create"], "retry of the rollback creates none");
});

test("paginates and reuses an existing legacy chore beyond page one", () => {
  const b = board(Array.from({ length: 101 }, (_, i) => ({ id: String(i), title: "other" })));
  b.rows.push({ id: "legacy", title: "chore(doop): update the Baseline page to deployed re-multica old", description: "Keep this checklist", description_revision: 1, status_category: "in_progress" });
  ensureChore(receipt, "run", b.cli);
  assert.equal(b.rows.length, 102);
  assert.match(b.rows.at(-1).description, /Keep this checklist/);
});

test("a failed list or ambiguous existing chores cannot create another", () => {
  assert.throws(() => ensureChore(receipt, "run", () => { throw Error("access denied"); }), /access denied/);
  const b = board([1, 2].map((i) => ({ id: String(i), title: "chore(doop): update the Baseline page to deployed re-multica old", status_category: "todo" })));
  assert.throws(() => ensureChore(receipt, "run", b.cli), /Multiple/);
  assert.deepEqual(b.writes, []);
});
