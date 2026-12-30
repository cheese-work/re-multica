"use client";

import { useMutation, useQuery } from "@tanstack/react-query";
import { api, ApiError } from "@multica/core/api";
import { MulticaIcon } from "@multica/ui/components/common/multica-icon";
import { Button } from "@multica/ui/components/ui/button";
import { Card, CardTitle } from "@multica/ui/components/ui/card";
import { Loader2 } from "@multica/ui/icons";
import { useT } from "../i18n";

type Props = { workspaceId: string; requestId: string; userId: string };
export function CliEnrollment({ workspaceId, requestId, userId }: Props) {
  const { t } = useT("auth");
  const review = useQuery({
    queryKey: ["cli-enrollment", workspaceId, requestId, userId],
    retry: false,
    gcTime: 0,
    staleTime: Infinity,
    networkMode: "always",
    queryFn: async () => {
      if (!requestId || !workspaceId) throw new ApiError("", 400, "");
      const workspace = (await api.listWorkspaces()).find((w) => w.id === workspaceId);
      if (!workspace?.name.trim()) throw new ApiError("", 403, "");
      const machine = await api.inspectEnrollment(workspaceId, requestId);
      return { ...machine, workspace: workspace.name };
    },
  });
  const decision = useMutation({
    networkMode: "always",
    retry: false,
    mutationFn: (action: "approved" | "denied") =>
      api.decideEnrollment(workspaceId, requestId, review.data!.match_code, action),
  });
  const data = review.data;
  const error = decision.error ?? review.error;
  function notice() {
    if (error instanceof ApiError) {
      if (error.status === 401) return t(($) => $.errors.session_expired);
      if (error.status === 403) return t(($) => $.enroll_permission);
      // An unregistered route returns plain text. A consumed request returns JSON.
      if (error.status === 404 && !error.body) return t(($) => $.enroll_disabled);
      if ([400, 404, 409, 410].includes(error.status)) return t(($) => $.enroll_closed);
    }
    if (error) return t(($) => $.enroll_network);
    if (decision.data === "approved") return t(($) => $.enroll_approved);
    if (decision.data === "denied") return t(($) => $.enroll_denied);
    return null;
  }
  const message = notice();

  return (
    <main className="flex min-h-svh items-center justify-center bg-background p-5">
      <Card className="w-full min-w-0 max-w-md gap-5 px-6 text-center shadow-floating" aria-live="polite">
        <div className="mx-auto"><MulticaIcon size={36} /></div>
        <CardTitle className="text-title-lg">{t(($) => $.enroll_title)}</CardTitle>
        {error ? <p role="alert" className="text-body">{message}</p>
          : message ? <p role="status" className="text-body">{message}</p>
          : !data ? <Loader2 className="mx-auto size-5 animate-spin motion-reduce:animate-none" />
          : <>
            <div className="flex flex-col gap-1 break-all">
              <bdi className="text-body font-semibold">{data.host_label}</bdi>
              <p className="text-label text-muted-foreground">
                {t(($) => $.mcp_oauth.workspace_label)} · <bdi>{data.workspace}</bdi>
              </p>
            </div>
            <div className="flex flex-col gap-2 rounded-lg bg-muted p-4">
              <code className="font-mono text-title-lg font-semibold tracking-widest">{data.match_code}</code>
              <p className="text-label">{t(($) => $.enroll_compare)}</p>
            </div>
            <div className="flex gap-3">
              <Button className="flex-1" size="lg" variant="outline" disabled={decision.isPending}
                onClick={() => decision.mutate("denied")}>{t(($) => $.enroll_deny)}</Button>
              <Button className="flex-1" size="lg" disabled={decision.isPending}
                onClick={() => decision.mutate("approved")}>{t(($) => $.enroll_approve)}</Button>
            </div>
          </>}
      </Card>
    </main>
  );
}
