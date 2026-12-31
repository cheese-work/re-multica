"use client";

import { Button } from "@multica/ui/components/ui/button";
import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@multica/ui/components/ui/alert-dialog";
import { useT } from "../../i18n";

export function CancelIssueRunsDialog({
  open, onClose, onOpenChangeComplete, data,
}: {
  open: boolean;
  onClose: () => void;
  onOpenChangeComplete: (open: boolean) => void;
  data: Record<string, unknown> | null;
}) {
  const { t } = useT("issues");
  const count = Number(data?.count);
  const choose = (action: "stop" | "keep") => {
    if (!open || typeof data?.choose !== "function") return;
    data.choose(action);
    onClose();
  };

  return (
    <AlertDialog open={open} onOpenChange={(next) => { if (!next) onClose(); }} onOpenChangeComplete={onOpenChangeComplete}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{t(($) => $.cancel_with_runs.title)}</AlertDialogTitle>
          <AlertDialogDescription>{t(($) => $.cancel_with_runs.description, { count })}</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter className="sm:flex-wrap">
          <AlertDialogCancel variant="ghost">{t(($) => $.cancel_with_runs.go_back)}</AlertDialogCancel>
          <Button variant="outline" onClick={() => choose("keep")}>{t(($) => $.cancel_with_runs.keep)}</Button>
          <Button variant="destructive" onClick={() => choose("stop")}>{t(($) => $.cancel_with_runs.stop, { count })}</Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
