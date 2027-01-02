import assert from "node:assert/strict";
import { mkdtemp, readdir, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { findReviewWait, ownerNotices, recordNotices } from "./doop-owner-notice.mjs";

const issue = "01000000-0000-0000-0000-000000000001";
const owner = "01000000-0000-0000-0000-000000000002";
const task = "01000000-0000-0000-0000-000000000003";
const prototype = {
  version: "v1", problems: 0, interactions: 4, ready_at: "2027-01-01T00:00:00Z",
  host: "doop.design", canvas: "example", start: "home",
  screenshot: "01000000-0000-0000-0000-000000000004",
  ui_comparison: {
    route: "/settings?tab=workspace", role: "owner", width: 1440,
    current_page: {
      route: "/settings?tab=workspace", role: "owner", width: 1440,
      commit: "8cc7b73b9f7273fc6933dbc0de8b209816604976",
      screenshot: "01000000-0000-0000-0000-000000000005", controls: ["Pause"],
    },
    adds_control: true,
  },
};
const wait = {
  filter_task_id: task, agent_id: owner, on_timeout: "wake",
  event_types: ["task.failed", "task.cancelled"], expires_at: "2027-01-01T12:00:00Z",
};
const run = { id: task, issue_id: issue, status: "running" };
const initial = { issue, owner, prototype, wait, run, now: new Date("2027-01-01T02:00:00Z") };
const cancelled = {
  ...initial,
  run: { ...run, status: "cancelled", completed_at: "2027-01-01T03:30:00Z" },
  now: new Date("2027-01-01T07:00:00Z"),
};

test("logs one draft with a pending review and one cancellation even with concurrent retries", async () => {
  const directory = await mkdtemp(join(tmpdir(), "doop-owner-notice-"));
  try {
    const pending = ownerNotices(initial);
    assert.deepEqual(pending.map(notice => notice.kind), ["draft"]);
    await Promise.all([recordNotices(directory, pending), recordNotices(directory, pending)]);
    assert.equal((await readdir(directory)).length, 1);
    const after = ownerNotices(cancelled);
    assert.deepEqual(after.map(notice => notice.kind), ["draft", "review-interrupted"]);
    await Promise.all([recordNotices(directory, after), recordNotices(directory, after)]);
    const files = await readdir(directory);
    assert.equal(files.length, 2);
    assert.deepEqual(await Promise.all(files.map(async file =>
      JSON.parse(await readFile(join(directory, file))))), after);
    assert.equal(after[0].screenshot, prototype.screenshot);
    assert.equal(after[0].url, "https://doop.design/c/example/proto?frame=home");
    assert.equal((after[1].message.match(/\?/g) ?? []).length, 1);
    await recordNotices(directory, ownerNotices({ ...initial, prototype: { ...prototype, version: "v2" } }));
    assert.equal((await readdir(directory)).length, 3);
  } finally {
    await rm(directory, { recursive: true });
  }
});

test("checks delivery hours, evening rollover and the native wait identity", () => {
  assert.equal(ownerNotices({ ...initial, now: new Date("2027-01-01T01:59:59Z") }).length, 0);
  assert.equal(ownerNotices({ ...initial, now: new Date("2027-01-01T14:00:00Z") }).length, 0);
  const overnight = { ...prototype, ready_at: "2027-01-01T16:00:00Z" };
  assert.equal(ownerNotices({ ...initial, prototype: overnight, wait: undefined, now: new Date("2027-01-02T02:00:00Z") }).length, 1);
  assert.equal(ownerNotices({ ...cancelled, now: new Date("2027-01-01T06:59:59Z") }).length, 1);
  assert.equal(ownerNotices({ ...cancelled, wait: { ...wait, filter_task_id: owner } }).length, 1);
  assert.equal(ownerNotices({ ...cancelled, wait: { ...wait, expires_at: null } }).length, 1);
  assert.equal(ownerNotices({ ...cancelled, run: { ...run, status: "completed" } }).length, 1);
  assert.equal(ownerNotices({ ...initial, now: new Date("2027-01-01T12:00:00Z") }).length, 2);
});

test("requires a checked clickable prototype with a picture on the configured host", () => {
  for (const change of [{ problems: 1 }, { problems: undefined }, { screenshot: "" },
    { interactions: 0 }, { host: "other.example" }, { start: "home&other=1" }]) {
    assert.equal(ownerNotices({ ...initial, prototype: { ...prototype, ...change } }).length, 0);
  }
});

test("defers an interruption while a linked retry is active and suppresses it after success", () => {
  const failed = { ...run, status: "failed", completed_at: "2027-01-01T03:30:00Z" };
  const retry = {
    id: "01000000-0000-0000-0000-000000000005", issue_id: issue, status: "failed",
    attribution: { retry_of_task_id: task },
  };
  const rerun = {
    id: "01000000-0000-0000-0000-000000000006", issue_id: issue, status: "running",
    attribution: { rerun_of_task_id: retry.id },
  };
  const unrelated = { id: owner, issue_id: issue, status: "completed" };
  const ready = { ...cancelled, run: failed };

  assert.deepEqual(ownerNotices({ ...ready, runs: [unrelated, retry, failed] }).map(n => n.kind),
    ["draft", "review-interrupted"]);
  assert.deepEqual(ownerNotices({ ...ready, runs: [rerun, retry, failed] }).map(n => n.kind), ["draft"]);
  assert.deepEqual(ownerNotices({
    ...ready, runs: [{ ...rerun, status: "completed" }, unrelated, retry, failed],
  }).map(n => n.kind), ["draft"]);
});

test("RC-1424: a failed lock run after the completed review rerun cannot prompt for UX again", () => {
  const rerun = {
    id: "01000000-0000-0000-0000-000000000006", issue_id: issue, status: "completed",
    attribution: { rerun_of_task_id: task },
  };
  const lock = { id: owner, issue_id: issue, status: "failed" };
  assert.deepEqual(ownerNotices({ ...cancelled, runs: [lock, rerun, cancelled.run] }).map(n => n.kind),
    ["draft"]);
});

test("a cancelled review is found through its typed wait without a stored wait ID", () => {
  const tagged = { ...wait, instruction: "doop-ux-review:v1\nReview was interrupted." };
  const otherVersion = { ...tagged, instruction: "doop-ux-review:v10" };
  const found = findReviewWait(prototype, [otherVersion, tagged]);
  assert.deepEqual(ownerNotices({ ...cancelled, wait: found }).map(n => n.kind),
    ["draft", "review-interrupted"]);
  assert.equal(findReviewWait(prototype, [otherVersion]), undefined);
});

test("a re-dispatched review uses the newest wait for the same version", () => {
  const first = { ...wait, id: owner, instruction: "doop-ux-review:v1" };
  const latest = { ...first, id: issue, filter_task_id: prototype.screenshot };
  const found = findReviewWait({ ...prototype, review_wait: first.id }, [first, latest]);
  assert.equal(found, latest);
  assert.deepEqual(ownerNotices({
    ...cancelled, wait: found, run: { ...cancelled.run, id: latest.filter_task_id },
  }).map(n => n.kind), ["draft", "review-interrupted"]);
  assert.deepEqual(ownerNotices({
    ...cancelled, wait: found, run: { ...run, id: latest.filter_task_id },
  }).map(n => n.kind), ["draft"]);
});

test("refuses a Stop draft with no matching current-page screenshot", () => {
  const draft = prototype.ui_comparison;
  for (const ui_comparison of [undefined, { ...draft, current_page: { ...draft.current_page, width: 390 } }]) {
    assert.throws(() => ownerNotices({ ...initial, prototype: { ...prototype, ui_comparison } }), /ui_comparison/);
  }
  const [notice] = ownerNotices(initial);
  assert.deepEqual(notice.ui_comparison.current_page, draft.current_page);
  assert.match(notice.message, /gộp/);
  const [newPage] = ownerNotices({ ...initial, prototype: {
    ...prototype, ui_comparison: { route: "/new-page", role: "owner", width: 1440, new_page: true },
  } });
  assert.match(newPage.message, /Trang mới/);
});
