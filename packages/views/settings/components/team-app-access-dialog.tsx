"use client";

import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { api, SecondFactorCancelledError } from "@multica/core/api";
import { connectedAppsKeys } from "@multica/core/connected-apps";
import { Button } from "@multica/ui/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@multica/ui/components/ui/dialog";
import { useT } from "../../i18n";

export function TeamAppAccessDialog({ wsId, member, close }: {
  wsId: string;
  member: { id: string; name: string };
  close: () => void;
}) {
  const { t } = useT("settings");
  const client = useQueryClient();
  const [removing, setRemoving] = useState(false);
  const queryKey = [...connectedAppsKeys.all(wsId), "member-access", member.id];
  const access = useQuery({
    queryKey, queryFn: () => api.getTeamAppAccess(wsId, member.id),
    retry: false, refetchOnMount: "always",
  });
  const save = useMutation({
    networkMode: "always",
    mutationFn: (enabled: boolean) => {
      if (!navigator.onLine) throw new Error("offline");
      return api.setTeamAppAccess(wsId, member.id, enabled);
    },
    onSuccess: (enabled) => {
      client.setQueryData(queryKey, enabled);
      void client.invalidateQueries({ queryKey: connectedAppsKeys.overview(wsId) });
      toast.success(enabled ? t(($) => $.ga4.granted) : t(($) => $.ga4.removed), { description: member.name });
    },
    onError: (error) => {
      if (!(error instanceof SecondFactorCancelledError)) toast.error(t(($) => $.ga4.save_failed));
    },
  });
  return (
    <Dialog open onOpenChange={(open) => { if (!open) close(); }}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{removing ? t(($) => $.ga4.remove) : t(($) => $.ga4.team_access)}</DialogTitle>
          <DialogDescription>{member.name}</DialogDescription>
        </DialogHeader>
        {access.isError ? <p role="alert">{t(($) => $.ga4.load_access_failed)}</p>
          : access.data === undefined ? <p role="status">{t(($) => $.connected_apps.loading)}</p>
          : <div className="space-y-2 text-body">
              <p className="flex justify-between gap-2">
                {t(($) => $.ga4.team_access)}
                <strong>{access.data ? t(($) => $.ga4.on) : t(($) => $.ga4.off)}</strong>
              </p>
              {removing && <p>{t(($) => $.ga4.remove_hint)}</p>}
              {!access.data && <p>{t(($) => $.ga4.grant_hint)}</p>}
            </div>}
        <DialogFooter>
          <Button variant="outline" className="min-h-11" onClick={close}>{t(($) => $.members.confirm_cancel)}</Button>
          {access.isError ? <Button onClick={() => void access.refetch()}>{t(($) => $.connected_apps.hub.retry)}</Button>
            : access.data !== undefined && (
              <Button variant={removing ? "destructive" : "default"} className="min-h-11" disabled={access.isFetching}
                onClick={() => {
                  if (access.data && !removing) {
                    setRemoving(true);
                    return;
                  }
                  save.mutate(!access.data);
                  close();
                }}>
                {access.data ? t(($) => $.ga4.remove) : t(($) => $.ga4.grant)}
              </Button>
            )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
