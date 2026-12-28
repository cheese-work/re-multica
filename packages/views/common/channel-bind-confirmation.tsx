import { useId } from "react";
import { Button } from "@multica/ui/components/ui/button";
import { useT } from "../i18n";

export function ChannelBindConfirmation({
  platform,
  onConfirm,
}: {
  platform: string;
  onConfirm: () => void;
}) {
  const { t } = useT("common");
  const descriptionId = useId();
  return (
    <>
      <p id={descriptionId} className="text-body text-muted-foreground">
        {t(($) => $.channel_bind.confirm_description, { platform })}
      </p>
      <Button type="button" size="sm" aria-describedby={descriptionId} onClick={onConfirm}>
        {t(($) => $.channel_bind.confirm_button, { platform })}
      </Button>
    </>
  );
}
