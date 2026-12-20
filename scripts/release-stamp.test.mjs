import assert from "node:assert/strict";
import test from "node:test";

import { stamp } from "./release-stamp.mjs";

test("stamps the release with the commit time in ICT (UTC+7)", () => {
  assert.equal(stamp("0.17.0", "2026-12-20T17:15:00Z"), "0.17.0-20261221-0015");
  assert.equal(stamp("0.17.0", "2026-12-21T00:15:00+07:00"), "0.17.0-20261221-0015");
  assert.equal(stamp("0.16.1", "2026-12-17T11:13:46+08:00"), "0.16.1-20261217-1013");
});

test("stamps of one release sort by commit time as plain strings", () => {
  const times = [
    "2026-12-20T15:59:00Z", // 22:59 ICT on the 20th
    "2026-12-20T17:01:00Z", // 00:01 ICT on the 21st, the next ICT day
    "2026-12-21T02:00:00Z",
    "2027-01-02T00:00:00Z",
    "2026-11-30T23:30:00Z",
  ];
  const chronological = [...times].sort((a, b) => Date.parse(a) - Date.parse(b)).map((t) => stamp("0.17.0", t));
  const lexical = times.map((t) => stamp("0.17.0", t)).sort();
  assert.deepEqual(lexical, chronological);
});

test("refuses a release that is not X.Y.Z and a date without a zone", () => {
  assert.throws(() => stamp("v0.17.0", "2026-12-20T17:15:00Z"), /release v0.17.0 is not X.Y.Z/);
  assert.throws(() => stamp("0.17.0", "2026-12-20T17:15:00"), /not an ISO 8601 time with a zone/);
  assert.throws(() => stamp("0.17.0", undefined), /not an ISO 8601 time with a zone/);
});
