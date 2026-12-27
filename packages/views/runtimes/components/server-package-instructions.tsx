"use client";

import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, parseWithFallback } from "@multica/core/api";
import { useAuthStore } from "@multica/core/auth";
import { useWorkspaceId } from "@multica/core/hooks";
import { ServerPackageResponseSchema, serverPackageCommand } from "@multica/core/runtimes";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@multica/ui/components/ui/collapsible";
import { Button } from "@multica/ui/components/ui/button";
import { copyText } from "@multica/ui/lib/clipboard";
import { CODE_LIGATURE_CLASS } from "@multica/ui/lib/code-style";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../i18n";

export function ServerPackageInstructions() {
  const { t } = useT("runtimes");
  const wsId = useWorkspaceId();
  const userId = useAuthStore((s) => s.user?.id);
  const query = useQuery({
    queryKey: ["server-package", userId],
    enabled: !!userId,
    gcTime: 0,
    retry: false,
    queryFn: async () => parseWithFallback(
      await api.request("/api/runtime-package"),
      ServerPackageResponseSchema,
      { server_package: null },
      { endpoint: "/api/runtime-package" },
    ),
  });
  const command = serverPackageCommand(query.data?.server_package, wsId);
  const [copied, setCopied] = useState(false);
  const [copyFailed, setCopyFailed] = useState(false);
  useEffect(() => {
    if (!copied) return;
    const timer = setTimeout(() => setCopied(false), 2000);
    return () => clearTimeout(timer);
  }, [copied]);
  const copy = async () => {
    if (!command) return;
    const ok = await copyText(command);
    setCopied(ok);
    setCopyFailed(!ok);
  };
  return (
    <div className="space-y-4">
      <p className="text-caption text-muted-foreground">{t(($) => $.server.requirements)}</p>
      <p className="text-caption text-muted-foreground">{t(($) => $.server.signin)}</p>
      {query.isPending && userId ? <p role="status">{t(($) => $.server.loading)}</p> : command ? (
        <>
          <p className="text-caption font-medium">{t(($) => $.server.run)}</p>
          <pre className={cn("whitespace-pre-wrap break-all rounded-lg bg-muted p-3 text-caption font-mono", CODE_LIGATURE_CLASS)}><code>{command}</code></pre>
          <Button onClick={() => void copy()}>{copied ? t(($) => $.server.copied) : t(($) => $.server.copy)}</Button>
          {copyFailed && <p role="alert">{t(($) => $.server.copy_failed)}</p>}
          <p role="status" aria-live="polite" className="flex items-center gap-2"><span aria-hidden className="h-2 w-2 rounded-full bg-success" />{t(($) => $.connect.live_listening)}</p>
          <p className="text-caption text-muted-foreground">{t(($) => $.server.footer)}</p>
        </>
      ) : (
        <div role="status" className="space-y-3">
          <p>{query.isError ? t(($) => $.server.offline) : t(($) => $.server.unavailable)}</p>
          <p>{t(($) => $.server.use_computer)}</p>
          {userId && <Button variant="outline" onClick={() => void query.refetch()}>{t(($) => $.server.retry)}</Button>}
        </div>
      )}
      {command && <Collapsible>
        <CollapsibleTrigger className="text-caption underline focus-visible:outline-2 focus-visible:outline-ring">{t(($) => $.server.stopped)}</CollapsibleTrigger>
        <CollapsibleContent><p className="py-3 text-caption text-muted-foreground">{t(($) => $.server.recovery)}</p></CollapsibleContent>
      </Collapsible>}
    </div>
  );
}
