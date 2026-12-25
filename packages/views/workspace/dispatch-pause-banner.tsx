"use client";

import { useCurrentWorkspace } from "@multica/core/paths";
import { useCurrentMember } from "@multica/core/permissions";
import { useDispatchPause, type DispatchPause } from "@multica/core/workspace/dispatch-pause";
import { Button } from "@multica/ui/components/ui/button";
import { CirclePause } from "@multica/ui/icons";
import { useT } from "../i18n";
import { useDispatchPauseAction, useDispatchPauseDetails } from "./dispatch-pause-text";

/** Tells everyone in the workspace that agent runs are paused. Not dismissible. */
export function DispatchPauseBanner() {
  const workspace = useCurrentWorkspace();
  const pause = useDispatchPause(workspace?.settings);
  return workspace && pause ? <Banner key={workspace.id} wsId={workspace.id} pause={pause} /> : null;
}

function Banner({ wsId, pause }: { wsId: string; pause: DispatchPause }) {
  const { t } = useT("settings");
  const { role } = useCurrentMember(wsId);
  const { run, isPending } = useDispatchPauseAction(wsId);
  const { reason, end } = useDispatchPauseDetails(pause);
  return (
    <section
      role="status"
      data-slot="dispatch-pause-banner"
      className="mx-3 mt-3 flex shrink-0 flex-wrap items-center gap-x-3 gap-y-2 rounded-lg bg-warning/10 px-4 py-3 ring-1 ring-warning/30"
    >
      <CirclePause aria-hidden="true" className="size-4 shrink-0 text-warning" />
      <div className="min-w-0 flex-1 basis-48 text-body">
        <p>
          <span className="font-semibold">{t(($) => $.dispatch_pause.banner_title)}</span>{" "}
          <span className="text-muted-foreground">{t(($) => $.dispatch_pause.banner_body)}</span>
        </p>
        {reason ? <p className="line-clamp-2 [overflow-wrap:anywhere]">{reason}</p> : null}
        <p className="text-muted-foreground">{end}</p>
      </div>
      {role === "owner" || role === "admin" ? (
        <Button size="sm" disabled={isPending} onClick={() => void run(null)}>
          {t(($) => $.dispatch_pause.resume)}
        </Button>
      ) : null}
    </section>
  );
}
