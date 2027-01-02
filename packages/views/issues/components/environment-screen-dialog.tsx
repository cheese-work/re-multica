"use client";

import { useEffect, useState } from "react";
import { ApiError, api } from "@multica/core/api";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@multica/ui/components/ui/dialog";
import { useT } from "../../i18n";

// Match the one-minute idle retention for live document sessions.
const SCREEN_SESSION_MS = 60_000;

export function EnvironmentScreenDialog({ issueId, environmentId, title, agentName, onClose }: {
  issueId: string;
  environmentId: string;
  title: string;
  agentName: string;
  onClose: (reason?: "ended" | "expired") => void;
}) {
  const { t } = useT("issues");
  const [frame, setFrame] = useState<string | null>(null);
  const [status, setStatus] = useState<"waiting" | "live" | "unavailable">("waiting");
  useEffect(() => {
    let controller: AbortController | undefined;
    let terminal = false;
    let url: string | null = null;
    let failures = 0;
    let timer: ReturnType<typeof setTimeout>;
    const expiresAt = Date.now() + SCREEN_SESSION_MS;
    const stop = () => {
      controller?.abort();
      clearTimeout(timer);
    };
    const expire = () => {
      terminal = true;
      stop();
      clearTimeout(expiryTimer);
      onClose("expired");
    };
    const expired = () => {
      if (Date.now() < expiresAt) return false;
      expire();
      return true;
    };
    const read = async () => {
      if (terminal || expired() || document.hidden) return;
      const request = new AbortController();
      controller = request;
      const started = performance.now();
      try {
        const blob = await api.getIssueEnvironmentScreen(issueId, environmentId, request.signal);
        if (request.signal.aborted || expired()) return;
        failures = 0;
        setStatus("live");
        if (url) URL.revokeObjectURL(url);
        url = URL.createObjectURL(blob);
        setFrame(url);
        timer = setTimeout(read, Math.max(0, 500 - (performance.now() - started)));
      } catch (error) {
        if (request.signal.aborted || expired()) return;
        if (error instanceof ApiError && error.status === 410) {
          terminal = true;
          clearTimeout(expiryTimer);
          onClose("ended");
          return;
        }
        setStatus("unavailable");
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
    const onVisibilityChange = () => {
      stop();
      if (!document.hidden) void read();
    };
    const expiryTimer = setTimeout(expire, SCREEN_SESSION_MS);
    document.addEventListener("visibilitychange", onVisibilityChange);
    void read();
    return () => {
      document.removeEventListener("visibilitychange", onVisibilityChange);
      stop();
      clearTimeout(expiryTimer);
      if (url) URL.revokeObjectURL(url);
    };
  }, [issueId, environmentId, onClose]);
  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose(); }}>
      <DialogContent className="sm:max-w-3xl">
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription>
          {t(($) => $.environments.screen_agent, { name: agentName })}
          {" · "}{t(($) => $.environments.screen_view_only)}
          <br />{t(($) => $.environments.screen_audience)}
        </DialogDescription>
        {frame ? (
          <img src={frame} alt={title} className="mx-auto max-h-[75dvh] max-w-full object-contain" />
        ) : null}
        {status === "waiting" && <p role="status">{t(($) => $.environments.screen_waiting)}</p>}
        {status === "unavailable" && <p role="status">{t(($) => $.environments.screen_unavailable)}</p>}
      </DialogContent>
    </Dialog>
  );
}
