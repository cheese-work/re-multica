"use client";

import { useEffect, useState } from "react";
import { ApiError, api } from "@multica/core/api";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@multica/ui/components/ui/dialog";
import { useT } from "../../i18n";

export function EnvironmentScreenDialog({ issueId, environmentId, title, onClose }: {
  issueId: string;
  environmentId: string;
  title: string;
  onClose: () => void;
}) {
  const { t } = useT("issues");
  const [frame, setFrame] = useState<string | null>(null);
  const [status, setStatus] = useState<"waiting" | "live" | "unavailable" | "ended">("waiting");
  useEffect(() => {
    let controller: AbortController | undefined;
    let terminal = false;
    let url: string | null = null;
    let failures = 0;
    let timer: ReturnType<typeof setTimeout>;
    const read = async () => {
      if (terminal || document.hidden) return;
      const request = new AbortController();
      controller = request;
      const started = performance.now();
      try {
        const blob = await api.getIssueEnvironmentScreen(issueId, environmentId, request.signal);
        if (request.signal.aborted) return;
        failures = 0;
        setStatus("live");
        if (url) URL.revokeObjectURL(url);
        url = URL.createObjectURL(blob);
        setFrame(url);
        timer = setTimeout(read, Math.max(0, 500 - (performance.now() - started)));
      } catch (error) {
        if (request.signal.aborted) return;
        const ended = error instanceof ApiError && error.status === 410;
        setStatus(ended ? "ended" : "unavailable");
        if (error instanceof TypeError ||
          (error instanceof ApiError && (error.status === 429 || error.status >= 500))) {
          timer = setTimeout(read, 1_000 * 2 ** Math.min(failures++, 3));
          return;
        }
        terminal = true;
        if (url) URL.revokeObjectURL(url);
        url = null;
        setFrame(null);
      }
    };
    const stop = () => {
      controller?.abort();
      clearTimeout(timer);
    };
    const onVisibilityChange = () => {
      stop();
      if (!document.hidden) void read();
    };
    document.addEventListener("visibilitychange", onVisibilityChange);
    void read();
    return () => {
      document.removeEventListener("visibilitychange", onVisibilityChange);
      stop();
      if (url) URL.revokeObjectURL(url);
    };
  }, [issueId, environmentId]);
  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose(); }}>
      <DialogContent className="sm:max-w-3xl">
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription>{t(($) => $.environments.screen_audience)}</DialogDescription>
        {frame ? (
          <img src={frame} alt={title} className="mx-auto max-h-[75dvh] max-w-full object-contain" />
        ) : null}
        {status === "waiting" && <p role="status">{t(($) => $.environments.screen_waiting)}</p>}
        {status === "unavailable" && <p role="status">{t(($) => $.environments.screen_unavailable)}</p>}
        {status === "ended" && <p role="status">{t(($) => $.environments.screen_ended)}</p>}
      </DialogContent>
    </Dialog>
  );
}
