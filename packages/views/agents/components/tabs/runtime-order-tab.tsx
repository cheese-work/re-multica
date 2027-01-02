"use client";

import { useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  closestCenter,
  DndContext,
  KeyboardSensor,
  PointerSensor,
  useSensor,
  useSensors,
  type DragEndEvent,
} from "@dnd-kit/core";
import {
  arrayMove,
  SortableContext,
  sortableKeyboardCoordinates,
  verticalListSortingStrategy,
} from "@dnd-kit/sortable";
import { toast } from "sonner";
import {
  agentRuntimeSettings,
  newRuntimeOrderEntry,
  runtimeOrderOptions,
  startedRuntimeOrder,
  useSaveRuntimeOrder,
  type RuntimeOrderEntry,
} from "@multica/core/agents/runtime-order";
import { useWorkspaceId } from "@multica/core/hooks";
import type { Agent, AgentRuntime, MemberWithUser } from "@multica/core/types";
import { Button } from "@multica/ui/components/ui/button";
import { isDesktopShell } from "../../../platform/local-directory";
import { buildRuntimeMachines, type RuntimeMachine } from "../../../runtimes/components/runtime-machines";
import { DaemonWarnings, useDaemonLabel } from "../../../runtimes/components/sandbox-reading";
import { HelpPopover } from "../../../common/help-popover";
import { useT } from "../../../i18n";
import {
  SettingsCard,
  SettingsSection,
} from "../../../settings/components/settings-layout";
import { runtimeNames, runtimeRow, toolOn } from "../agent-runtime-place";
import { RuntimePicker } from "../inspector/runtime-picker";
import { RuntimeOrderEntryDialog } from "./runtime-order-entry-dialog";
import { RuntimeOrderRow } from "./runtime-order-row";
import { RuntimeOrderStatus } from "./runtime-order-status";
import { RuntimeOrderSwitch } from "./runtime-order-switch";

/** The server refuses longer lists. */
const MAX_ENTRIES = 10;

/**
 * The runtimes an agent may use, best first. Edits stay local until saved, so a
 * half-finished order never moves the agent.
 */
export function RuntimeOrderTab({
  agent,
  runtimes,
  members,
  currentUserId,
  onDirtyChange,
}: {
  agent: Agent;
  runtimes: AgentRuntime[];
  members: MemberWithUser[];
  currentUserId: string | null;
  onDirtyChange: (dirty: boolean) => void;
}) {
  const { t } = useT("agents");
  const wsId = useWorkspaceId();
  const { data: order, isError } = useQuery(runtimeOrderOptions(wsId, agent.id));
  const save = useSaveRuntimeOrder(agent.id);
  // `null` = no edits; the list then follows the server.
  const [draft, setDraft] = useState<RuntimeOrderEntry[] | null>(null);
  const [editing, setEditing] = useState<string | null>(null);
  useEffect(() => onDirtyChange(draft !== null), [draft, onDirtyChange]);
  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 4 } }),
    useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }),
  );
  const names = useMemo(() => runtimeNames(runtimes, !isDesktopShell()), [runtimes]);
  const daemonLabel = useDaemonLabel();
  const labelOf = (id: string | null) => {
    const name = id ? names.get(id) : undefined;
    return name ? toolOn(name) : t(($) => $.runtime_order.unknown_runtime);
  };

  if (isError && !order) {
    return <p className="text-body text-muted-foreground">{t(($) => $.runtime_order.load_failed)}</p>;
  }
  if (!order) return null;

  // The loaded list can be older than the agent, whose own settings apply to the
  // runtime in use until they are edited here.
  const entries = (draft ?? order.entries).map((entry: RuntimeOrderEntry) =>
    entry.runtime_id === agent.runtime_id && entry.keep_settings !== false ? { ...entry, ...agentRuntimeSettings(agent) } : entry,
  );
  const daemonsByHost = new Map<string, RuntimeMachine[]>();
  for (const daemon of buildRuntimeMachines(runtimes, { now: Date.now() })) {
    const host = names.get(daemon.runtimes[0]!.id)?.machineId;
    if (!host?.startsWith("host:")) continue;
    const daemons = daemonsByHost.get(host) ?? [];
    daemons.push(daemon);
    daemonsByHost.set(host, daemons);
  }
  const listed = new Set(entries.map((entry) => entry.runtime_id));
  const addable = runtimes.filter((r) => !listed.has(r.id) && r.provider !== "qoder_cloud");
  const edited = entries.find((entry) => entry.runtime_id === editing);
  const role = members.find((m) => m.user_id === currentUserId)?.role;
  const missingCurrent = entries.length > 0 && !listed.has(agent.runtime_id);

  const add = (runtimeId: string) => {
    // The runtime in use brings the agent's settings; blank ones would clear them.
    setDraft(
      runtimeId === agent.runtime_id
        ? [...entries, ...startedRuntimeOrder(agent, [])]
        : [...startedRuntimeOrder(agent, entries), newRuntimeOrderEntry(runtimeId, { keep_settings: true })],
    );
  };
  const handleDragEnd = ({ active, over }: DragEndEvent) => {
    if (!over || active.id === over.id) return;
    const at = (id: unknown) => entries.findIndex((entry) => entry.runtime_id === id);
    setDraft(arrayMove(entries, at(active.id), at(over.id)));
  };
  const submit = () => {
    void save.mutateAsync(entries).then(
      () => {
        setDraft(null);
        toast.success(t(($) => $.runtime_order.saved));
      },
      (err: unknown) =>
        toast.error(err instanceof Error && err.message ? err.message : t(($) => $.runtime_order.save_failed)),
    );
  };

  return (
    <div className="space-y-6">
      <RuntimeOrderStatus order={order} labelOf={labelOf} />
      <RuntimeOrderSwitch enabled={order.enabled} canManage={role === "owner" || role === "admin"} />
      <SettingsSection
        title={
          <span className="flex items-center gap-1">
            {t(($) => $.runtime_order.list_title)}
            <HelpPopover label={t(($) => $.runtime_order.help_label)}>
              <p>{t(($) => $.runtime_order.help_what)}</p>
              <p>{t(($) => $.runtime_order.help_when)}</p>
              <p>{t(($) => $.runtime_order.help_running)}</p>
              <p>{t(($) => $.runtime_order.help_folder)}</p>
            </HelpPopover>
          </span>
        }
      >
        <SettingsCard>
          {entries.length === 0 && (
            <p className="px-4 py-3 text-body text-muted-foreground">{t(($) => $.runtime_order.empty)}</p>
          )}
          <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={handleDragEnd}>
            <SortableContext items={entries.map((entry) => entry.runtime_id)} strategy={verticalListSortingStrategy}>
              {entries.map((entry, index) => {
                const name = names.get(entry.runtime_id);
                const label = labelOf(entry.runtime_id);
                const daemons = name && daemonsByHost.get(name.machineId);
                const daemon = name && daemons
                  ? daemonLabel(name.runtime, daemons.length === 1 ? name.short : undefined)
                  : undefined;
                const daemonDetail = daemon !== name?.short ? daemon : undefined;
                const row = runtimeRow(names, entry.runtime_id);
                return (
                  <RuntimeOrderRow
                    key={entry.runtime_id}
                    entry={entry}
                    position={index + 1}
                    label={label}
                    title={daemons ? label : row?.title ?? label}
                    detail={(daemons ? daemonDetail : row?.detail) ?? null}
                    runtime={daemons ? name?.runtime : undefined}
                    daemonLabel={daemonDetail}
                    warnings={daemons && <DaemonWarnings daemons={daemons} />}
                    onMoveUp={index > 0 ? () => setDraft(arrayMove(entries, index, index - 1)) : undefined}
                    onMoveDown={index < entries.length - 1 ? () => setDraft(arrayMove(entries, index, index + 1)) : undefined}
                    current={entry.runtime_id === agent.runtime_id}
                    // The runtime in use may go only when the whole list goes.
                    lockedReason={
                      entry.runtime_id === agent.runtime_id && entries.length > 1
                        ? t(($) => $.runtime_order.remove_current_locked)
                        : null
                    }
                    disabled={save.isPending}
                    onEdit={() => setEditing(entry.runtime_id)}
                    onRemove={() => setDraft(entries.filter((e) => e !== entry))}
                  />
                );
              })}
            </SortableContext>
          </DndContext>
        </SettingsCard>
        {entries.length >= MAX_ENTRIES || addable.length === 0 ? (
          <p className="text-caption text-muted-foreground">
            {entries.length >= MAX_ENTRIES
              ? t(($) => $.runtime_order.add_limit, { max: MAX_ENTRIES })
              : t(($) => $.runtime_order.add_none)}
          </p>
        ) : (
          <RuntimePicker
            variant="field"
            allowOffline
            showLabel={false}
            placeholder={t(($) => $.runtime_order.add)}
            value=""
            runtimes={addable}
            members={members}
            currentUserId={currentUserId}
            canEdit={!save.isPending}
            onChange={add}
          />
        )}
      </SettingsSection>
      <div className="flex flex-wrap items-center gap-2">
        <Button size="sm" disabled={save.isPending || missingCurrent || (draft === null && !order.held)} onClick={submit}>
          {draft === null && order.held ? t(($) => $.runtime_order.resume) : t(($) => $.runtime_order.save)}
        </Button>
        {draft !== null && (
          <Button size="sm" variant="outline" disabled={save.isPending} onClick={() => setDraft(null)}>
            {t(($) => $.runtime_order.discard)}
          </Button>
        )}
        <p className="text-caption text-muted-foreground">
          {missingCurrent
            ? t(($) => $.runtime_order.missing_current, { name: labelOf(agent.runtime_id) })
            : draft?.length === 0
              ? t(($) => $.runtime_order.clear_effect, { name: labelOf(agent.runtime_id) })
              : null}
        </p>
      </div>
      {edited && (
        <RuntimeOrderEntryDialog
          key={edited.runtime_id}
          agent={agent}
          entry={edited}
          label={labelOf(edited.runtime_id)}
          runtimes={runtimes}
          currentUserId={currentUserId}
          onChange={(next) => setDraft(entries.map((e) => (e === edited ? { ...next, keep_settings: false } : e)))}
          onClose={() => setEditing(null)}
        />
      )}
    </div>
  );
}
