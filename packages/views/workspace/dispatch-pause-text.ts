import { toast } from "sonner";
import { useSetDispatchPause, type DispatchPause, type DispatchPauseInput } from "@multica/core/workspace/dispatch-pause";
import { useLocale, useT } from "../i18n";

/** Pause or resume, with a toast when the write fails. Resolves to whether it worked. */
export function useDispatchPauseAction(wsId: string) {
  const { t } = useT("settings");
  const mutation = useSetDispatchPause(wsId);
  const run = (input: DispatchPauseInput | null) =>
    mutation.mutateAsync(input).then(
      () => true,
      (error: unknown) => {
        toast.error(error instanceof Error ? error.message : t(($) => $.dispatch_pause.toast_failed));
        return false;
      },
    );
  return { run, isPending: mutation.isPending };
}

/** The reason and end of a pause, the end in the viewer's local time. */
export function useDispatchPauseDetails(pause: DispatchPause) {
  const { t } = useT("settings");
  const locale = useLocale();
  return {
    reason: pause.reason ? t(($) => $.dispatch_pause.reason, { reason: pause.reason }) : "",
    end: pause.until
      ? t(($) => $.dispatch_pause.until, {
          time: new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeStyle: "short" }).format(pause.until!),
        })
      : t(($) => $.dispatch_pause.until_resumed),
  };
}
