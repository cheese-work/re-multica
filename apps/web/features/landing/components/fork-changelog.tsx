import { readFile } from "node:fs/promises";
import { Container, Eyebrow, focusRing } from "../site/primitives";

// Written at build time by scripts/fork-changelog.mjs (see the web `build`
// script). Absent when the build had no git history, e.g. a Docker context.
export const FORK_CHANGELOG_FILE = ".generated/fork-changelog.json";

type Entry = {
  sha: string;
  date: string;
  version: string;
  kind: "upstream" | "fork";
  title: string;
  pr: number | null;
  issues: string[];
  url: string;
  stats: { files: number; insertions: number; deletions: number };
};

export type ForkChangelogData = {
  schema: 1;
  repository: string;
  head: { sha: string; version: string } | null;
  counts: { upstream: number; fork: number };
  entries: Entry[];
};

export async function readForkChangelog(file: string): Promise<ForkChangelogData | null> {
  try {
    const data = JSON.parse(await readFile(file, "utf8"));
    return data?.schema === 1 && Array.isArray(data.entries) ? (data as ForkChangelogData) : null;
  } catch {
    return null;
  }
}

function EntryList({ label, entries }: { label: string; entries: Entry[] }) {
  const heading = `${label} (${entries.length})`;
  const id = `fork-${label.toLowerCase().replace(/\s+/g, "-")}`;
  return (
    <section aria-labelledby={id} className="mt-site-block">
      <Eyebrow id={id}>{heading}</Eyebrow>
      <ul className="mt-3 flex flex-col divide-y divide-site-line border-y border-site-line">
        {entries.map((e) => (
          <li key={e.sha} className="flex flex-col gap-1 py-3 sm:flex-row sm:items-baseline sm:gap-4">
            <span className="shrink-0 text-site-small tabular-nums text-site-muted">{e.version}</span>
            <a href={e.url} className={`min-w-0 flex-1 text-site-body text-site-ink hover:underline ${focusRing}`}>
              {e.title}
            </a>
            <span className="shrink-0 text-site-small tabular-nums text-site-muted">
              {`${e.pr ? `#${e.pr}` : e.sha.slice(0, 7)} · ${e.stats.files} ${e.stats.files === 1 ? "file" : "files"} · +${e.stats.insertions} −${e.stats.deletions}`}
            </span>
          </li>
        ))}
      </ul>
    </section>
  );
}

/** This fork's own history: what it changed on top of upstream, and when it took upstream releases. */
export function ForkChangelog({ log }: { log: ForkChangelogData | null }) {
  return (
    <Container className="pb-site-section">
      <div className="border-t border-site-line pt-site-block">
        <Eyebrow>Fork changelog</Eyebrow>
        {log?.head ? (
          <>
            <p className="mt-3 text-site-small text-site-muted">
              This build{" "}
              <span data-testid="fork-build-version" className="rounded-full border border-site-line px-2 py-0.5 tabular-nums text-site-ink">
                {`${log.head.version} · ${log.head.sha.slice(0, 7)}`}
              </span>
            </p>
            <EntryList label="Fork Delta" entries={log.entries.filter((e) => e.kind === "fork")} />
            <EntryList label="Upstream Sync" entries={log.entries.filter((e) => e.kind === "upstream")} />
          </>
        ) : (
          <p className="mt-3 text-site-body text-site-muted">No fork changelog was generated for this build.</p>
        )}
      </div>
    </Container>
  );
}
