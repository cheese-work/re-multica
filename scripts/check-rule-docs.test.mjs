import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import {
  checkDocBudgets,
  checkDuplicateRules,
  checkWeeklyFreeze,
  countO200kTokens,
  evaluateG4WorkMix,
  evaluateGuard,
  unicodeLength,
} from "./check-rule-docs.mjs";

const scriptPath = fileURLToPath(new URL("./check-rule-docs.mjs", import.meta.url));

function makeExactTokenDoc(targetTokens) {
  // " a" is 1 token in o200k_base (after the initial "a" token); wrap to <=120 chars/line.
  const lines = [];
  let current = [];
  for (let i = 0; i < targetTokens; i++) {
    current.push("a");
    if (current.length === 40) {
      lines.push(current.join(" "));
      current = [];
    }
  }
  if (current.length > 0) lines.push(current.join(" "));
  let text = lines.join("\n");
  while (countO200kTokens(text) > targetTokens) {
    text = text.slice(0, text.lastIndexOf(" "));
  }
  while (countO200kTokens(text) < targetTokens) {
    text += " a";
  }
  assert.equal(countO200kTokens(text), targetTokens);
  return text;
}

function makeDocEntry(label, content, overrides = {}) {
  const updatedAt = overrides.updated_at ?? "2026-12-19T17:50:37Z";
  const versionCount = overrides.version_count ?? 1;
  const docId = overrides.id ?? `doc-${label}`;
  return {
    label,
    fetched_at: overrides.fetched_at ?? "2026-12-19T18:00:00Z",
    doc: {
      id: docId,
      title: overrides.title ?? label,
      revision: overrides.revision ?? versionCount,
      version_count: versionCount,
      updated_at: updatedAt,
      content,
    },
    history: overrides.history ?? [
      {
        doc_id: docId,
        number: versionCount,
        action: "edit",
        issue_id: overrides.issue_id ?? "issue-freeze-1",
        created_at: updatedAt,
        updated_at: updatedAt,
        message: "weekly batch",
      },
    ],
  };
}

function makeSnapshot({ capturedAt = "2026-12-19T17:35:43Z", issues = [], runs = [] } = {}) {
  return {
    schema: "rc146-snapshot/1",
    captured_at: capturedAt,
    agents: [],
    issues,
    runs,
    github_prs: {},
    warnings: [],
  };
}

test("token budget enforces exact 1200 o200k_base limit and handles special token literals", () => {
  const atLimit = makeExactTokenDoc(1200);
  const overLimit = `${atLimit} a`;
  assert.equal(countO200kTokens(overLimit), 1201);

  const pass = checkDocBudgets([makeDocEntry("readme", atLimit), makeDocEntry("craft", "Short valid doc.")], {
    maxTokens: 1200,
    maxLineChars: 180,
  });
  assert.deepEqual(pass.violations, []);
  assert.equal(pass.metrics[0].tokens, 1200);

  const fail = checkDocBudgets([makeDocEntry("readme", overLimit)], {
    maxTokens: 1200,
    maxLineChars: 180,
  });
  assert.equal(fail.violations.length, 1);
  assert.equal(fail.violations[0].code, "token_budget_excess");
  assert.equal(fail.violations[0].actual, 1201);

  assert.ok(countO200kTokens("literal <|endoftext|> marker") > 0);
});

test("line width enforces exact 180 Unicode code points for ASCII, Vietnamese, and astral emoji", () => {
  const emoji180 = "😀".repeat(180);
  assert.equal(emoji180.length, 360); // UTF-16 code units would false-fail
  assert.equal(unicodeLength(emoji180), 180);

  const vn180 = "ệ".repeat(180);
  assert.equal(Buffer.byteLength(vn180, "utf8"), 540);
  assert.equal(unicodeLength(vn180), 180);

  const pass = checkDocBudgets(
    [makeDocEntry("readme", `${emoji180}\r\n${vn180}\n${"x".repeat(180)}`)],
    { maxTokens: 1200, maxLineChars: 180 },
  );
  assert.deepEqual(pass.violations, []);

  const fail = checkDocBudgets(
    [makeDocEntry("readme", `ok\n${"😀".repeat(181)}`)],
    { maxTokens: 1200, maxLineChars: 180 },
  );
  assert.equal(fail.violations.length, 1);
  assert.equal(fail.violations[0].code, "line_width_excess");
  assert.equal(fail.violations[0].line, 2);
  assert.equal(fail.violations[0].actual, 181);
});

test("duplicate rule guard rejects exact, formatted, and restated standing rules while allowing references and boilerplate", () => {
  const cleanDocs = [
    makeDocEntry(
      "readme",
      [
        "## Overview",
        "| Key | Value |",
        "| --- | --- |",
        "- Use [Craft](mention://doc/craft-1) for estimates, engineering limits, hosts and the weekly rule budget.",
        "- Follow [Register](mention://doc/reg-1) for delegated authority.",
        "- See [RC-100](mention://issue/rc-100) for PR lifecycle.",
        "- No action needed.",
      ].join("\n"),
    ),
    makeDocEntry(
      "craft",
      [
        "## Overview",
        "| Key | Value |",
        "| --- | --- |",
        "- Use the [README](mention://doc/readme-1) for workflow sources and acceptance.",
        "- Keep each PR to ≤300 changed production lines against its merge base.",
        "- Protect ≥80% product time and include unknown seconds in the total per [RC-51 G4](mention://issue/rc-51).",
        "- No action needed.",
      ].join("\n"),
    ),
  ];
  assert.deepEqual(checkDuplicateRules(cleanDocs).violations, []);

  // Exact duplicate with formatting differences across docs -> FAIL
  const exactDupDocs = [
    makeDocEntry("readme", "- **Keep each PR to <= 300 changed production lines** against its merge base."),
    makeDocEntry("craft", "- Keep each PR to ≤300 changed production lines against its merge base."),
  ];
  const exactRes = checkDuplicateRules(exactDupDocs);
  assert.ok(exactRes.violations.some((v) => v.code === "duplicate_standing_rule"));

  // Restated normative policy rule across docs -> FAIL
  const restatedDocs = [
    makeDocEntry("readme", "- Always cap production changes in each PR at 300 changed lines against merge base."),
    makeDocEntry("craft", "- Keep each PR to ≤300 changed production lines against its merge base."),
  ];
  const restatedRes = checkDuplicateRules(restatedDocs);
  assert.ok(restatedRes.violations.some((v) => v.code === "duplicate_standing_rule"));

  // Duplicate inside the same doc -> FAIL
  const withinDocDup = [
    makeDocEntry(
      "craft",
      [
        "- Allow one consolidated batch per rolling seven days across standing docs.",
        "- Allow one consolidated batch per rolling seven days across standing docs.",
      ].join("\n"),
    ),
  ];
  assert.ok(checkDuplicateRules(withinDocDup).violations.some((v) => v.code === "duplicate_standing_rule"));
});

test("weekly freeze allows one consolidated batch across both docs, rejects a second within 7 days, and allows after 7 days", () => {
  const freezeStart = "2026-12-19T17:50:37Z";
  const singleBatch = [
    makeDocEntry("readme", "doc a", {
      version_count: 69,
      updated_at: "2026-12-19T17:50:37Z",
      fetched_at: "2026-12-19T18:00:00Z",
      history: [
        { doc_id: "doc-readme", number: 69, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:50:37Z" },
        { doc_id: "doc-readme", number: 68, action: "edit", issue_id: "rc-82", created_at: "2026-12-18T11:51:49Z" },
      ],
    }),
    makeDocEntry("craft", "doc b", {
      version_count: 21,
      updated_at: "2026-12-19T17:50:37Z",
      fetched_at: "2026-12-19T18:00:00Z",
      history: [
        { doc_id: "doc-craft", number: 21, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:50:37Z" },
        { doc_id: "doc-craft", number: 20, action: "edit", issue_id: "rc-126", created_at: "2026-12-19T17:12:43Z" },
      ],
    }),
  ];
  const pass1 = checkWeeklyFreeze(singleBatch, { asOf: "2026-12-19T18:00:00Z", freezeStart, windowDays: 7 });
  assert.deepEqual(pass1.violations, []);
  assert.equal(pass1.batches.length, 1);

  // Second batch at +6d 23h 59m 59s (1 second inside 7 days) -> FAIL
  const justInside7d = [
    makeDocEntry("readme", "doc a", {
      version_count: 69,
      updated_at: "2026-12-19T17:50:37Z",
      fetched_at: "2026-12-26T17:50:36Z",
      history: [{ doc_id: "doc-readme", number: 69, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:50:37Z" }],
    }),
    makeDocEntry("craft", "doc b", {
      version_count: 22,
      updated_at: "2026-12-26T17:50:36Z",
      fetched_at: "2026-12-26T17:50:36Z",
      history: [
        { doc_id: "doc-craft", number: 22, action: "edit", issue_id: "rc-200", created_at: "2026-12-26T17:50:36Z" },
        { doc_id: "doc-craft", number: 21, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:50:37Z" },
      ],
    }),
  ];
  const fail7d = checkWeeklyFreeze(justInside7d, { asOf: "2026-12-26T17:50:36Z", freezeStart, windowDays: 7 });
  assert.ok(fail7d.violations.some((v) => v.code === "second_batch_in_window"));

  // Second batch at exact +7d 00h 00m 00s -> PASS
  const exact7d = [
    makeDocEntry("readme", "doc a", {
      version_count: 69,
      updated_at: "2026-12-19T17:50:37Z",
      fetched_at: "2026-12-26T17:50:37Z",
      history: [{ doc_id: "doc-readme", number: 69, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:50:37Z" }],
    }),
    makeDocEntry("craft", "doc b", {
      version_count: 22,
      updated_at: "2026-12-26T17:50:37Z",
      fetched_at: "2026-12-26T17:50:37Z",
      history: [
        { doc_id: "doc-craft", number: 22, action: "edit", issue_id: "rc-200", created_at: "2026-12-26T17:50:37Z" },
        { doc_id: "doc-craft", number: 21, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:50:37Z" },
      ],
    }),
  ];
  const pass7d = checkWeeklyFreeze(exact7d, { asOf: "2026-12-26T17:50:37Z", freezeStart, windowDays: 7 });
  assert.deepEqual(pass7d.violations, []);
  assert.equal(pass7d.batches.length, 1);

  // Conflicting issue_id within 5 seconds counts as 2 separate batches -> FAIL
  const conflictIssue = [
    makeDocEntry("readme", "doc a", {
      version_count: 69,
      updated_at: "2026-12-19T17:50:37Z",
      fetched_at: "2026-12-19T18:00:00Z",
      history: [{ doc_id: "doc-readme", number: 69, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:50:37Z" }],
    }),
    makeDocEntry("craft", "doc b", {
      version_count: 21,
      updated_at: "2026-12-19T17:50:42Z",
      fetched_at: "2026-12-19T18:00:00Z",
      history: [{ doc_id: "doc-craft", number: 21, action: "edit", issue_id: "rc-999", created_at: "2026-12-19T17:50:42Z" }],
    }),
  ];
  const failConflict = checkWeeklyFreeze(conflictIssue, { asOf: "2026-12-19T18:00:00Z", freezeStart, windowDays: 7 });
  assert.ok(failConflict.violations.some((v) => v.code === "second_batch_in_window"));
});

test("stale data detection rejects lagging history, stale doc readbacks, and missing history", () => {
  const staleHistory = [
    makeDocEntry("readme", "doc a", {
      version_count: 70,
      updated_at: "2026-12-19T18:00:00Z",
      fetched_at: "2026-12-19T18:01:00Z",
      history: [{ doc_id: "doc-readme", number: 69, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:50:37Z" }],
    }),
  ];
  const res1 = checkWeeklyFreeze(staleHistory, { asOf: "2026-12-19T18:01:00Z", freezeStart: "2026-12-19T17:50:37Z" });
  assert.ok(res1.violations.some((v) => v.code === "stale_history"));

  const staleReadback = [
    makeDocEntry("readme", "doc a", {
      version_count: 69,
      updated_at: "2026-12-19T17:50:37Z",
      fetched_at: "2026-12-18T10:00:00Z",
      history: [{ doc_id: "doc-readme", number: 69, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:50:37Z" }],
    }),
  ];
  const res2 = checkWeeklyFreeze(staleReadback, {
    asOf: "2026-12-20T12:00:00Z",
    freezeStart: "2026-12-19T17:50:37Z",
    maxDocAgeSeconds: 3600,
  });
  assert.ok(res2.violations.some((v) => v.code === "stale_doc_readback"));

  const emptyHistory = [makeDocEntry("readme", "doc a", { history: [] })];
  const res3 = checkWeeklyFreeze(emptyHistory, { asOf: "2026-12-19T18:00:00Z" });
  assert.ok(res3.violations.some((v) => v.code === "missing_history"));
});

test("RC-51 G4 work-mix reuses RC-146 snapshot, clips concurrent runs, includes unknown in denominator, and never passes unknown", () => {
  const issues = [
    { id: "iss-prod", identifier: "P-1", project_id: "proj-prod" },
    { id: "iss-meta", identifier: "M-1", project_id: "proj-meta" },
    { id: "iss-noproj", identifier: "U-1", project_id: null },
  ];

  // Exact 80.0%: two concurrent product runs (40s + 40s = 80s) + 10s meta + 10s unattributed (chat) = 100s -> 80.0% PASS
  const snapPass = makeSnapshot({
    capturedAt: "2026-12-19T18:00:00Z",
    issues,
    runs: [
      { id: "r1", issue_id: "iss-prod", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:00:40Z" },
      // Concurrent overlapping product run counts separately
      { id: "r2", issue_id: "iss-prod", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:00:40Z" },
      // Duplicate run ID must be deduped
      { id: "r2", issue_id: "iss-prod", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:00:40Z" },
      { id: "r3", issue_id: "iss-meta", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:00:10Z" },
      { id: "r4", issue_id: "", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:00:10Z" },
      // Cancelled before start = 0s, not unmeasured
      { id: "r5", issue_id: "iss-meta", status: "cancelled", started_at: null, completed_at: "2026-12-19T17:01:00Z" },
    ],
  });
  const g4Pass = evaluateG4WorkMix(snapPass, {
    asOf: "2026-12-19T18:00:00Z",
    productProjectIds: ["proj-prod"],
    nonProductProjectIds: ["proj-meta"],
  });
  assert.equal(g4Pass.verdict, "PASS");
  assert.equal(g4Pass.productSeconds, 80);
  assert.equal(g4Pass.metaSeconds, 10);
  assert.equal(g4Pass.unknownSeconds, 10);
  assert.equal(g4Pass.totalSeconds, 100);
  assert.equal(g4Pass.productRatio, 0.8);

  // Unknown drags 80 / (80 + 10) = 88.9% down to 80 / (80 + 10 + 11) = 79.2% -> HOLD
  const snapHold = makeSnapshot({
    capturedAt: "2026-12-19T18:00:00Z",
    issues,
    runs: [
      { id: "r1", issue_id: "iss-prod", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:01:20Z" },
      { id: "r2", issue_id: "iss-meta", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:00:10Z" },
      { id: "r3", issue_id: "iss-noproj", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:00:11Z" },
    ],
  });
  const g4Hold = evaluateG4WorkMix(snapHold, {
    asOf: "2026-12-19T18:00:00Z",
    productProjectIds: ["proj-prod"],
    nonProductProjectIds: ["proj-meta"],
  });
  assert.equal(g4Hold.verdict, "HOLD");
  assert.ok(g4Hold.reasons.includes("g4_below_threshold"));

  // Empty window -> HOLD (unknown cannot pass)
  const g4Empty = evaluateG4WorkMix(makeSnapshot({ capturedAt: "2026-12-19T18:00:00Z", issues, runs: [] }), {
    asOf: "2026-12-19T18:00:00Z",
    productProjectIds: ["proj-prod"],
  });
  assert.equal(g4Empty.verdict, "HOLD");
  assert.ok(g4Empty.reasons.includes("g4_empty_window"));

  // Unmeasured completed run -> HOLD (unknown duration cannot pass)
  const snapUnmeasured = makeSnapshot({
    capturedAt: "2026-12-19T18:00:00Z",
    issues,
    runs: [
      { id: "r1", issue_id: "iss-prod", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:01:40Z" },
      { id: "r2", issue_id: "iss-meta", status: "completed", started_at: null, completed_at: "2026-12-19T17:02:00Z" },
    ],
  });
  const g4Unmeasured = evaluateG4WorkMix(snapUnmeasured, {
    asOf: "2026-12-19T18:00:00Z",
    productProjectIds: ["proj-prod"],
  });
  assert.equal(g4Unmeasured.verdict, "HOLD");
  assert.ok(g4Unmeasured.reasons.includes("g4_unmeasured_runs"));

  // Stale snapshot -> HOLD
  const g4Stale = evaluateG4WorkMix(snapPass, {
    asOf: "2026-12-22T00:00:00Z",
    maxSnapshotAgeSeconds: 86400,
    productProjectIds: ["proj-prod"],
  });
  assert.equal(g4Stale.verdict, "HOLD");
  assert.ok(g4Stale.reasons.includes("g4_stale_snapshot"));
});

test("CLI offline bundle replay returns deterministic JSON and exit codes 0, 1, and 2", () => {
  const dir = mkdtempSync(join(tmpdir(), "rule-docs-test-"));
  try {
    const bundlePath = join(dir, "bundle.json");
    const snapHoldPath = join(dir, "snap-hold.json");
    const snapPassPath = join(dir, "snap-pass.json");
    const cfgPath = join(dir, "config.json");

    writeFileSync(
      bundlePath,
      JSON.stringify({
        fetched_at: "2026-12-19T18:00:00Z",
        docs: [
          makeDocEntry("readme", "- Use [Craft](mention://doc/c) for limits."),
          makeDocEntry("craft", "- Keep each PR to ≤300 changed production lines."),
        ],
      }),
    );
    writeFileSync(
      snapPassPath,
      JSON.stringify(
        makeSnapshot({
          capturedAt: "2026-12-19T18:00:00Z",
          issues: [{ id: "i1", identifier: "P-1", project_id: "proj-prod" }],
          runs: [{ id: "r1", issue_id: "i1", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:01:00Z" }],
        }),
      ),
    );
    writeFileSync(
      snapHoldPath,
      JSON.stringify(
        makeSnapshot({
          capturedAt: "2026-12-19T18:00:00Z",
          issues: [{ id: "i1", identifier: "M-1", project_id: "proj-meta" }],
          runs: [{ id: "r1", issue_id: "i1", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:01:00Z" }],
        }),
      ),
    );
    writeFileSync(
      cfgPath,
      JSON.stringify({
        freezeStart: "2026-12-19T17:50:37Z",
        productProjectIds: ["proj-prod"],
        nonProductProjectIds: ["proj-meta"],
      }),
    );

    // Exit 0 when docs + G4 both PASS (and byte-identical across 2 runs)
    const argsPass = [scriptPath, "--bundle", bundlePath, "--snapshot", snapPassPath, "--config", cfgPath, "--as-of", "2026-12-19T18:00:00Z", "--json"];
    const out1 = execFileSync(process.execPath, argsPass, { encoding: "utf8" });
    const out2 = execFileSync(process.execPath, argsPass, { encoding: "utf8" });
    assert.equal(out1, out2);
    assert.equal(JSON.parse(out1).exitCode, 0);

    // Exit 2 when docs PASS but G4 is HOLD
    let holdCode = 0;
    let holdOut = "";
    try {
      execFileSync(
        process.execPath,
        [scriptPath, "--bundle", bundlePath, "--snapshot", snapHoldPath, "--config", cfgPath, "--as-of", "2026-12-19T18:00:00Z", "--json"],
        { encoding: "utf8" },
      );
    } catch (err) {
      holdCode = err.status;
      holdOut = err.stdout;
    }
    assert.equal(holdCode, 2);
    assert.equal(JSON.parse(holdOut).g4.verdict, "HOLD");

    // Exit 1 when doc check fails
    const badBundlePath = join(dir, "bad.json");
    writeFileSync(
      badBundlePath,
      JSON.stringify({
        fetched_at: "2026-12-19T18:00:00Z",
        docs: [makeDocEntry("readme", "x".repeat(181))],
      }),
    );
    let failCode = 0;
    try {
      execFileSync(process.execPath, [scriptPath, "--bundle", badBundlePath, "--as-of", "2026-12-19T18:00:00Z", "--json"], {
        encoding: "utf8",
      });
    } catch (err) {
      failCode = err.status;
    }
    assert.equal(failCode, 1);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("evaluateGuard combines doc and G4 outcomes with clean exit code precedence", () => {
  const res = evaluateGuard(
    {
      fetched_at: "2026-12-19T18:00:00Z",
      docs: [makeDocEntry("readme", "Short clean line.")],
    },
    { asOf: "2026-12-19T18:00:00Z", freezeStart: "2026-12-19T17:50:37Z" },
  );
  assert.equal(res.ok, true);
  assert.equal(res.exitCode, 0);

  // Empty docs fails closed
  const empty = evaluateGuard({ fetched_at: "2026-12-19T18:00:00Z", docs: [] }, { asOf: "2026-12-19T18:00:00Z" });
  assert.equal(empty.docsOk, false);
  assert.equal(empty.exitCode, 1);
  assert.ok(empty.violations.some((v) => v.code === "no_docs"));
});

test("issue-key references do not trigger duplicate false positives and unconfigured G4 holds", () => {
  const refDocs = [
    makeDocEntry("readme", "- See RC-5 for performance baselines, RC-15 for trials and RC-16 for cards.\n- See RC-51 for reporting definitions."),
    makeDocEntry("craft", "- Follow [Register](mention://doc/r1) for RC-51 delegated authority and RC-16 cards."),
  ];
  assert.deepEqual(checkDuplicateRules(refDocs).violations, []);

  const snap = makeSnapshot({
    capturedAt: "2026-12-19T18:00:00Z",
    issues: [{ id: "i1", identifier: "P-1", project_id: "proj-unknown" }],
    runs: [{ id: "r1", issue_id: "i1", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:01:00Z" }],
  });
  // Unconfigured product projects -> HOLD
  const uncfg = evaluateG4WorkMix(snap, { asOf: "2026-12-19T18:00:00Z" });
  assert.equal(uncfg.verdict, "HOLD");
  assert.ok(uncfg.reasons.includes("g4_unconfigured_projects"));

  // Project not in product or nonProduct lists -> unknownSeconds -> HOLD
  const unkProj = evaluateG4WorkMix(snap, {
    asOf: "2026-12-19T18:00:00Z",
    productProjectIds: ["proj-prod"],
    nonProductProjectIds: ["proj-meta"],
  });
  assert.equal(unkProj.verdict, "HOLD");
  assert.equal(unkProj.unknownSeconds, 60);
});

test("live CLI mode invokes only read-only doc get and doc history and writes replayable bundle", () => {
  const dir = mkdtempSync(join(tmpdir(), "rule-docs-live-"));
  try {
    const stubBin = join(dir, "fake-multica.mjs");
    const logPath = join(dir, "calls.log");
    const outBundle = join(dir, "replay.json");
    writeFileSync(
      stubBin,
      [
        `#!${process.execPath}`,
        `import { appendFileSync } from "node:fs";`,
        `const args = process.argv.slice(2);`,
        `appendFileSync(${JSON.stringify(logPath)}, args.join(" ") + "\\n");`,
        `const [cmd, sub, id] = args;`,
        `if (cmd !== "doc" || (sub !== "get" && sub !== "history")) process.exit(9);`,
        `if (sub === "get") console.log(JSON.stringify({ id, revision: 2, version_count: 2, updated_at: "2026-12-19T17:50:37Z", content: "Clean rule doc " + id }));`,
        `else console.log(JSON.stringify([{ doc_id: id, number: 2, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:50:37Z" }]));`,
      ].join("\n"),
      { mode: 0o755 },
    );

    const out = execFileSync(
      process.execPath,
      [
        scriptPath,
        "--live",
        "--multica-bin",
        stubBin,
        "--doc",
        "readme=doc-r",
        "--doc",
        "craft=doc-c",
        "--freeze-start",
        "2026-12-19T17:50:37Z",
        "--as-of",
        "2026-12-19T18:00:00Z",
        "--write-bundle",
        outBundle,
        "--json",
      ],
      { encoding: "utf8" },
    );
    const parsed = JSON.parse(out);
    assert.equal(parsed.exitCode, 0);
    assert.equal(parsed.docsOk, true);

    // Offline replay of written bundle produces identical result
    const replay = execFileSync(
      process.execPath,
      [scriptPath, "--bundle", outBundle, "--freeze-start", "2026-12-19T17:50:37Z", "--as-of", "2026-12-19T18:00:00Z", "--json"],
      { encoding: "utf8" },
    );
    assert.equal(replay, out);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("G4 holds when a completed run in the window lacks a run ID", () => {
  const snap = makeSnapshot({
    capturedAt: "2026-12-19T18:00:00Z",
    issues: [{ id: "iss-prod", identifier: "P-1", project_id: "proj-prod" }],
    runs: [
      { id: "r1", issue_id: "iss-prod", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:01:00Z" },
      // Missing run ID cannot be silently dropped into a 100% PASS
      { issue_id: "", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:01:00Z" },
    ],
  });
  const res = evaluateG4WorkMix(snap, {
    asOf: "2026-12-19T18:00:00Z",
    productProjectIds: ["proj-prod"],
  });
  assert.equal(res.verdict, "HOLD");
  assert.ok(res.reasons.includes("g4_unmeasured_runs"));
  assert.equal(res.unmeasuredRuns, 1);
  assert.equal(res.unknownSeconds, 60);
});

test("duplicate rule guard catches short exact standing rules while allowing short boilerplate and references", () => {
  const shortDup = [
    makeDocEntry("readme", "- Never share credentials.\n- No action needed."),
    makeDocEntry("craft", "- Never share credentials.\n- No action needed."),
  ];
  const res = checkDuplicateRules(shortDup);
  assert.equal(res.violations.length, 1);
  assert.equal(res.violations[0].code, "duplicate_standing_rule");
  assert.equal(res.violations[0].kind, "exact");
  assert.match(res.violations[0].first.text, /Never share credentials/);

  const shortRefsOnly = [
    makeDocEntry("readme", "- See [Craft](mention://doc/c).\n- No action needed.\n- Not applicable."),
    makeDocEntry("craft", "- See [Craft](mention://doc/c).\n- No action needed.\n- Not applicable."),
  ];
  assert.deepEqual(checkDuplicateRules(shortRefsOnly).violations, []);
});

test("weekly freeze bounds batch window from the first edit rather than chaining consecutive gaps", () => {
  const freezeStart = "2026-12-19T17:00:00Z";
  const chained = [
    makeDocEntry("readme", "doc a", {
      version_count: 5,
      updated_at: "2026-12-19T17:56:00Z",
      fetched_at: "2026-12-19T18:00:00Z",
      history: [
        { doc_id: "doc-readme", number: 5, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:56:00Z" },
        { doc_id: "doc-readme", number: 4, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:42:00Z" },
        { doc_id: "doc-readme", number: 3, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:28:00Z" },
        { doc_id: "doc-readme", number: 2, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:14:00Z" },
        { doc_id: "doc-readme", number: 1, action: "edit", issue_id: "rc-162", created_at: "2026-12-19T17:00:00Z" },
      ],
    }),
  ];
  const res = checkWeeklyFreeze(chained, {
    asOf: "2026-12-19T18:00:00Z",
    freezeStart,
    windowDays: 7,
    batchWindowSeconds: 900,
  });
  assert.ok(res.batches.length >= 2);
  assert.ok(res.violations.some((v) => v.code === "second_batch_in_window"));
});

test("rejects malformed or out-of-range numeric CLI flags and config thresholds", () => {
  const dir = mkdtempSync(join(tmpdir(), "rule-docs-num-"));
  try {
    const bundlePath = join(dir, "bundle.json");
    const snapPath = join(dir, "snap.json");
    writeFileSync(
      bundlePath,
      JSON.stringify({
        fetched_at: "2026-12-19T18:00:00Z",
        docs: [makeDocEntry("readme", "Short clean line.")],
      }),
    );
    writeFileSync(
      snapPath,
      JSON.stringify(
        makeSnapshot({
          capturedAt: "2026-12-19T18:00:00Z",
          issues: [
            { id: "i1", identifier: "P-1", project_id: "proj-prod" },
            { id: "i2", identifier: "M-1", project_id: "proj-meta" },
          ],
          runs: [
            { id: "r1", issue_id: "i1", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:00:50Z" },
            { id: "r2", issue_id: "i2", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:00:50Z" },
          ],
        }),
      ),
    );

    for (const badFlags of [
      ["--g4-min-ratio", "80%"],
      ["--g4-min-ratio", "1.5"],
      ["--g4-min-ratio", ""],
      ["--max-tokens", "NaN"],
      ["--max-tokens", "0"],
      ["--window-days", "-1"],
    ]) {
      let code = 0;
      try {
        execFileSync(
          process.execPath,
          [
            scriptPath,
            "--bundle",
            bundlePath,
            "--snapshot",
            snapPath,
            "--product-project",
            "proj-prod",
            "--non-product-project",
            "proj-meta",
            "--as-of",
            "2026-12-19T18:00:00Z",
            ...badFlags,
          ],
          { encoding: "utf8", stdio: "pipe" },
        );
      } catch (err) {
        code = err.status;
      }
      assert.notEqual(code, 0, `Expected non-zero exit for ${badFlags.join(" ")}`);
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }

  const snap = makeSnapshot({
    capturedAt: "2026-12-19T18:00:00Z",
    issues: [{ id: "i1", identifier: "P-1", project_id: "proj-prod" }],
    runs: [{ id: "r1", issue_id: "i1", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:01:00Z" }],
  });
  const nanRatio = evaluateG4WorkMix(snap, { asOf: "2026-12-19T18:00:00Z", productProjectIds: ["proj-prod"], minProductRatio: Number.NaN });
  assert.equal(nanRatio.verdict, "HOLD");
  assert.ok(nanRatio.reasons.includes("g4_invalid_config"));

  const overRatio = evaluateG4WorkMix(snap, { asOf: "2026-12-19T18:00:00Z", productProjectIds: ["proj-prod"], minProductRatio: 1.2 });
  assert.equal(overRatio.verdict, "HOLD");
  assert.ok(overRatio.reasons.includes("g4_invalid_config"));

  const badBudget = checkDocBudgets([makeDocEntry("readme", "ok")], { maxTokens: Number.NaN });
  assert.ok(badBudget.violations.some((v) => v.code === "invalid_config"));

  const badFreeze = checkWeeklyFreeze([makeDocEntry("readme", "ok")], { asOf: "2026-12-19T18:00:00Z", windowDays: 0 });
  assert.ok(badFreeze.violations.some((v) => v.code === "invalid_config"));
});

test("supplied null or malformed G4 snapshot fails closed instead of skipping G4", () => {
  const dir = mkdtempSync(join(tmpdir(), "rule-docs-null-snap-"));
  try {
    const bundlePath = join(dir, "bundle.json");
    const nullSnapPath = join(dir, "null-snap.json");
    const falseSnapPath = join(dir, "false-snap.json");
    writeFileSync(
      bundlePath,
      JSON.stringify({
        fetched_at: "2026-12-19T18:00:00Z",
        docs: [makeDocEntry("readme", "Short clean line.")],
      }),
    );
    writeFileSync(nullSnapPath, "null\n");
    writeFileSync(falseSnapPath, "false\n");

    for (const sp of [nullSnapPath, falseSnapPath]) {
      let code = 0;
      let stdout = "";
      try {
        stdout = execFileSync(
          process.execPath,
          [scriptPath, "--bundle", bundlePath, "--snapshot", sp, "--as-of", "2026-12-19T18:00:00Z", "--json"],
          { encoding: "utf8" },
        );
      } catch (err) {
        code = err.status;
        stdout = err.stdout;
      }
      assert.equal(code, 2);
      const parsed = JSON.parse(stdout);
      assert.equal(parsed.g4.verdict, "HOLD");
      assert.ok(parsed.g4.reasons.includes("g4_invalid_snapshot"));
    }

    // Blank --snapshot "" or whitespace must exit non-zero (never skip G4)
    for (const blankSnap of ["", "   "]) {
      let blankCode = 0;
      try {
        execFileSync(
          process.execPath,
          [
            scriptPath,
            "--bundle",
            bundlePath,
            "--snapshot",
            blankSnap,
            "--product-project",
            "proj-prod",
            "--non-product-project",
            "proj-meta",
            "--as-of",
            "2026-12-19T18:00:00Z",
            "--json",
          ],
          { encoding: "utf8", stdio: "pipe" },
        );
      } catch (err) {
        blankCode = err.status;
      }
      assert.notEqual(blankCode, 0, `Expected non-zero exit for --snapshot ${JSON.stringify(blankSnap)}`);
    }

    // Omitting --snapshot still runs intentional docs-only pass
    const docsOnly = JSON.parse(
      execFileSync(
        process.execPath,
        [scriptPath, "--bundle", bundlePath, "--as-of", "2026-12-19T18:00:00Z", "--json"],
        { encoding: "utf8" },
      ),
    );
    assert.equal(docsOnly.exitCode, 0);
    assert.equal(docsOnly.g4, null);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }

  const baseBundle = { fetched_at: "2026-12-19T18:00:00Z", docs: [makeDocEntry("readme", "Short clean line.")] };
  const apiNull = evaluateGuard(baseBundle, { asOf: "2026-12-19T18:00:00Z", snapshot: null });
  assert.equal(apiNull.exitCode, 2);
  assert.equal(apiNull.g4.verdict, "HOLD");
  assert.ok(apiNull.g4.reasons.includes("g4_invalid_snapshot"));

  const bundleNull = evaluateGuard({ ...baseBundle, g4_snapshot: null }, { asOf: "2026-12-19T18:00:00Z" });
  assert.equal(bundleNull.exitCode, 2);
  assert.equal(bundleNull.g4.verdict, "HOLD");
});

test("G4 holds on missing-start run ending at or after captured_at and on future-dated snapshots", () => {
  const issues = [
    { id: "iss-prod", identifier: "P-1", project_id: "proj-prod" },
    { id: "iss-meta", identifier: "M-1", project_id: "proj-meta" },
  ];

  // Missing started_at with completed_at === captured_at (endMs) must HOLD
  const snapAtEnd = makeSnapshot({
    capturedAt: "2026-12-19T18:00:00Z",
    issues,
    runs: [
      { id: "r1", issue_id: "iss-prod", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:01:00Z" },
      { id: "r2", issue_id: "iss-meta", status: "completed", started_at: null, completed_at: "2026-12-19T18:00:00Z" },
    ],
  });
  const resAtEnd = evaluateG4WorkMix(snapAtEnd, {
    asOf: "2026-12-19T18:00:00Z",
    productProjectIds: ["proj-prod"],
    nonProductProjectIds: ["proj-meta"],
  });
  assert.equal(resAtEnd.verdict, "HOLD");
  assert.equal(resAtEnd.unmeasuredRuns, 1);
  assert.ok(resAtEnd.reasons.includes("g4_unmeasured_runs"));

  // Missing started_at with completed_at > endMs (unknown overlap) must HOLD
  const snapAfterEnd = makeSnapshot({
    capturedAt: "2026-12-19T18:00:00Z",
    issues,
    runs: [
      { id: "r1", issue_id: "iss-prod", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:01:00Z" },
      { id: "r2", issue_id: "iss-meta", status: "completed", started_at: null, completed_at: "2026-12-19T18:05:00Z" },
    ],
  });
  const resAfterEnd = evaluateG4WorkMix(snapAfterEnd, {
    asOf: "2026-12-19T18:00:00Z",
    productProjectIds: ["proj-prod"],
    nonProductProjectIds: ["proj-meta"],
  });
  assert.equal(resAfterEnd.verdict, "HOLD");
  assert.equal(resAfterEnd.unmeasuredRuns, 1);
  assert.ok(resAfterEnd.reasons.includes("g4_unmeasured_runs"));

  // Missing started_at with completed_at <= startMs is provably outside window -> PASS
  const snapBeforeStart = makeSnapshot({
    capturedAt: "2026-12-19T18:00:00Z",
    issues,
    runs: [
      { id: "r1", issue_id: "iss-prod", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:01:00Z" },
      { id: "r2", issue_id: "iss-meta", status: "completed", started_at: null, completed_at: "2026-12-12T18:00:00Z" },
    ],
  });
  const resBeforeStart = evaluateG4WorkMix(snapBeforeStart, {
    asOf: "2026-12-19T18:00:00Z",
    productProjectIds: ["proj-prod"],
    nonProductProjectIds: ["proj-meta"],
  });
  assert.equal(resBeforeStart.verdict, "PASS");
  assert.equal(resBeforeStart.unmeasuredRuns, 0);

  // Inverted/contradictory run starting 1 min after capture and ending at capture must HOLD
  const snapInverted = makeSnapshot({
    capturedAt: "2026-12-19T18:00:00Z",
    issues,
    runs: [
      { id: "r1", issue_id: "iss-prod", status: "completed", started_at: "2026-12-19T17:00:00Z", completed_at: "2026-12-19T17:01:00Z" },
      { id: "r2", issue_id: "iss-meta", status: "completed", started_at: "2026-12-19T18:01:00Z", completed_at: "2026-12-19T18:00:00Z" },
    ],
  });
  const resInverted = evaluateG4WorkMix(snapInverted, {
    asOf: "2026-12-19T18:00:00Z",
    productProjectIds: ["proj-prod"],
    nonProductProjectIds: ["proj-meta"],
  });
  assert.equal(resInverted.verdict, "HOLD");
  assert.equal(resInverted.unmeasuredRuns, 1);
  assert.ok(resInverted.reasons.includes("g4_unmeasured_runs"));

  // Snapshot dated a day AFTER asOf must HOLD
  const snapFuture = makeSnapshot({
    capturedAt: "2026-12-20T18:00:00Z",
    issues,
    runs: [{ id: "r1", issue_id: "iss-prod", status: "completed", started_at: "2026-12-20T17:00:00Z", completed_at: "2026-12-20T17:01:00Z" }],
  });
  const resFuture = evaluateG4WorkMix(snapFuture, {
    asOf: "2026-12-19T18:00:00Z",
    productProjectIds: ["proj-prod"],
  });
  assert.equal(resFuture.verdict, "HOLD");
  assert.ok(resFuture.reasons.includes("g4_future_snapshot"));
});
