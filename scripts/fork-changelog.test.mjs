import assert from "node:assert/strict";
import test from "node:test";

// Fork changelog line contract and generator rules. The module is imported inside each
// test so a missing or partial implementation fails per behaviour.
const load = () => import("./fork-changelog.mjs");

const sha = (n) => String(n).padStart(40, "0");
function pr(n, over = {}) {
  return {
    number: n,
    title: `fix(x): change ${n}`,
    body: `Changelog: Change ${n} now works.`,
    headRef: `agent/test/${n}`,
    mergeSha: sha(n),
    mergedAt: "2026-12-23T08:00:00Z",
    ...over,
  };
}
const run = async (prs, firstParent, options) => {
  const { generateEntries } = await load();
  return generateEntries({ prs, firstParent: firstParent ?? prs.map((p) => p.mergeSha) }, options);
};
const reasonOf = (result, n) => result.hidden.find((h) => h.number === n)?.reason;

// --- line grammar -----------------------------------------------------------

test("parses the first Changelog line and keeps the sentence", async () => {
  const { parseChangelogLine } = await load();
  const got = parseChangelogLine("intro\n\nChangelog: Issue lists now open instantly.\nmore");
  assert.equal(got.status, "text");
  assert.equal(got.text, "Issue lists now open instantly.");
  assert.equal(got.override, null);
  assert.equal(parseChangelogLine("Changelog:No space is fine.").text, "No space is fine.");
});

test("the section override is read from Changelog(feat|fix|perf)", async () => {
  const { parseChangelogLine } = await load();
  for (const kind of ["feat", "fix", "perf"]) {
    assert.equal(parseChangelogLine(`Changelog(${kind}): Something.`).override, kind);
  }
  assert.equal(parseChangelogLine("Changelog(docs): Something.").status, "missing");
  assert.equal(parseChangelogLine("changelog: lower case is not a line").status, "missing");
  assert.equal(parseChangelogLine("  Changelog: indented is not at line start").status, "missing");
});

test("CRLF and lone CR bodies parse like LF bodies", async () => {
  const { parseChangelogLine } = await load();
  assert.equal(parseChangelogLine("a\r\nChangelog: Works.\r\nb").text, "Works.");
  assert.equal(parseChangelogLine("a\rChangelog: Works.\rb").text, "Works.");
});

test("the first match wins and extra matches warn", async () => {
  const { parseChangelogLine } = await load();
  const got = parseChangelogLine("Changelog: First.\nChangelog: Second.");
  assert.equal(got.text, "First.");
  assert.ok(got.warnings.some((w) => /more than one|multiple/i.test(w)), got.warnings.join("|"));
});

test("lines inside HTML comments (closed or unclosed) and code fences are ignored", async () => {
  const { parseChangelogLine } = await load();
  assert.equal(parseChangelogLine("<!--\nChangelog: Hidden.\n-->").status, "missing");
  assert.equal(parseChangelogLine("<!-- open\nChangelog: Hidden.").status, "missing");
  assert.equal(parseChangelogLine("```\nChangelog: Hidden.\n```").status, "missing");
  assert.equal(parseChangelogLine("~~~md\nChangelog: Hidden.\n~~~").status, "missing");
  assert.equal(parseChangelogLine("<!-- c -->\nChangelog: Shown.").text, "Shown.");
});

test("blank values and <placeholders> count as missing, none is explicit", async () => {
  const { parseChangelogLine } = await load();
  assert.equal(parseChangelogLine("Changelog:").status, "missing");
  assert.equal(parseChangelogLine("Changelog:   ").status, "missing");
  const placeholder = parseChangelogLine("Changelog: <one user-facing sentence, or none>");
  assert.equal(placeholder.status, "missing");
  assert.ok(placeholder.warnings.some((w) => /placeholder/i.test(w)), placeholder.warnings.join("|"));
  assert.equal(parseChangelogLine("Changelog: <anything>").status, "missing");
  assert.equal(parseChangelogLine("Changelog: none").status, "none");
  assert.equal(parseChangelogLine("Changelog: None").status, "none");
  assert.equal(parseChangelogLine(null).status, "missing");
  assert.equal(parseChangelogLine(undefined).status, "missing");
});

test("text over 140 code points is kept whole and flagged, never cut", async () => {
  const { parseChangelogLine } = await load();
  const family = "\u{1F468}\u200D\u{1F469}\u200D\u{1F467}"; // one grapheme, 5 code points
  const long = parseChangelogLine(`Changelog: ${"a".repeat(138)}${family}`);
  assert.equal(long.status, "text");
  assert.equal(long.text, `${"a".repeat(138)}${family}`, "the sentence is complete");
  assert.equal(long.overLimit, true);
  assert.ok(long.warnings.some((w) => /over 140/.test(w)), long.warnings.join("|"));

  const exact = parseChangelogLine(`Changelog: ${"b".repeat(140)}`);
  assert.equal(exact.text.length, 140);
  assert.notEqual(exact.overLimit, true);
  assert.equal(parseChangelogLine(`Changelog: ${"\u{1F600}".repeat(150)}`).overLimit, true);

});

test("a merged PR whose line is over the limit still publishes its complete sentence", async () => {
  const text = "Agents can now keep named presets and switch them with a command or in a chat, and the list shows which preset each agent uses today, so nobody has to open each agent to check.";
  assert.ok([...text].length > 140);
  const result = await run([pr(731, { body: `Changelog: ${text}` })]);
  assert.equal(result.entries.length, 1);
  assert.equal(result.entries[0].text, text);
  assert.equal(result.counts.byReason["too-long"], undefined);
});

// --- sanitizing ------------------------------------------------------------

test("control, bidi and zero-width characters are stripped with a warning", async () => {
  const { parseChangelogLine } = await load();
  const dirty = "Fixed\u202E evil\u2066 text\u200B here\u0007\uFEFF\u2060.";
  const got = parseChangelogLine(`Changelog: ${dirty}`);
  assert.equal(got.status, "text");
  assert.equal(got.text, "Fixed evil text here.");
  assert.ok(got.warnings.some((w) => /strip/i.test(w)), got.warnings.join("|"));
  assert.doesNotMatch(got.text, /[\u0000-\u001f\u007f-\u009f\u200b-\u200f\u202a-\u202e\u2060\u2066-\u2069\ufeff]/);
});

test("a zero-width joiner stays inside an emoji sequence and is not reported as stripped", async () => {
  const { parseChangelogLine } = await load();
  const family = "\u{1F468}\u200D\u{1F469}\u200D\u{1F467}";
  const got = parseChangelogLine(`Changelog: Families ${family} are supported.`);
  assert.equal(got.text, `Families ${family} are supported.`);
  assert.ok(!got.warnings.some((w) => /strip/i.test(w)), got.warnings.join("|"));
});

test("token-shaped sentences are hidden as parse-error, even with zero-width evasion", async () => {
  const { parseChangelogLine } = await load();
  const jwt = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dBjftJeZ4CVPmB92K27uhbUJU1p1r";
  for (const secret of [
    "ghp_" + "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8",
    "github_pat_" + "11ABCDEFG0abcdefghijkl_mnopqrstuvwx",
    "sk-" + "proj1234567890abcdefghijkl",
    "AKIA" + "IOSFODNN7EXAMPLE",
    jwt,
  ]) {
    assert.equal(parseChangelogLine(`Changelog: Rotated ${secret} today.`).status, "parse-error", secret);
  }
  for (const joiner of ["\u200B", "\u200D", "\u2060"]) {
    const split = `ghp_a1B2c3D4${joiner}e5F6g7H8i9J0k1L2m3N4o5P6`;
    assert.equal(parseChangelogLine(`Changelog: Rotated ${split} today.`).status, "parse-error");
  }
  assert.equal(parseChangelogLine("Changelog: Task-based risk-free flows are faster.").status, "text");
});

// --- sections --------------------------------------------------------------

test("section follows the title type, the override wins, other types go to Improvements", async () => {
  const { sectionFor } = await load();
  assert.equal(sectionFor("feat(x): y", null), "New Features");
  assert.equal(sectionFor("fix: y", null), "Bug Fixes");
  assert.equal(sectionFor("perf(x)!: y", null), "Improvements");
  assert.equal(sectionFor("refactor(x): y", null), "Improvements");
  assert.equal(sectionFor("no type here", null), "Improvements");
  assert.equal(sectionFor("feat(x): y", "fix"), "Bug Fixes");
  assert.equal(sectionFor("fix(x): y", "perf"), "Improvements");
  assert.equal(sectionFor("docs: y", "feat"), "New Features");
});

// --- single PR evaluation --------------------------------------------------

test("evaluatePr gives an entry or a hide reason, never a throw", async () => {
  const { evaluatePr } = await load();
  const entry = evaluatePr(pr(1, { title: "feat(a): b", body: "Changelog: It works." }));
  assert.deepEqual([entry.kind, entry.section, entry.text], ["entry", "New Features", "It works."]);

  const cases = [
    [{ body: "" }, "missing"],
    [{ body: "Changelog: none" }, "none"],
    [{ body: "Changelog: leaked ghp_" + "a".repeat(30) }, "parse-error"],
    [{ headRef: "upstream-sync/2026-10-13", body: "Changelog: Shown." }, "upstream-sync"],
    [{ title: 'Revert "feat(a): b (#9)"', body: "Changelog: Shown." }, "reverted"],
    [{ body: "Reverts cheese-work/re-multica#9\n\nChangelog: Shown." }, "reverted"],
  ];
  for (const [over, reason] of cases) {
    const got = evaluatePr(pr(2, over));
    assert.deepEqual([got.kind, got.reason], ["hidden", reason], JSON.stringify(over));
  }
  assert.equal(evaluatePr(pr(3, { body: null })).reason, "missing");
});

// --- generator --------------------------------------------------------------

test("an entry carries id, ISO merge time, ICT date, section and text", async () => {
  const result = await run([pr(7, { title: "feat(a): b", mergedAt: "2026-12-23T08:00:00Z" })]);
  assert.deepEqual(result.entries, [
    {
      id: "fork-pr-7",
      number: 7,
      mergedAt: "2026-12-23T08:00:00.000Z",
      date: "2026-12-23",
      section: "New Features",
      text: "Change 7 now works.",
    },
  ]);
  assert.deepEqual(result.hidden, []);
});

test("the ICT day rolls over at 17:00 UTC, including at month and year end", async () => {
  const result = await run([
    pr(1, { mergedAt: "2027-01-31T23:30:00Z" }),
    pr(2, { mergedAt: "2027-01-31T16:59:59Z" }),
    pr(3, { mergedAt: "2026-12-31T17:00:00Z" }),
  ]);
  const date = (n) => result.entries.find((e) => e.number === n).date;
  assert.equal(date(1), "2027-02-01");
  assert.equal(date(2), "2027-01-31");
  assert.equal(date(3), "2027-01-01");
});

test("entries sort newest first, ties by PR number descending", async () => {
  const result = await run([
    pr(1, { mergedAt: "2026-12-22T01:00:00Z" }),
    pr(2, { mergedAt: "2026-12-24T01:00:00Z" }),
    pr(4, { mergedAt: "2026-12-23T01:00:00Z" }),
    pr(3, { mergedAt: "2026-12-23T01:00:00Z" }),
  ]);
  assert.deepEqual(result.entries.map((e) => e.number), [2, 4, 3, 1]);
});

test("the start date is 2026-12-21 00:00 ICT and can be overridden by option or env", async () => {
  const { optionsFromEnv } = await load();
  const before = pr(1, { mergedAt: "2026-12-20T16:59:59Z" });
  const at = pr(2, { mergedAt: "2026-12-20T17:00:00Z" });
  const result = await run([before, at]);
  assert.deepEqual(result.entries.map((e) => e.number), [2]);
  assert.equal(reasonOf(result, 1), "before-start-date");

  const later = await run([before, at], undefined, { startDate: "2026-12-22" });
  assert.deepEqual(later.entries, []);
  assert.deepEqual(later.hidden.map((h) => h.reason).sort(), ["before-start-date", "before-start-date"]);

  const fromEnv = optionsFromEnv({ FORK_CHANGELOG_START: "2026-10-12", FORK_CHANGELOG_SYNC_PREFIX: "sync/" });
  assert.deepEqual(fromEnv, { startDate: "2026-10-12", syncPrefix: "sync/" });
  assert.deepEqual(optionsFromEnv({}), {});
});

test("upstream-sync heads are hidden; the prefix is overridable", async () => {
  const sync = pr(1, { headRef: "upstream-sync/2026-10-13" });
  const other = pr(2, { headRef: "sync/2026-10-13" });
  const result = await run([sync, other]);
  assert.equal(reasonOf(result, 1), "upstream-sync");
  assert.deepEqual(result.entries.map((e) => e.number), [2]);
  const custom = await run([sync, other], undefined, { syncPrefix: "sync/" });
  assert.equal(reasonOf(custom, 2), "upstream-sync");
  assert.deepEqual(custom.entries.map((e) => e.number), [1]);
});

test("only PRs whose merge commit is on the first-parent list are considered", async () => {
  const onMain = pr(1);
  const later = pr(2);
  const result = await run([onMain, later], [onMain.mergeSha]);
  assert.deepEqual(result.entries.map((e) => e.number), [1]);
  assert.deepEqual(result.hidden, [], "a PR merged after the qualified SHA is not counted at all");
  const objects = await run([onMain, later], [{ sha: later.mergeSha, message: "Merge (#2)" }]);
  assert.deepEqual(objects.entries.map((e) => e.number), [2]);
});

test("hide reasons: none, missing and parse-error", async () => {
  const result = await run([
    pr(1, { body: "Changelog: none" }),
    pr(2, { body: "no line" }),
    pr(3, { body: "Changelog: key ghp_" + "a".repeat(30) }),
    pr(4),
  ]);
  assert.equal(reasonOf(result, 1), "none");
  assert.equal(reasonOf(result, 2), "missing");
  assert.equal(reasonOf(result, 3), "parse-error");
  assert.deepEqual(result.entries.map((e) => e.number), [4]);
  assert.deepEqual(result.counts, { shown: 1, hidden: 3, byReason: { none: 1, missing: 1, "parse-error": 1 } });
});

test("a body-declared revert hides the original and the revert PR itself", async () => {
  const result = await run([
    pr(10),
    pr(11, { title: "revert(x): undo 10", body: "Reverts cheese-work/re-multica#10\n\nChangelog: Undone." }),
    pr(12),
  ]);
  assert.equal(reasonOf(result, 10), "reverted");
  assert.equal(reasonOf(result, 11), "reverted");
  assert.deepEqual(result.entries.map((e) => e.number), [12]);
});

test('a title-declared revert (Revert "…") hides the original by number or by title', async () => {
  const byNumber = await run([pr(10), pr(11, { title: 'Revert "fix(x): change 10 (#10)"' })]);
  assert.equal(reasonOf(byNumber, 10), "reverted");
  const byTitle = await run([pr(10), pr(11, { title: 'Revert "fix(x): change 10"' })]);
  assert.equal(reasonOf(byTitle, 10), "reverted");
  assert.equal(reasonOf(byTitle, 11), "reverted");
});

test("a first-parent commit saying 'This reverts commit <merge sha>' hides that PR", async () => {
  const result = await run(
    [pr(10), pr(12)],
    [
      { sha: pr(10).mergeSha, message: "fix(x): change 10 (#10)" },
      { sha: pr(12).mergeSha, message: "fix(x): change 12 (#12)" },
      { sha: sha(99), message: `Revert "change 10"\n\nThis reverts commit ${pr(10).mergeSha}.` },
    ],
  );
  assert.equal(reasonOf(result, 10), "reverted");
  assert.deepEqual(result.entries.map((e) => e.number), [12]);
});

test("a revert of a revert shows the original again; the revert PRs stay hidden", async () => {
  const result = await run([
    pr(10),
    pr(11, { title: 'Revert "fix(x): change 10 (#10)"', body: "Reverts cheese-work/re-multica#10" }),
    pr(12, { title: 'Revert "Revert "fix(x): change 10 (#10)""', body: "Reverts cheese-work/re-multica#11" }),
  ]);
  assert.deepEqual(result.entries.map((e) => e.number), [10]);
  assert.equal(reasonOf(result, 11), "reverted");
  assert.equal(reasonOf(result, 12), "reverted");
});

test("a commit-level revert of a revert PR restores the original", async () => {
  const result = await run(
    [pr(10), pr(11, { title: 'Revert "fix(x): change 10 (#10)"', body: "Reverts cheese-work/re-multica#10" })],
    [
      { sha: pr(10).mergeSha, message: "change 10" },
      { sha: pr(11).mergeSha, message: "revert 10" },
      { sha: sha(98), message: `This reverts commit ${pr(11).mergeSha}.` },
    ],
  );
  assert.deepEqual(result.entries.map((e) => e.number), [10]);
});

test("revert cycles and unknown targets do not throw", async () => {
  const result = await run([
    pr(10, { body: "Reverts cheese-work/re-multica#11" }),
    pr(11, { body: "Reverts cheese-work/re-multica#10" }),
    pr(12, { body: "Reverts cheese-work/re-multica#9999\nChangelog: Odd." }),
  ]);
  assert.equal(result.entries.length + result.hidden.length, 3);
});

test("warnings are collected per PR", async () => {
  const result = await run([pr(1, { body: `Changelog: ${"x".repeat(200)}` })]);
  assert.equal(result.warnings.length, 1);
  assert.equal(result.warnings[0].number, 1);
  assert.match(result.warnings[0].message, /over 140/);
});

test("serializeEntries is stable JSON with a trailing newline", async () => {
  const { serializeEntries } = await load();
  const result = await run([pr(1)]);
  const text = serializeEntries(result);
  assert.ok(text.endsWith("\n"));
  assert.deepEqual(JSON.parse(text), { entries: result.entries });
  assert.equal(serializeEntries(result), text);
});

// --- golden: real PR bodies merged since 11 Oct 2026 -------------------------


// --- review cases F1-F4 ------------------------------------------------------

test("F1: a sentence that names an issue id is hidden as parse-error, not published", async () => {
  const { parseChangelogLine, evaluatePr } = await load();
  for (const text of ["CHE-123 add Y", "Fixed login (CHE-1634) for good.", "see che-12 for details"]) {
    const got = parseChangelogLine(`Changelog: ${text}`);
    assert.equal(got.status, "parse-error", text);
    assert.ok(got.warnings.some((w) => /issue id/i.test(w)), got.warnings.join("|"));
  }
  assert.equal(evaluatePr(pr(1, { body: "Changelog: CHE-9 add Y" })).reason, "parse-error");
  assert.equal(parseChangelogLine("Changelog: Fixed RC-232 today.").status, "parse-error");
  assert.equal(parseChangelogLine("Changelog: The CHEESE-free flow is faster.").status, "text");
});

test("F1: a zero-width joiner outside an emoji sequence is stripped", async () => {
  const { parseChangelogLine } = await load();
  const got = parseChangelogLine("Changelog: Ordinary\u200D text\u200D here.");
  assert.equal(got.text, "Ordinary text here.");
  assert.ok(got.warnings.some((w) => /strip/i.test(w)), got.warnings.join("|"));
  const edge = parseChangelogLine("Changelog: \u200DLeading and \u{1F468}\u200D trailing joiner.");
  assert.doesNotMatch(edge.text, /\u200d/);
});

test("F2: a <placeholder> anywhere in the sentence counts as missing", async () => {
  const { parseChangelogLine } = await load();
  const got = parseChangelogLine("Changelog: Fixed the <page name> layout.");
  assert.equal(got.status, "missing");
  assert.ok(got.warnings.some((w) => /placeholder/i.test(w)), got.warnings.join("|"));
  assert.equal(parseChangelogLine("Changelog: Fixed <this> and more").status, "missing");
  assert.equal(parseChangelogLine("Changelog: Two is less than three, 2 < 3 and 4 > 3.").status, "text");
});

test("F3: nested or mixed fence delimiters do not close a fence early", async () => {
  const { parseChangelogLine } = await load();
  const nestedMixed = "````md\n~~~\nChangelog: Inside.\n~~~\n````";
  assert.equal(parseChangelogLine(nestedMixed).status, "missing");
  const nestedShort = "````md\n```\nChangelog: Inside.\n```\n````";
  assert.equal(parseChangelogLine(nestedShort).status, "missing");
  const tildeInBackticks = "```\n~~~\nChangelog: Inside.\n```";
  assert.equal(parseChangelogLine(tildeInBackticks).status, "missing");
  const closedThenLive = "```\nChangelog: Inside.\n```\nChangelog: Outside.";
  assert.equal(parseChangelogLine(closedThenLive).text, "Outside.");
  const longer = "```\nx\n`````\nChangelog: Outside.";
  assert.equal(parseChangelogLine(longer).text, "Outside.");
});

test("F4: the PR whose merge commit says 'This reverts commit' is hidden as well", async () => {
  const result = await run(
    [pr(10), pr(11, { body: "Changelog: Undone." }), pr(12)],
    [
      { sha: pr(10).mergeSha, message: "change 10" },
      { sha: pr(11).mergeSha, message: `Undo 10\n\nThis reverts commit ${pr(10).mergeSha}.` },
      { sha: pr(12).mergeSha, message: "change 12" },
    ],
  );
  assert.equal(reasonOf(result, 10), "reverted");
  assert.equal(reasonOf(result, 11), "reverted");
  assert.deepEqual(result.entries.map((e) => e.number), [12]);
});

test("F4: a commit-level revert of a revert PR still shows the original and keeps the revert PR hidden", async () => {
  const result = await run(
    [pr(10), pr(11, { body: "Changelog: Undone." })],
    [
      { sha: pr(10).mergeSha, message: "change 10" },
      { sha: pr(11).mergeSha, message: `Undo 10\n\nThis reverts commit ${pr(10).mergeSha}.` },
      { sha: sha(98), message: `This reverts commit ${pr(11).mergeSha}.` },
    ],
  );
  assert.deepEqual(result.entries.map((e) => e.number), [10]);
  assert.equal(reasonOf(result, 11), "reverted");
});

// --- review cases: F1 Unicode -------------------------------------------------

test("F1: a joiner needs an emoji base before it; a bare selector or modifier is not one", async () => {
  const { parseChangelogLine } = await load();
  for (const lead of ["A\ufe0f", "\u{1F3FB}", "\ufe0f", "A"]) {
    const got = parseChangelogLine(`Changelog: Odd ${lead}\u200d\u{1F600} sequence.`);
    assert.doesNotMatch(got.text, /\u200d/, JSON.stringify(lead));
    assert.ok(got.warnings.some((w) => /strip/i.test(w)), JSON.stringify(lead));
  }
  const family = "\u{1F468}\u200d\u{1F469}\u200d\u{1F467}";
  const modified = "\u{1F469}\u{1F3FD}\u200d\u{1F4BB}";
  const heart = "\u2764\ufe0f\u200d\u{1F525}";
  for (const emoji of [family, modified, heart]) {
    assert.equal(parseChangelogLine(`Changelog: Keeps ${emoji} intact.`).text, `Keeps ${emoji} intact.`);
  }
});

test("F1: token detection ignores variation selectors, format and combining characters", async () => {
  const { parseChangelogLine } = await load();
  const token = "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6";
  for (const mark of ["\ufe0f", "\u00ad", "\u034f", "\u0301", "\u{E0020}"]) {
    const split = `gh${mark}p_${token}`;
    assert.equal(parseChangelogLine(`Changelog: Rotated ${split} today.`).status, "parse-error", JSON.stringify(mark));
    const late = `ghp_${token.slice(0, 8)}${mark}${token.slice(8)}`;
    assert.equal(parseChangelogLine(`Changelog: Rotated ${late} today.`).status, "parse-error", JSON.stringify(mark));
  }
});

// --- review cases F1a-F1c: invisible characters ------------------------------

// Every default-ignorable, format, control and line/paragraph separator code point,
// plus samples of unassigned and private-use ones, found by property instead of a list.
function invisibleCodePoints() {
  const property = /[\p{Default_Ignorable_Code_Point}\p{Cf}\p{Cc}\p{Zl}\p{Zp}]/u;
  const found = [];
  for (let cp = 0; cp <= 0x10ffff; cp += 1) {
    if (cp >= 0xd800 && cp <= 0xdfff) continue;
    if (cp >= 0x09 && cp <= 0x0d) continue; // ordinary whitespace, collapsed not stripped
    if (property.test(String.fromCodePoint(cp))) found.push(cp);
  }
  return [...found, 0x2065, 0x0378, 0xfff0, 0xe0fff, 0xe000, 0xf8ff, 0xf0000];
}
const hex = (cp) => `U+${cp.toString(16).toUpperCase()}`;

test("F1a: no invisible character hides a credential, in any position", async () => {
  const { parseChangelogLine } = await load();
  const token = "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6";
  const forms = (c) => [
    `gh${c}p_${token}`,
    `ghp_${token.slice(0, 8)}${c}${token.slice(8)}`,
    `github${c}_pat_${token}`,
    `s${c}k-proj1234567890abcdefghijkl`,
    `AK${c}IAIOSFODNN7EXAMPLE`,
    `eyJhbGciOiJIUzI1NiJ9${c}.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dBjftJeZ4CVPmB92K27uhbUJU1p1r`,
  ];
  const bad = [];
  for (const cp of invisibleCodePoints()) {
    for (const form of forms(String.fromCodePoint(cp))) {
      if (parseChangelogLine(`Changelog: Rotated ${form} today.`).status !== "parse-error") bad.push(hex(cp));
    }
  }
  assert.deepEqual([...new Set(bad)], []);
});

test("F1b: no invisible character hides an issue id", async () => {
  const { parseChangelogLine } = await load();
  const bad = [];
  for (const cp of invisibleCodePoints()) {
    const c = String.fromCodePoint(cp);
    for (const id of [`C${c}HE-123`, `CHE${c}-123`, `CHE-1${c}23`]) {
      if (parseChangelogLine(`Changelog: Fixed ${id} today.`).status !== "parse-error") bad.push(hex(cp));
    }
  }
  assert.deepEqual([...new Set(bad)], []);
  assert.equal(parseChangelogLine("Changelog: Fixed \uff23\uff28\uff25-\uff11\uff12\uff13 today.").status, "parse-error");
});

test("F1c: no invisible character survives in published text, and it warns", async () => {
  const { parseChangelogLine } = await load();
  const bad = [];
  for (const cp of invisibleCodePoints()) {
    const got = parseChangelogLine(`Changelog: Plain${String.fromCodePoint(cp)} words stay.`);
    const clean = got.status === "text" && got.text === "Plain words stay.";
    const warned = got.warnings.some((w) => /strip/i.test(w));
    if (!clean || !warned) bad.push(hex(cp));
  }
  assert.deepEqual([...new Set(bad)], []);
});

test("F1c: valid emoji and accents survive the stripping", async () => {
  const { parseChangelogLine } = await load();
  const samples = [
    "\u{1F468}\u200d\u{1F469}\u200d\u{1F467}",
    "\u{1F469}\u{1F3FD}\u200d\u{1F4BB}",
    "\u2764\ufe0f\u200d\u{1F525}",
    "\u{1F44D}\u{1F3FB}",
    "caf\u00e9 e\u0301",
  ];
  for (const sample of samples) {
    const got = parseChangelogLine(`Changelog: Keeps ${sample} intact.`);
    assert.equal(got.text, `Keeps ${sample} intact.`);
    assert.ok(!got.warnings.some((w) => /strip/i.test(w)), JSON.stringify(sample));
  }
});

// --- review cases F1d and F5: composed marks, flags and keycaps ----------------

test("F1d: combining marks that compose into accented letters cannot hide a credential or id", async () => {
  const { parseChangelogLine } = await load();
  const token = "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6";
  const marks = ["\u0300", "\u0301", "\u0302", "\u0308", "\u030c", "\u0327"];
  const families = [
    (m) => `g${m}hp_${token}`,
    (m) => `ghp_${token.slice(0, 8)}${token.slice(8, 9)}${m}${token.slice(9)}`,
    (m) => `github_pat_${token.slice(0, 4)}${m}${token.slice(4)}`,
    (m) => `s${m}k-proj1234567890abcdefghijkl`,
    (m) => `A${m}KIAIOSFODNN7EXAMPLE`,
    (m) => `eyJ${m}hbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dBjftJeZ4CVPmB92K27uhbUJU1p1r`,
    (m) => `C${m}HE-123`,
    (m) => `CHE-1${m}23`,
    (m) => `c${m}he-123`,
  ];
  const bad = [];
  for (const [index, family] of families.entries()) {
    for (const mark of marks) {
      const got = parseChangelogLine(`Changelog: Rotated ${family(mark)} today.`);
      if (got.status !== "parse-error") bad.push(`${index}:${mark.codePointAt(0).toString(16)}`);
    }
  }
  assert.deepEqual(bad, []);
  assert.equal(parseChangelogLine("Changelog: Caf\u00e9 menus and na\u00efve users keep accents.").text, "Caf\u00e9 menus and na\u00efve users keep accents.");
});

test("F5: recognized tag flags and fully qualified keycaps survive unchanged", async () => {
  const { parseChangelogLine } = await load();
  const tag = (word) => [...word].map((ch) => String.fromCodePoint(0xe0000 + ch.codePointAt(0))).join("") + "\u{e007f}";
  const flags = ["gbeng", "gbsct", "gbwls"].map((code) => `\u{1f3f4}${tag(code)}`);
  const keycaps = ["1", "#", "*"].map((ch) => `${ch}\ufe0f\u20e3`);
  for (const sample of [...flags, ...keycaps]) {
    const got = parseChangelogLine(`Changelog: Shows ${sample} correctly.`);
    assert.equal(got.text, `Shows ${sample} correctly.`, JSON.stringify(sample));
    assert.ok(!got.warnings.some((w) => /strip/i.test(w)), JSON.stringify(sample));
  }
});

test("F5: tag characters outside a recognized flag are still stripped", async () => {
  const { parseChangelogLine } = await load();
  const smuggled = [..."hidden"].map((ch) => String.fromCodePoint(0xe0000 + ch.codePointAt(0))).join("");
  for (const text of [`Plain ${smuggled} text.`, `Flag \u{1f3f4}${smuggled}\u{e007f} text.`]) {
    const got = parseChangelogLine(`Changelog: ${text}`);
    assert.doesNotMatch(got.text, /[\u{e0000}-\u{e007f}]/u);
    assert.ok(got.warnings.some((w) => /strip/i.test(w)));
  }
});

test("F1d: dash look-alikes cannot split an issue id or an sk- key", async () => {
  const { parseChangelogLine } = await load();
  for (const dash of ["\u2010", "\u2011", "\u2012", "\u2013", "\u2014", "\u2212", "\uff0d"]) {
    assert.equal(parseChangelogLine(`Changelog: Fixed CHE${dash}123 today.`).status, "parse-error", dash.codePointAt(0).toString(16));
    assert.equal(parseChangelogLine(`Changelog: Rotated sk${dash}proj1234567890abcdefghijkl today.`).status, "parse-error");
  }
});

// --- backfill: PRs merged before the line contract ---------------------------

const backfillEntry = (n, over = {}) => ({
  id: `fork-pr-${n}`,
  number: n,
  mergedAt: "2026-06-03T05:00:00.000Z",
  date: "2026-06-03",
  section: "Bug Fixes",
  text: `Old change ${n} now works.`,
  group: "week",
  ...over,
});

test("backfill entries join the generated ones, newest first, and count as shown", async () => {
  const got = await run([pr(7)], null, { backfill: [backfillEntry(2), backfillEntry(3, { mergedAt: "2026-06-04T05:00:00.000Z", date: "2026-06-04" })] });
  assert.deepEqual(got.entries.map((e) => e.number), [7, 3, 2]);
  assert.equal(got.entries[2].group, "week");
  assert.equal(got.counts.shown, 3);
});

test("a live PR entry wins over a backfill entry with the same number", async () => {
  const got = await run([pr(7)], null, { backfill: [backfillEntry(7)] });
  assert.equal(got.entries.length, 1);
  assert.equal(got.entries[0].text, "Change 7 now works.");
});

// Entries are PRs merged without a Changelog line: before the rule, or missed up to the catch-up date.
test("the committed backfill file is well formed and ends by the catch-up date", async () => {
  const { loadBackfill, parseChangelogLine } = await load();
  const entries = loadBackfill();
  assert.ok(entries.length > 0);
  const numbers = new Set();
  for (const e of entries) {
    assert.ok(!numbers.has(e.number), `duplicate #${e.number}`);
    numbers.add(e.number);
    assert.equal(e.id, `fork-pr-${e.number}`);
    assert.equal(e.group, "week");
    assert.ok(e.date <= "2026-12-24" && e.date >= "2026-12-19", `#${e.number} outside window`);
    assert.ok(["New Features", "Bug Fixes", "Improvements"].includes(e.section));
    const parsed = parseChangelogLine(`Changelog: ${e.text}`);
    assert.equal(parsed.status, "text", `#${e.number}`);
    assert.equal(parsed.text, e.text, `#${e.number} text changes when parsed`);
    assert.deepEqual(parsed.warnings, [], `#${e.number}`);
  }
});

// --- review round 1 on the port (RC-232) ---------------------------------------

test("GitHub App, OAuth, user and refresh tokens are hidden and never serialized", async () => {
  const { parseChangelogLine, serializeEntries } = await load();
  const token = "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6";
  for (const prefix of ["ghp_", "gho_", "ghu_", "ghs_", "ghr_"]) {
    assert.equal(parseChangelogLine(`Changelog: Rotated ${prefix}${token} today.`).status, "parse-error", prefix);
  }
  const result = await run([pr(1, { body: `Changelog: App token ghs_${token} works.` }), pr(2, { body: `Changelog: OAuth gho_${token} works.` })]);
  assert.deepEqual(result.entries, []);
  assert.doesNotMatch(serializeEntries(result), /gh[sop]_/);
});

test("a title type that names an Object.prototype key falls back to Improvements", async () => {
  const { sectionFor, serializeEntries } = await load();
  for (const title of ["constructor: A [squash]", "toString: A", "__proto__: A", "hasOwnProperty(x): A"]) {
    assert.equal(sectionFor(title, null), "Improvements", title);
  }
  const result = await run([pr(1, { title: "constructor: A [squash]" })]);
  assert.equal(JSON.parse(serializeEntries(result)).entries[0].section, "Improvements");
});

test("a [squash] or [merge] marker at either end of the title does not change the section or hide a revert", async () => {
  const { sectionFor } = await load();
  assert.equal(sectionFor("[squash] fix: A", null), "Bug Fixes");
  assert.equal(sectionFor("[merge] feat(x): A", null), "New Features");
  assert.equal(sectionFor("perf: A [squash]", null), "Improvements");
  assert.equal(sectionFor("fix(x): A [merge]", null), "Bug Fixes");
  const original = pr(10, { title: "fix(x): change 10 [squash]" });
  const byTitle = await run([original, pr(11, { title: 'Revert "fix(x): change 10 [squash]" [squash]' })]);
  assert.equal(reasonOf(byTitle, 10), "reverted");
  assert.equal(reasonOf(byTitle, 11), "reverted");
  const byNumber = await run([pr(10), pr(11, { title: '[squash] Revert "fix(x): change 10 (#10)"' })]);
  assert.equal(reasonOf(byNumber, 10), "reverted");
});

test("a revert of a backfilled PR hides its backfill entry; a revert of that revert restores it", async () => {
  const backfill = [{ id: "fork-pr-22", number: 22, mergedAt: "2026-12-20T14:16:43.000Z", date: "2026-12-20", section: "Bug Fixes", text: "Old fix works.", group: "week" }];
  const old = pr(22, { mergedAt: "2026-12-20T14:16:43Z", body: "no line" });
  const revert = pr(30, { title: "revert(x): undo 22", body: "Reverts cheese-work/re-multica#22\n\nChangelog: none" });
  const hidden = await run([old, revert], null, { backfill });
  assert.deepEqual(hidden.entries.map((e) => e.number), []);
  const again = pr(31, { title: "revert(x): redo 22", body: "Reverts cheese-work/re-multica#30\n\nChangelog: none" });
  const restored = await run([old, revert, again], null, { backfill });
  assert.deepEqual(restored.entries.map((e) => e.number), [22]);
});

// The build fetches only PRs updated since the start date, so a revert can name a
// backfilled PR that is not in the input at all.
test("a revert of a backfilled PR that is absent from the input hides it; reverting the revert restores it", async () => {
  const backfill = [{ id: "fork-pr-22", number: 22, mergedAt: "2026-12-20T14:16:43.000Z", date: "2026-12-20", section: "Bug Fixes", text: "Old fix works.", group: "week" }];
  const byBody = pr(30, { title: "revert(x): undo 22", body: "Reverts cheese-work/re-multica#22\n\nChangelog: none" });
  assert.deepEqual((await run([byBody], null, { backfill })).entries.map((e) => e.number), []);
  const byTitle = pr(30, { title: 'Revert "fix(x): old fix (#22)"', body: "Changelog: none" });
  assert.deepEqual((await run([byTitle], null, { backfill })).entries.map((e) => e.number), []);
  const again = pr(31, { title: "revert(x): redo 22", body: "Reverts cheese-work/re-multica#30\n\nChangelog: none" });
  assert.deepEqual((await run([byBody, again], null, { backfill })).entries.map((e) => e.number), [22]);
  assert.deepEqual((await run([byTitle, again], null, { backfill })).entries.map((e) => e.number), [22]);
});

test("a revert directive quoted in prose, inline code, a code fence or an HTML comment is not a revert", async () => {
  const backfill = [{ id: "fork-pr-22", number: 22, mergedAt: "2026-12-20T14:16:43.000Z", date: "2026-12-20", section: "Bug Fixes", text: "Old fix works.", group: "week" }];
  for (const body of [
    "Docs: a revert PR body says Reverts cheese-work/re-multica#22 on its own line.\n\nChangelog: Change 40 now works.",
    "Example: `Reverts cheese-work/re-multica#22`\n\nChangelog: Change 40 now works.",
    "```\nReverts cheese-work/re-multica#22\n```\n\nChangelog: Change 40 now works.",
    "<!-- Reverts cheese-work/re-multica#22 -->\n\nChangelog: Change 40 now works.",
  ]) {
    const got = await run([pr(40, { body })], null, { backfill });
    assert.deepEqual(got.entries.map((e) => e.number), [40, 22], body);
  }
});
