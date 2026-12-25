// @vitest-environment node
import { describe, expect, it } from "vitest";
import { mergeChangelogReleases, parseForkChangelog } from "./fork-changelog";

const entry = (number: number, deploy: string) => ({
  id: `fork-pr-${number}`, number, mergedAt: "2026-12-24T01:00:00Z", date: "2026-12-24", section: "Bug Fixes", text: `Fix ${number}.`, deploy,
});
const deploy = (sha: string, version: string, deployedAt: string, hiddenCount = 0, live = false) => ({ sha, version, deployedAt, hiddenCount, ...(live && { live }) });
const parse = (entries: unknown[], deploys: unknown) => parseForkChangelog(JSON.stringify({ entries, deploys }));
const three = [
  deploy("c", "0.17.3-20261224-1426", "2026-12-24T07:26:00Z", 0, true),
  deploy("b", "0.17.3-20261224-1100", "2026-12-24T04:00:00Z", 2),
  deploy("a", "0.17.2-20261223-0800", "2026-12-23T01:00:00Z"),
];

describe("fork changelog deploys", () => {
  it("makes one group per deploy, newest first, under the ICT day of the deploy", () => {
    const fork = parse([entry(1, "live"), entry(2, "a")], three);
    expect(fork.releases.map((release) => release.version)).toEqual(["fork-2026-12-24", "fork-2026-12-23"]);
    expect(fork.releases[0]!.deploys!.map((group) => [group.rank, group.hiddenCount, group.fixes])).toEqual([[0, 0, ["Fix 1."]], [1, 2, []]]);
    // Entry 2 merged on the 24th but belongs to the deploy of the 23rd.
    expect(fork.releases[1]!.deploys![0]!.fixes).toEqual(["Fix 2."]);
  });

  it("falls back to day grouping when the deploy list is absent or wrong", () => {
    for (const deploys of [undefined, "x", [{}], [deploy("c", "v", "bad", 0, true)], [deploy("c", "v", "2026-12-24T01:00:00Z")], [three[0], three[0]]]) {
      const fork = parse([entry(1, "live")], deploys);
      expect(fork.releases[0]!.deploys).toBeUndefined();
      expect(fork.releases[0]!.fixes).toEqual(["Fix 1."]);
    }
    expect(parse([entry(1, "unknown")], three).releases[0]!.deploys).toBeUndefined();
  });

  it("dates an upstream release by the first deploy that shipped it", () => {
    const upstream = ["0.17.4", "0.17.3", "0.17.2"].map((version) => ({ version, date: "2026-12-20", title: version, changes: [] }));
    const merged = mergeChangelogReleases(upstream, parse([entry(1, "live")], three));
    const dates = Object.fromEntries(merged.map((release) => [release.version, release.date]));
    // 0.17.3 first ran on the 24th; 0.17.2 was in the oldest deploy and 0.17.4 is not deployed.
    expect(dates).toMatchObject({ "0.17.4": "2026-12-20", "0.17.3": "2026-12-24", "0.17.2": "2026-12-20" });
  });
});
