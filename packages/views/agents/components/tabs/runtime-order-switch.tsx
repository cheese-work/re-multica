"use client";

import { useState } from "react";
import { useSetRuntimeFallbackEnabled } from "@multica/core/agents/runtime-order";
import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@multica/ui/components/ui/alert-dialog";
import { Button } from "@multica/ui/components/ui/button";
import { Switch } from "@multica/ui/components/ui/switch";
import { toast } from "sonner";
import { HelpPopover } from "../../../common/help-popover";
import { useT } from "../../../i18n";
import { SettingsCard, SettingsRow } from "../../../settings/components/settings-layout";

/**
 * Whether this workspace moves agents or only records the moves. It covers
 * every agent with an order, so turning it on asks first.
 */
export function RuntimeOrderSwitch({ enabled, canManage }: { enabled: boolean; canManage: boolean }) {
  const { t } = useT("agents");
  const setEnabled = useSetRuntimeFallbackEnabled();
  const [confirming, setConfirming] = useState(false);
  const label = t(($) => $.runtime_order.switch_label);
  const apply = (next: boolean) =>
    void setEnabled.mutateAsync(next).then(
      () => setConfirming(false),
      (err: unknown) =>
        toast.error(err instanceof Error && err.message ? err.message : t(($) => $.runtime_order.switch_failed)),
    );
  return (
    <SettingsCard>
      <SettingsRow
        label={
          <span className="flex items-center gap-1">
            {label}
            <HelpPopover label={t(($) => $.runtime_order.switch_help_label)}>
              <p>{t(($) => $.runtime_order.switch_help_off)}</p>
              <p>{t(($) => $.runtime_order.switch_help_on)}</p>
              <p>{t(($) => $.runtime_order.help_running)}</p>
            </HelpPopover>
          </span>
        }
        description={canManage ? undefined : t(($) => $.runtime_order.switch_locked)}
      >
        <Switch
          aria-label={label}
          checked={enabled}
          disabled={!canManage || setEnabled.isPending}
          onCheckedChange={(next) => (next ? setConfirming(true) : apply(false))}
        />
      </SettingsRow>
      <AlertDialog open={confirming} onOpenChange={(open) => !setEnabled.isPending && setConfirming(open)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t(($) => $.runtime_order.switch_confirm_title)}</AlertDialogTitle>
            <AlertDialogDescription>{t(($) => $.runtime_order.switch_confirm_effect)}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={setEnabled.isPending}>{t(($) => $.inspector.cancel)}</AlertDialogCancel>
            <Button disabled={setEnabled.isPending} onClick={() => apply(true)}>
              {t(($) => $.runtime_order.switch_confirm)}
            </Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </SettingsCard>
  );
}
