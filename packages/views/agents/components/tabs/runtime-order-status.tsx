"use client";

import type { RuntimeOrder } from "@multica/core/agents/runtime-order";
import { useT, useTimeAgo } from "../../../i18n";
import { SettingsInfoNote } from "../../../settings/components/settings-layout";

/** Whether moves happen, why they are held, and the last one. */
export function RuntimeOrderStatus({
  order,
  labelOf,
}: {
  order: RuntimeOrder;
  labelOf: (id: string | null) => string;
}) {
  const { t } = useT("agents");
  const timeAgo = useTimeAgo();
  const move = order.last_move;
  const automatic = move && move.reason !== "manual" && move.reason !== "order_saved";
  if (order.entries.length === 0 && !automatic) return null;
  const names = move && { from: labelOf(move.from_runtime_id), to: labelOf(move.to_runtime_id) };
  return (
    <SettingsInfoNote>
      <p>
        {order.held
          ? t(($) => $.runtime_order.state_held)
          : order.enabled
            ? t(($) => $.runtime_order.state_on)
            : t(($) => $.runtime_order.state_off)}
      </p>
      {automatic && names && (
        <p>
          {move.applied
            ? t(($) => $.runtime_order.last_move, names)
            : t(($) => $.runtime_order.last_move_logged, names)}{" "}
          {t(($) => $.runtime_order.reason[move.reason as "offline"], { defaultValue: "", from: names.from, to: names.to })}{" "}
          {move.created_at && timeAgo(move.created_at)}
        </p>
      )}
    </SettingsInfoNote>
  );
}
