import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ForkChangelog, readForkChangelog, type ForkChangelogData } from "./fork-changelog";

const entry = (over: Partial<ForkChangelogData["entries"][number]>) => ({
  sha: "a".repeat(40),
  date: "2026-12-20T22:28:58+07:00",
  version: "0.17.0-20261220-2228",
  kind: "fork" as const,
  title: "fix(dashboard): canonicalize legacy viewer time zones (RC-225)",
  pr: 22,
  issues: ["RC-225"],
  url: "https://github.com/example/fork/pull/22",
  stats: { files: 4, insertions: 229, deletions: 9 },
  ...over,
});

const LOG: ForkChangelogData = {
  schema: 1,
  repository: "https://github.com/example/fork",
  head: { sha: "a".repeat(40), version: "0.17.0-20261220-2228" },
  counts: { upstream: 1, fork: 1 },
  entries: [
    entry({}),
    entry({
      sha: "b".repeat(40),
      version: "0.17.0-20261220-1437",
      kind: "upstream",
      title: "sync upstream v0.17.0 into main (RC-175)",
      pr: 17,
      issues: ["RC-175"],
      url: "https://github.com/example/fork/pull/17",
      stats: { files: 1016, insertions: 56950, deletions: 4995 },
    }),
  ],
};

describe("ForkChangelog", () => {
  it("shows the build version and commit, then fork deltas and upstream syncs apart", () => {
    render(<ForkChangelog log={LOG} />);

    expect(screen.getByTestId("fork-build-version").textContent).toBe("0.17.0-20261220-2228 · aaaaaaa");

    const fork = screen.getByRole("region", { name: "Fork Delta (1)" });
    const upstream = screen.getByRole("region", { name: "Upstream Sync (1)" });
    expect(within(fork).getByRole("link", { name: /canonicalize legacy viewer time zones/ }).getAttribute("href")).toBe(
      "https://github.com/example/fork/pull/22",
    );
    expect(within(fork).queryByText(/sync upstream/)).toBeNull();
    expect(within(upstream).getByText(/sync upstream v0.17.0/)).toBeTruthy();
    expect(within(upstream).getByText("0.17.0-20261220-1437")).toBeTruthy();
    expect(within(upstream).getByText("#17 · 1016 files · +56950 −4995")).toBeTruthy();
  });

  it("counts a single changed file in the singular", () => {
    render(<ForkChangelog log={{ ...LOG, entries: [entry({ stats: { files: 1, insertions: 2, deletions: 0 } })] }} />);
    expect(screen.getByText("#22 · 1 file · +2 −0")).toBeTruthy();
  });

  it("says the changelog was not generated when the build had no history", () => {
    render(<ForkChangelog log={null} />);
    expect(screen.getByText("No fork changelog was generated for this build.")).toBeTruthy();
    expect(screen.queryByRole("region")).toBeNull();
  });
});

describe("readForkChangelog", () => {
  const dir = mkdtempSync(join(tmpdir(), "fork-changelog-web-"));
  const file = (name: string, text: string) => {
    writeFileSync(join(dir, name), text);
    return join(dir, name);
  };

  it("reads a generated changelog", async () => {
    expect(await readForkChangelog(file("ok.json", JSON.stringify(LOG)))).toEqual(LOG);
  });

  it("returns null for a missing, malformed or unknown-schema file", async () => {
    expect(await readForkChangelog(join(dir, "missing.json"))).toBeNull();
    expect(await readForkChangelog(file("bad.json", "{"))).toBeNull();
    expect(await readForkChangelog(file("v2.json", JSON.stringify({ ...LOG, schema: 2 })))).toBeNull();
  });
});
