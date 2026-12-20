import { Container, Eyebrow, focusRing } from "../site/primitives";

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
  issue_url: string | null;
  head: { sha: string; version: string } | null;
  counts: { upstream: number; fork: number };
  entries: Entry[];
};

/** Parses the changelog next.config inlined as FORK_CHANGELOG at build time. */
export function parseForkChangelog(text: string | undefined): ForkChangelogData | null {
  try {
    const data = JSON.parse(text ?? "");
    return data?.schema === 1 && Array.isArray(data.entries) ? (data as ForkChangelogData) : null;
  } catch {
    return null;
  }
}

/** The build's fork version and commit, as next.config inlined FORK_BUILD. */
export function BuildStamp({ value }: { value: string | undefined }) {
  return value ? <span className="tabular-nums">{value}</span> : null;
}

function EntryList({ label, entries, issueUrl }: { label: string; entries: Entry[]; issueUrl: string | null }) {
  const heading = `${label} (${entries.length})`;
  const id = `fork-${label.toLowerCase().replace(/\s+/g, "-")}`;
  return (
    <section aria-labelledby={id} className="mt-site-block">
      <Eyebrow id={id}>{heading}</Eyebrow>
      <ul className="mt-3 flex flex-col divide-y divide-site-line border-y border-site-line">
        {entries.map((e) => (
          <li key={e.sha} className="flex flex-col gap-1 py-3 lg:flex-row lg:items-baseline lg:gap-4">
            <span className="shrink-0 text-site-small tabular-nums text-site-muted">{e.version}</span>
            {/* Issue links wrap under the title so they never squeeze it; the row only splits from lg up. */}
            <div className="flex min-w-0 flex-1 flex-col gap-1">
              <a href={e.url} className={`text-site-body text-site-ink hover:underline ${focusRing}`}>
                {e.title}
              </a>
              {issueUrl && e.issues.length > 0 && (
                <span className="flex flex-wrap gap-x-3 text-site-small">
                  {e.issues.map((key) => (
                    <a key={key} href={issueUrl.replace("{key}", key)} className={`text-site-muted hover:text-site-ink ${focusRing}`}>
                      {key}
                    </a>
                  ))}
                </span>
              )}
            </div>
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
            <EntryList label="Fork Delta" issueUrl={log.issue_url} entries={log.entries.filter((e) => e.kind === "fork")} />
            <EntryList label="Upstream Sync" issueUrl={log.issue_url} entries={log.entries.filter((e) => e.kind === "upstream")} />
          </>
        ) : (
          <p className="mt-3 text-site-body text-site-muted">No fork changelog was generated for this build.</p>
        )}
      </div>
    </Container>
  );
}
