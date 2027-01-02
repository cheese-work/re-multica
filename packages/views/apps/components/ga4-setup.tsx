"use client";

import { useMutation, useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import { api, ApiError, errorCode } from "@multica/core/api";
import { memberListOptions } from "@multica/core/workspace/queries";
import { Button } from "@multica/ui/components/ui/button";
import { useT } from "../../i18n";

export const GA4_SLUG = "ga4";
export const GA4_NAME = "Google Analytics";

export function GA4Setup({ wsId, email, canConnect, refresh }: {
  wsId: string;
  email?: string;
  canConnect: boolean;
  refresh: () => void;
}) {
  const { t } = useT("settings");
  const check = useMutation({
    networkMode: "always",
    mutationFn: () => {
      if (!navigator.onLine) throw new Error("offline");
      return api.checkGA4Access(wsId);
    },
    onError: (error) => {
      if (error instanceof ApiError && [403, 404].includes(error.status)) refresh();
    },
  });
  const status = check.error instanceof ApiError ? check.error.status : undefined;
  const denied = !canConnect || status === 403;
  const { data: members } = useQuery({ ...memberListOptions(wsId), enabled: denied });
  const owners = members?.filter((member) => member.can_approve_workspace_config === true).map((member) => member.name);
  if (denied) return (
    <p className="text-body text-muted-foreground">
      {t(($) => $.ga4.ask_owner)} {owners?.join(", ")}
    </p>
  );
  if (!email || status === 404) return <p role="status">{t(($) => $.ga4.unavailable)}</p>;

  const result = check.data;
  const message = check.isPending ? t(($) => $.ga4.checking)
    : errorCode(check.error) === "ga4_viewer_denied" ? t(($) => $.ga4.viewer_denied)
    : check.isError ? (navigator.onLine ? t(($) => $.ga4.failed) : t(($) => $.ga4.offline))
    : result?.partial ? t(($) => $.ga4.partial)
    : result ? (result.properties.length ? t(($) => $.ga4.verified) : t(($) => $.ga4.empty))
    : "";
  const hasProperties = !!result?.properties.length;
  return (
    <section className="space-y-4">
      {!hasProperties && <h2 className="text-title font-semibold">{t(($) => $.ga4.add_viewer)}</h2>}
      {check.isError ? <p role="alert" className="text-body">{message}</p>
        : <p role="status" className={hasProperties ? "text-title font-semibold" : "text-body empty:hidden"}>{message}</p>}
      {!hasProperties && <div className="space-y-3 rounded-lg border p-4">
        <p className="text-body text-muted-foreground">{t(($) => $.ga4.instructions)}</p>
        <div className="flex flex-wrap items-center gap-2">
          <code className="min-w-0 grow break-all text-label">{email}</code>
          <Button variant="outline" className="min-h-11" onClick={async () => {
            try {
              await navigator.clipboard.writeText(email);
              toast.success(t(($) => $.ga4.copied));
            } catch {
              toast.error(t(($) => $.ga4.copy_failed));
            }
          }}>{t(($) => $.ga4.copy_email)}</Button>
        </div>
        <a className="flex min-h-11 items-center text-body underline" href="https://analytics.google.com/analytics/web/"
          target="_blank" rel="noreferrer">{t(($) => $.ga4.open_ga4)}</a>
      </div>}
      {hasProperties && (
        <>
          <p className="text-body text-muted-foreground">{t(($) => $.ga4.numbers_manager)}</p>
          <ul className="divide-y rounded-lg border">
            {result.properties.map(({ property, display_name }) => (
              <li key={property} className="flex flex-wrap justify-between gap-2 px-3 py-2 text-body">
                <span className="break-all">{display_name}</span>
                <span className="text-muted-foreground">{t(($) => $.ga4.not_placed)}</span>
              </li>
            ))}
          </ul>
        </>
      )}
      <Button className="min-h-11 max-sm:w-full" disabled={check.isPending} onClick={() => check.mutate()}>
        {t(($) => $.ga4.check)}
      </Button>
    </section>
  );
}
