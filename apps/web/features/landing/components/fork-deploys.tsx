import type { ReactNode } from "react";
import { cn } from "@multica/ui/lib/utils";
import { type ChangelogRelease, type DeployGroup, forkCategoryLabels } from "./fork-changelog";

// The deploy bars of /changelog (RC-232): one block per deploy, newest first.
// Live and Previous also carry a chip, so colour is never the only signal.
const heat = (rank: number) => (rank === 0 ? "live" : rank === 1 ? "previous" : rank === 2 ? "earlier" : "older");
const heatStyle = {
  live: "border-l-4 border-success bg-success/5 py-3 pl-4 pr-3",
  previous: "border-l-4 border-info bg-info/5 py-3 pl-4 pr-3",
  earlier: "border-l-4 border-site-line-strong bg-site-sunken py-3 pl-4 pr-3",
  older: "",
} as const;
const chips = {
  live: { label: "Live", style: "bg-success" },
  previous: { label: "Previous", style: "bg-info" },
} as const;

const ictTime = (iso: string) => `${new Date(Date.parse(iso) + 7 * 60 * 60 * 1000).toISOString().slice(0, 16).replace("T", " ")} ICT`;

function emptyNote({ hiddenCount }: DeployGroup) {
  return hiddenCount === 0 ? "No user-facing changes" : `${hiddenCount} ${hiddenCount === 1 ? "change" : "changes"} without notes`;
}

export function DeploySections({ release, Group }: {
  release: ChangelogRelease;
  Group: (props: { label: string; items?: string[]; itemKeys?: string[] }) => ReactNode;
}) {
  return (
    <div className="mt-6 flex max-w-[46rem] flex-col gap-6">
      {release.deploys?.map((deploy) => {
        const level = heat(deploy.rank);
        const chip = level === "live" || level === "previous" ? chips[level] : null;
        const hasNotes = deploy.features.length + deploy.improvements.length + deploy.fixes.length > 0;
        return (
          <div key={deploy.sha} data-heat={level} data-deploy={deploy.sha} className={heatStyle[level]}>
            <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-site-small font-medium tabular-nums text-site-ink">
              {/* The Live image is built before its deploy, so its deploy time is not known. */}
              <span>{deploy.live ? deploy.version : `${deploy.version} · ${ictTime(deploy.deployedAt)}`}</span>
              {chip && <span className={cn("rounded-sm px-1.5 py-0.5 text-xs font-semibold uppercase tracking-wide text-site-inverse-ink", chip.style)}>{chip.label}</span>}
            </div>
            {hasNotes && (
              <div className="mt-3 flex flex-col gap-5">
                {(["features", "improvements", "fixes"] as const).map((category) => (
                  <Group key={category} label={forkCategoryLabels[category]} items={deploy[category]} itemKeys={deploy.changeKeys[category]} />
                ))}
              </div>
            )}
            {(!hasNotes || deploy.hiddenCount > 0) && <p className="mt-3 text-site-small text-site-muted">{emptyNote(deploy)}</p>}
          </div>
        );
      })}
    </div>
  );
}
