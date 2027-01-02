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
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    const controller = new AbortController();
    let url: string | null = null;
    let failures = 0;
    let timer: ReturnType<typeof setTimeout>;
    const read = async () => {
      const started = performance.now();
      try {
        const blob = await api.getIssueEnvironmentScreen(issueId, environmentId, controller.signal);
        if (controller.signal.aborted) return;
        failures = 0;
        setFailed(false);
        if (url) URL.revokeObjectURL(url);
        url = URL.createObjectURL(blob);
        setFrame(url);
        timer = setTimeout(read, Math.max(0, 500 - (performance.now() - started)));
      } catch (error) {
        if (controller.signal.aborted) return;
        setFailed(true);
        if (error instanceof TypeError ||
          (error instanceof ApiError && (error.status === 429 || error.status >= 500))) {
          timer = setTimeout(read, 1_000 * 2 ** Math.min(failures++, 3));
          return;
        }
        if (url) URL.revokeObjectURL(url);
        url = null;
        setFrame(null);
      }
    };
    void read();
    return () => {
      controller.abort();
      clearTimeout(timer);
      if (url) URL.revokeObjectURL(url);
    };
  }, [issueId, environmentId]);
  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose(); }}>
      <DialogContent className="sm:max-w-3xl">
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription className="sr-only">{t(($) => $.environments.view_screen)}</DialogDescription>
        {frame ? (
          <img src={frame} alt={title} className="mx-auto max-h-[75dvh] max-w-full object-contain" />
        ) : null}
        {(failed || !frame) && (
          <p role="status">{failed ? t(($) => $.environments.screen_unavailable) : t(($) => $.environments.screen_waiting)}</p>
        )}
      </DialogContent>
    </Dialog>
  );
}
