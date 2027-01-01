"use client";

import { claimWorkload } from "./claim-status";
import { MachineClaimWarnings } from "./claim-warnings";
import {
  useEffect,
  useMemo,
  useState,
  type ReactElement,
  type ReactNode,
} from "react";
import {
  Check,
  ChevronRight,
  XIcon,
  Download,
  ExternalLink,
  Laptop,
  Loader2,
  Plus,
  Server,
  SquareTerminal,
} from "@multica/ui/icons";
import { useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import { useAuthStore } from "@multica/core/auth";
import { useWorkspaceId } from "@multica/core/hooks";
import {
  memberNeedsMikaSetup,
  useBootstrapMika,
} from "@multica/core/onboarding";
import { MIKA_PLACEHOLDER_EMOJI } from "../../onboarding/components/mika-intro";
import {
  useRequiredWorkspaceSlug,
  useWorkspacePaths,
} from "@multica/core/paths";
import { agentTaskSnapshotOptions } from "@multica/core/agents";
import { agentsBackedUpBy } from "@multica/core/agents/runtime-order";
import { chatSessionsOptions } from "@multica/core/chat/queries";
import { runtimeProfileListOptions } from "@multica/core/runtimes";
import { HostReadings, useHostMetrics } from "./host-metrics";
import { DaemonWarnings, SandboxReadings, useDaemonLabel } from "./sandbox-reading";
import { daemonSlotsRefetchInterval, runtimeListWithSlotsOptions } from "@multica/core/runtimes/queries";
import {
  agentListOptions,
  memberListOptions,
} from "@multica/core/workspace/queries";
import type { AgentRuntime, MemberWithUser } from "@multica/core/types";
import type { QoderConnection } from "@multica/core/runtimes/qoder";
import { Badge } from "@multica/ui/components/ui/badge";
import { Progress } from "@multica/ui/components/ui/progress";
import { Button, buttonVariants } from "@multica/ui/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogClose,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@multica/ui/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@multica/ui/components/ui/dropdown-menu";
import {
  MikaRuntimeChoice,
  type MikaRuntimeSelection,
} from "./mika-runtime-choice";
import {
  CollectionCreateButton,
  CollectionNoMatches,
  CollectionPageHeader,
  CollectionScopeItems,
} from "../../layout/collection-page";
import {
  CollectionEmptyValue,
  CollectionList,
  CollectionNameCell,
  CollectionRowMenu,
  CollectionTag,
  type CollectionColumn,
  type CollectionGroup,
} from "../../layout/collection-list";
import { cn } from "@multica/ui/lib/utils";
import {
  AppLink,
  useIntentNavigate,
  useNavigation,
} from "../../navigation";
import { isDesktopShell } from "../../platform/local-directory";
import { useRestoredScrollRef } from "../../platform/scroll-restoration";
import { getMikaOnboarding, pickContentLang } from "../../onboarding/templates";
import { qoderOptions } from "@multica/core/runtimes/qoder";
import { QODER_RUNTIME_LOCATOR } from "./qoder-detail-page";
import { RemoteRuntimeDialog } from "./remote-runtime-dialog";
import { ConnectRemoteDialog } from "./connect-remote-dialog";
import { ProviderLogo } from "./provider-logo";
import { MachinePauseSection } from "./machine-pause-section";
import { RenameMachineDialog } from "./rename-machine-dialog";
import { RuntimeConcurrencyField } from "./runtime-concurrency-field";
import { DaemonSlotsCell, machineSlotsRuntime } from "./runtime-daemon-slots";
import { RuntimeList, buildWorkloadIndex } from "./runtime-list";
import { RuntimesIntro } from "./runtimes-intro";
import {
  isPendingCustomRuntime,
  pendingRuntimeFromProfile,
} from "./pending-runtime";
import {
  buildRuntimeMachines,
  runtimeRowLabel,
  sharedCustomName,
  runtimeMachineId,
  type RuntimeMachine,
} from "./runtime-machines";
import { MachineMirrorBadge } from "./mirror-status";
import {
  HealthIcon,
  ProviderIconStack,
  machineIcon,
  useHealthLabel,
} from "./shared";
import { useT, useTimeAgo } from "../../i18n";

export interface RuntimesPageProps {
  /** Desktop-only daemon id used to identify this device. */
  localDaemonId?: string | null;
  /** Desktop-only friendly device name for the local daemon. */
  localMachineName?: string | null;
  /** Keep the local device visible even before its first runtime registers. */
  hasLocalMachine?: boolean;
  /** Desktop is matching the local device to its registered runtimes. */
  identityLoading?: boolean;
  /** The bundled daemon is starting but has not registered yet. */
  bootstrapping?: boolean;
}

type StatusFilter = "all" | "online" | "offline";
const STATUS_FILTERS: StatusFilter[] = ["all", "online", "offline"];

const COMING_SOON_SERVICES = [
  { provider: "cursor", name: "Cursor Cloud Agents", vendor: "Cursor" },
  { provider: "claude", name: "Claude Managed Agents", vendor: "Anthropic" },
];

type RuntimeRow =
  | { kind: "machine"; id: string; machine: RuntimeMachine; agentCount: number; backupCount: number; daemons?: RuntimeMachine[]; daemon?: boolean; expanded?: boolean }
  | { kind: "qoder"; id: string; connection: QoderConnection; agentCount: number }
  | { kind: "coming-soon"; id: string; provider: string; name: string; vendor: string }
  | {
      kind: "action";
      id: string;
      icon: typeof Server;
      title: string;
      description: string;
      action: ReactNode;
    };

type QoderStatus = "stopped" | "online" | "error" | "offline" | "starting";

function useNowTick(intervalMs = 30_000): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), intervalMs);
    return () => clearInterval(id);
  }, [intervalMs]);
  return now;
}

function qoderIsOnline(connection: QoderConnection): boolean {
  return (
    connection.configured &&
    connection.enabled &&
    connection.status === "online"
  );
}

function qoderStatus(connection: QoderConnection): QoderStatus {
  if (!connection.enabled) return "stopped";
  if (connection.status === "online") return "online";
  if (connection.status === "error") return "error";
  if (connection.status === "offline") return "offline";
  return "starting";
}

const QODER_DOT: Record<QoderStatus, string> = {
  online: "bg-success",
  error: "bg-destructive",
  starting: "bg-warning",
  offline: "bg-muted-foreground/40",
  stopped: "bg-muted-foreground/40",
};

export function RuntimesPage({
  localDaemonId,
  localMachineName,
  hasLocalMachine,
  identityLoading,
  bootstrapping,
}: RuntimesPageProps = {}) {
  const { t } = useT("runtimes");
  const isAuthLoading = useAuthStore((state) => state.isLoading);
  const currentUserId = useAuthStore((state) => state.user?.id);
  const wsId = useWorkspaceId();
  const paths = useWorkspacePaths();
  const { data: qoderConnection, isLoading: qoderLoading } = useQuery(qoderOptions(wsId));
  const navigation = useNavigation();
  const [qoderDialogOpen, setQoderDialogOpen] = useState(false);
  const [showConnectDialog, setShowConnectDialog] = useState(false);
  const [statusFilter, setStatusFilter] = useState<StatusFilter>("all");
  const [expanded, setExpanded] = useState<string | null>(null);
  const restoreScrollRef = useRestoredScrollRef("runtimes");

  const { data: runtimes = [], isLoading: runtimesLoading } = useQuery(
    {
    ...runtimeListWithSlotsOptions(wsId),
    refetchInterval: (query) => daemonSlotsRefetchInterval(query.state.data) || 30_000,
  },
  );
  const { data: runtimeProfiles = [], isLoading: profilesLoading } = useQuery(
    runtimeProfileListOptions(wsId),
  );
  const { data: agents = [], isLoading: agentsLoading } = useQuery(
    agentListOptions(wsId),
  );
  const { data: members = [] } = useQuery(memberListOptions(wsId));
  const { data: snapshot = [] } = useQuery(agentTaskSnapshotOptions(wsId));
  const claimLoad = useMemo(() => claimWorkload(snapshot), [snapshot]);
  // The Mika entrypoint is per member, not per workspace: the agent alone does
  // not say whether *this* member's conversation was ever opened and kicked
  // off. See memberNeedsMikaSetup.
  const { data: chatSessions = [], isLoading: chatSessionsLoading } = useQuery(
    chatSessionsOptions(wsId),
  );

  const workloadIndex = useMemo(
    () => buildWorkloadIndex(agents, snapshot),
    [agents, snapshot],
  );
  const agentCountByRuntime = useMemo(() => {
    const counts = new Map<string, number>();
    for (const agent of agents) {
      if (!agent.runtime_id || agent.archived_at) continue;
      counts.set(agent.runtime_id, (counts.get(agent.runtime_id) ?? 0) + 1);
    }
    return counts;
  }, [agents]);
  const now = useNowTick();
  const machines = useMemo(
    () =>
      buildRuntimeMachines(runtimes, {
        now,
        groupByHost: !hasLocalMachine && !isDesktopShell(),
        localDaemonId,
        localMachineName,
        currentUserId,
        workloadByRuntimeId: workloadIndex,
        ensureLocalMachine: hasLocalMachine,
      }),
    [
      runtimes,
      now,
      localDaemonId,
      localMachineName,
      currentUserId,
      workloadIndex,
      hasLocalMachine,
    ],
  );
  const orphanProfileRuntimes = useMemo(() => {
    if (machines.some((machine) => machine.mode === "local")) return [];
    return runtimeProfiles.map((profile) => {
      const createdAt = Date.parse(profile.created_at);
      return pendingRuntimeFromProfile({
        profile,
        createdAt: Number.isFinite(createdAt) ? createdAt : 0,
        fallbackMachineName: "Unassigned",
      });
    });
  }, [machines, runtimeProfiles]);

  // The header, toolbar and column headers render through loading; only the
  // rows wait, so nothing above them moves when the list lands.
  const listLoading = isAuthLoading || runtimesLoading || profilesLoading || !!identityLoading;

  const isDesktop = hasLocalMachine === true;
  const isWeb = !isDesktop && !isDesktopShell();
  const hostPoints = useHostMetrics(wsId, isWeb);
  const qoder = qoderConnection ?? null;
  const qoderHref = paths.runtimeDetail(QODER_RUNTIME_LOCATOR);
  // Qoder's runtime registers like a machine, but it is listed once, as a
  // cloud service — never as a machine, even when this server cannot run
  // Qoder and the cloud row is hidden.
  const machineList = machines.filter(
    (machine) =>
      !(
        machine.runtimes.length > 0 &&
        machine.runtimes.every((runtime) => runtime.provider === "qoder_cloud")
      ),
  );
  const qoderAgentCount = agents.filter(
    (agent) =>
      !agent.archived_at &&
      runtimes.some(
        (runtime) =>
          runtime.id === agent.runtime_id && runtime.provider === "qoder_cloud",
      ),
  ).length;
  const localMachine = machineList.find((machine) => machine.isCurrent);

  const filtering = statusFilter !== "all";
  const matchesStatus = (online: boolean) =>
    statusFilter === "all" || (statusFilter === "online") === online;

  const visibleMachines = machineList.filter((machine) =>
    matchesStatus(machine.health === "online"),
  );
  const qoderConfigured = qoder?.configured === true;
  const showQoderRow =
    qoder !== null &&
    (statusFilter === "all" ||
      (qoderConfigured && matchesStatus(qoderIsOnline(qoder))));
  const visibleComingSoon = statusFilter === "all" ? COMING_SOON_SERVICES : [];
  const showThisComputerRow =
    !filtering && !isDesktop && machineList.length === 0;
  const showAddMachineRow = !filtering && machineList.length === 0;
  // Machine rows can render immediately, but the footer belongs below
  // the cloud rows even when their request settles last.
  const rowsReady = !listLoading && !qoderLoading;
  const showIntro =
    rowsReady &&
    !filtering &&
    !isDesktop &&
    machineList.length === 0 &&
    !qoderConfigured &&
    orphanProfileRuntimes.length === 0;
  const nothingMatches =
    filtering &&
    visibleMachines.length === 0 &&
    !showQoderRow &&
    visibleComingSoon.length === 0;

  const configuredCloudCount = qoderConfigured ? 1 : 0;
  const totalCount = machineList.length + configuredCloudCount;
  const onlineCount =
    machineList.filter((machine) => machine.health === "online").length +
    (qoder && qoderIsOnline(qoder) ? 1 : 0);
  const statusCounts: Record<StatusFilter, number> = {
    all: totalCount,
    online: onlineCount,
    offline: totalCount - onlineCount,
  };

  const scopeLabels: Record<StatusFilter, string> = {
    all: t(($) => $.page.filters.all),
    online: t(($) => $.page.filters.online),
    offline: t(($) => $.page.filters.offline),
  };

  const openQoder = () =>
    qoderConfigured ? navigation.push(qoderHref) : setQoderDialogOpen(true);
  const addMenuProps = {
    isDesktop,
    localMachineName: localMachineName ?? localMachine?.title ?? null,
    qoder,
    onAddMachine: () => setShowConnectDialog(true),
    onQoder: openQoder,
  };

  const showSlots = isWeb || visibleMachines.some((machine) => machineSlotsRuntime(machine.runtimes));
  const columns = useMemo<CollectionColumn<RuntimeRow>[]>(
    () => [
      {
        key: "name",
        header: t(($) => $.page.columns.name),
        className: "@max-2xl:group-[.runtime-machine-row]/row:col-span-2",
        cell: (row) => (
          <RuntimeNameCell
            row={row}
            claimLoad={claimLoad}
            isWeb={isWeb}
            currentUserId={currentUserId ?? null}
            members={members}
            hostPoints={hostPoints}
            now={now}
            onToggle={() => setExpanded((current) => current === row.id ? null : row.id)}
            onConnectQoder={() => setQoderDialogOpen(true)}
          />
        ),
      },
      {
        key: "harness",
        header: isWeb ? t(($) => $.page.columns.clis) : t(($) => $.page.columns.harness),
        width: 112,
        cell: (row) =>
          row.kind === "machine" ? (
            <ProviderIconStack providers={row.machine.providerNames} />
          ) : row.kind === "qoder" ? (
            <CollectionEmptyValue />
          ) : null,
      },
      {
        key: "agents",
        header: t(($) => $.page.columns.agents),
        width: 56,
        align: "end",
        className: "tabular-nums",
        cell: (row) =>
          row.kind === "machine" || (row.kind === "qoder" && row.connection.configured)
            ? (
              <>
                {row.agentCount}
                {row.kind === "machine" && row.backupCount > 0 && (
                  <span className="pl-1 text-caption text-muted-foreground" title={t(($) => $.list.backup_count, { count: row.backupCount })}>
                    +{row.backupCount}
                  </span>
                )}
              </>
            )
            : row.kind === "qoder"
              ? <CollectionEmptyValue />
              : null,
      },
      ...(isWeb ? (["running", "queued"] as const).map((key) => ({
        key,
        header: t(($) => $.page.columns[key]),
        width: 72,
        cell: (row: RuntimeRow) => row.kind === "machine"
          ? (key === "running" ? row.machine.runningCount : row.machine.queuedCount)
          : row.kind === "qoder" && row.connection.configured
            ? (key === "running" ? row.connection.activeRuns : row.connection.queuedRuns) : null,
      })) : [{
        key: "workload",
        header: t(($) => $.page.columns.workload),
        width: 112,
        cell: (row: RuntimeRow) => <RuntimeWorkloadCell row={row} />,
      }]),
      ...(showSlots
        ? [
            {
              key: "slots",
              header: isWeb ? t(($) => $.page.columns.slots) : t(($) => $.list.col_slots),
              width: 128,
              cell: (row: RuntimeRow) => {
                if (row.kind === "qoder") return <CollectionEmptyValue />;
                if (row.kind !== "machine") return null;
                if (row.daemons) return <SlotsSummary daemons={row.daemons} />;
                const runtime = machineSlotsRuntime(row.machine.runtimes);
                return runtime ? <DaemonSlotsCell runtime={runtime} /> : <CollectionEmptyValue />;
              },
            },
          ]
        : []),
      {
        key: "status",
        header: t(($) => $.page.columns.status),
        width: isWeb ? 100 : 120,
        core: true,
        className: "@max-2xl:group-[.runtime-machine-row]/row:col-start-2 @max-2xl:group-[.runtime-machine-row]/row:col-span-2 @max-2xl:group-[.runtime-machine-row]/row:row-start-2",
        cell: (row) => <RuntimeStatusCell row={row} bootstrapping={bootstrapping} />,
      },
    ],
    [t, currentUserId, members, bootstrapping, showSlots, isWeb, hostPoints, now, claimLoad],
  );

  const machineRow = (machine: RuntimeMachine): Extract<RuntimeRow, { kind: "machine" }> => ({
    kind: "machine",
    id: machine.id,
    machine,
    // Agents that run elsewhere and keep a runtime of this machine as backup.
    backupCount: new Set(machine.runtimes
      .flatMap((runtime) => agentsBackedUpBy(agents, runtime.id))
      .filter((agent) => !machine.runtimes.some((runtime) => runtime.id === agent.runtime_id))
      .map((agent) => agent.id)).size,
    agentCount: machine.runtimes.reduce(
      (sum, runtime) => sum + (agentCountByRuntime.get(runtime.id) ?? 0),
      0,
    ),
  });
  const machineRows: RuntimeRow[] = visibleMachines.flatMap((machine) => {
    const row = machineRow(machine);
    if (!machine.id.startsWith("host:")) return [row];
    const daemons = buildRuntimeMachines(machine.runtimes, { now, workloadByRuntimeId: workloadIndex });
    if (daemons.length < 2) return [row];
    row.daemons = daemons;
    row.expanded = expanded === row.id;
    return row.expanded ? [row, ...daemons.map((daemon) => ({ ...machineRow(daemon), daemon: true }))] : [row];
  });
  if (showThisComputerRow) {
    machineRows.push({
      kind: "action",
      id: "action:this-computer",
      icon: Laptop,
      title: t(($) => $.page.rows.this_computer_title),
      description: t(($) => $.page.rows.this_computer_hint),
      action: (
        <a
          href="/download"
          target="_blank"
          rel="noreferrer"
          className={buttonVariants({ variant: "outline", size: "xs" })}
        >
          <Download aria-hidden="true" className="size-3.5" />
          {t(($) => $.page.rows.download_desktop)}
        </a>
      ),
    });
  }
  if (showAddMachineRow) {
    machineRows.push({
      kind: "action",
      id: "action:add-machine",
      icon: SquareTerminal,
      title: t(($) => $.page.rows.add_machine_title),
      description: t(($) => $.page.rows.add_machine_hint),
      action: (
        <Button variant="outline" size="xs" onClick={() => setShowConnectDialog(true)}>
          {t(($) => $.page.rows.view_commands)}
        </Button>
      ),
    });
  }
  const cloudRows: RuntimeRow[] = [];
  if (showQoderRow && qoder) {
    cloudRows.push({
      kind: "qoder",
      id: "qoder",
      connection: qoder,
      agentCount: qoderAgentCount,
    });
  }
  for (const service of qoderLoading ? [] : visibleComingSoon) {
    cloudRows.push({ kind: "coming-soon", id: `soon:${service.provider}`, ...service });
  }
  const groups: CollectionGroup<RuntimeRow>[] = nothingMatches
    ? []
    : [
        {
          key: "machines",
          label: t(($) => $.page.groups.machines.title),
          count: isWeb ? <>{machineList.length} · {t(($) => $.page.groups.machines.daemons, {
            count: new Set(machineList.flatMap((machine) => machine.runtimes.map(runtimeMachineId))).size,
          })}</> : machineList.length,
          rows: machineRows,
        },
        {
          key: "cloud",
          label: t(($) => $.page.groups.cloud.title),
          count: configuredCloudCount,
          rows: cloudRows,
        },
      ];
  const rowHref = (row: RuntimeRow) =>
    row.kind === "machine"
      ? row.daemons ? null : paths.runtimeDetail(daemonLocator(row.machine))
      : row.kind === "qoder" && row.connection.configured
        ? qoderHref
        : null;

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <CollectionPageHeader
        icon={Server}
        title={scopeLabels[statusFilter]}
        menu={
          <CollectionScopeItems
            value={statusFilter}
            onChange={setStatusFilter}
            options={STATUS_FILTERS.map((filter) => ({
              value: filter,
              label: scopeLabels[filter],
              count: statusCounts[filter],
            }))}
          />
        }
        actions={<AddRuntimeMenu {...addMenuProps} trigger={isWeb ? (
          <Button size="sm" variant="outline"><Plus aria-hidden="true" />{t(($) => $.page.add_machine)}</Button>
        ) : undefined} />}
      />

      {showIntro ? (
        <RuntimesIntro
          action={
            <AddRuntimeMenu
              {...addMenuProps}
              align="start"
              trigger={
                <Button>
                  <Plus aria-hidden="true" />
                  {t(($) => $.page.add)}
                </Button>
              }
            />
          }
        />
      ) : (
        <div
          ref={restoreScrollRef}
          data-tab-scroll-root="runtimes"
          className="min-h-0 flex-1 overflow-y-auto"
        >
          <CollectionList
            embedded
            pageShortcuts
            collapsibleGroups
            label={scopeLabels[statusFilter]}
            columns={columns}
            groups={groups}
            loading={listLoading || (machineList.length === 0 && qoderLoading)}
            getRowId={(row) => row.id}
            getRowHref={rowHref}
            getRowClassName={(row) => row.kind === "machine" && !isDesktop
              ? "runtime-machine-row min-h-14 h-auto gap-y-1 py-1" : undefined}
            rowMenu={(row) =>
              (row.kind === "machine" && !row.daemons) ||
              (row.kind === "qoder" && row.connection.configured) ? (
                <RuntimeRowMenu row={row} />
              ) : null
            }
            getRowTitle={(row) =>
              row.kind === "machine"
                ? row.machine.title
                : row.kind === "qoder"
                  ? t(($) => $.qoder.cloud_title)
                  : undefined
            }
            empty={
              <CollectionNoMatches
                title={t(($) => $.page.rows.no_matches)}
                onReset={() => setStatusFilter("all")}
                hasFilters={filtering}
              />
            }
          />
          <div className="flex flex-col gap-6 px-6 pt-6 pb-16 empty:hidden">
            {rowsReady &&
              !agentsLoading &&
              !chatSessionsLoading &&
              memberNeedsMikaSetup(agents, chatSessions) &&
              runtimes.some((runtime) => runtime.provider !== "qoder_cloud") && (
                <MikaSetupCard
                  workspaceId={wsId}
                  runtimes={runtimes.filter(
                    (runtime) => runtime.provider !== "qoder_cloud",
                  )}
                  runtimesLoading={runtimesLoading}
                  currentUserId={currentUserId ?? null}
                />
              )}
            {rowsReady && orphanProfileRuntimes.length > 0 && (
              <OrphanRuntimeProfiles
                runtimes={orphanProfileRuntimes}
                now={now}
              />
            )}
          </div>
        </div>
      )}

      {qoderDialogOpen && (
        <RemoteRuntimeDialog onClose={() => setQoderDialogOpen(false)} />
      )}
      {showConnectDialog && (
        <ConnectRemoteDialog onClose={() => setShowConnectDialog(false)} />
      )}
    </div>
  );
}

function AddRuntimeMenu({
  isDesktop,
  localMachineName,
  qoder,
  onAddMachine,
  onQoder,
  trigger,
  align = "end",
}: {
  isDesktop: boolean;
  localMachineName: string | null;
  qoder: QoderConnection | null;
  onAddMachine: () => void;
  onQoder: () => void;
  trigger?: ReactElement;
  align?: "start" | "end";
}) {
  const { t } = useT("runtimes");
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        render={trigger ?? <CollectionCreateButton label={t(($) => $.page.add)} />}
      />
      <DropdownMenuContent align={align} className="w-80">
        <DropdownMenuGroup>
          <DropdownMenuLabel>{t(($) => $.page.add_menu.machines)}</DropdownMenuLabel>
          {isDesktop ? (
            <AddMenuItem
              icon={<Laptop className="size-4 text-muted-foreground" />}
              title={t(($) => $.page.add_menu.this_computer)}
              description={
                localMachineName
                  ? t(($) => $.page.add_menu.this_computer_connected, {
                      name: localMachineName,
                    })
                  : undefined
              }
              trailing={<Check className="size-4 text-muted-foreground" />}
              disabled
            />
          ) : (
            <AddMenuItem
              icon={<Laptop className="size-4 text-muted-foreground" />}
              title={t(($) => $.page.add_menu.this_computer)}
              description={t(($) => $.page.add_menu.this_computer_download)}
              render={<a href="/download" target="_blank" rel="noreferrer" />}
            />
          )}
          <AddMenuItem
            icon={<SquareTerminal className="size-4 text-muted-foreground" />}
            title={t(($) => $.page.add_menu.other_machine)}
            description={t(($) => $.page.add_menu.other_machine_hint)}
            onClick={onAddMachine}
          />
        </DropdownMenuGroup>
        <DropdownMenuSeparator />
        <DropdownMenuGroup>
          <DropdownMenuLabel>{t(($) => $.page.add_menu.cloud_services)}</DropdownMenuLabel>
          {qoder && (
            <AddMenuItem
              icon={<ProviderLogo provider="qoder_cloud" className="size-4" />}
              title={t(($) => $.qoder.cloud_title)}
              description={
                qoder.configured
                  ? t(($) => $.page.add_menu.qoder_manage_hint)
                  : t(($) => $.page.rows.provided_by, { vendor: "Qoder" })
              }
              trailing={
                qoder.configured ? (
                  <Check className="size-4 text-muted-foreground" />
                ) : undefined
              }
              onClick={onQoder}
            />
          )}
          {COMING_SOON_SERVICES.map((service) => (
            <AddMenuItem
              key={service.provider}
              icon={<ProviderLogo provider={service.provider} className="size-4" />}
              title={service.name}
              description={t(($) => $.page.rows.provided_by, {
                vendor: service.vendor,
              })}
              trailing={
                <Badge variant="secondary" className="shrink-0">
                  {t(($) => $.page.groups.cloud.coming_soon)}
                </Badge>
              }
              disabled
            />
          ))}
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function AddMenuItem({
  icon,
  title,
  description,
  trailing,
  ...props
}: {
  icon: ReactNode;
  title: string;
  description?: string;
  trailing?: ReactNode;
} & Omit<React.ComponentProps<typeof DropdownMenuItem>, "children" | "title">) {
  return (
    <DropdownMenuItem className="gap-2 px-2 py-1.5" {...props}>
      <span className="flex size-7 shrink-0 items-center justify-center rounded-md border bg-background">
        {icon}
      </span>
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="truncate text-body font-medium">{title}</span>
        {description && (
          <span className="truncate text-caption text-muted-foreground">
            {description}
          </span>
        )}
      </span>
      {trailing}
    </DropdownMenuItem>
  );
}

function daemonLocator(machine: RuntimeMachine) {
  const first = machine.runtimes[0];
  return machine.id.startsWith("host:") && first ? runtimeMachineId(first) : machine.id;
}

function SlotsSummary({ daemons }: { daemons: RuntimeMachine[] }) {
  const reports = daemons.flatMap((daemon) => machineSlotsRuntime(daemon.runtimes)?.daemon_slots ?? []);
  const active = reports.reduce((sum, slot) => sum + slot.active, 0);
  const max = reports.reduce((sum, slot) => sum + slot.max, 0);
  if (!reports.length) return <CollectionEmptyValue />;
  return <span className="grid gap-1 font-mono">
    <span>{active} / {max}</span>
    {max > 0 && <Progress aria-hidden="true" value={Math.min(active, max)} max={max} />}
  </span>;
}

function RuntimeNameCell({
  row,
  claimLoad,
  isWeb,
  currentUserId,
  members,
  hostPoints,
  now,
  onConnectQoder,
  onToggle,
}: {
  row: RuntimeRow;
  claimLoad: ReturnType<typeof claimWorkload>;
  isWeb: boolean;
  currentUserId: string | null;
  members: MemberWithUser[];
  hostPoints?: ReturnType<typeof useHostMetrics>;
  now: number;
  onConnectQoder: () => void;
  onToggle: () => void;
}) {
  const { t } = useT("runtimes");
  const daemonLabel = useDaemonLabel();
  const paths = useWorkspacePaths();
  switch (row.kind) {
    case "machine": {
      const { machine } = row;
      const Icon = machineIcon(machine);
      const ownerId = machine.runtimes[0]?.owner_id ?? null;
      const owner =
        ownerId && ownerId === currentUserId
          ? t(($) => $.page.rows.owner_you)
          : (members.find((member) => member.user_id === ownerId)?.name ?? null);
      const first = machine.runtimes[0];
      const title = row.daemon && first ? daemonLabel(first) : machine.title;
      const description = !row.daemon && (
        [machine.deviceSummary, owner].filter((part) => part && part !== title).join(" · ") ||
        (machine.section === "cloud"
          ? t(($) => $.machine.metrics.cloud_worker)
          : t(($) => $.machine.metrics.local_daemon))
      );
      return (
        <div className={cn("flex w-full min-w-0 flex-col", isWeb && "gap-1 @2xl:gap-0")}>
          <CollectionNameCell
            className={row.daemon ? "pl-5" : undefined}
            icon={row.daemons ? (
              <Button variant="ghost" size="icon" className="size-11 shrink-0"
                aria-label={t(($) => $.sandbox.show_daemons, { name: title })} aria-expanded={row.expanded}
                onClick={onToggle}>
                <ChevronRight className={cn("transition-transform duration-200 ease-ui-out motion-reduce:transition-none", row.expanded && "rotate-90")} />
              </Button>
            ) : <Icon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />}
            title={
              <span className="flex min-w-0 items-center gap-x-2">
                <span className={row.daemon ? "whitespace-normal" : "truncate"}>{title}</span>
                {description && <span className="truncate font-normal text-muted-foreground">{description}</span>}
              </span>
            }
            badges={machine.isCurrent ? <CollectionTag>{t(($) => $.machine.this_machine)}</CollectionTag> : undefined}
          />
          <div className={cn(
            isWeb ? "@2xl:ml-6" : "ml-6",
            row.daemons && "@2xl:ml-13",
            row.daemon && "@2xl:ml-11",
          )}>
            <SandboxReadings scope="machine" compact explainUnknown={isWeb}
              entries={machine.runtimes.map((runtime) => ({ runtime }))} />
            {hostPoints && !row.daemon && machine.mode === "local" && (
              <>
                <HostReadings sample={hostPoints.find((point) => point.machine === machine.id)} online={machine.onlineCount > 0} now={now} />
                {row.daemons && <AppLink href={paths.runtimeDetail(daemonLocator(machine))} className="text-caption underline">{t(($) => $.host.history)}</AppLink>}
              </>
            )}
          </div>
          {!row.expanded && <MachineClaimWarnings machine={machine} workload={claimLoad} />}
          {isWeb && (
            <span className="flex flex-wrap gap-x-2 gap-y-1 text-caption text-muted-foreground @2xl:hidden">
              <span className="flex w-full flex-wrap items-center gap-1">{t(($) => $.page.columns.clis)}
                <ProviderIconStack providers={machine.providerNames} />
              </span>
              <span>{t(($) => $.page.columns.agents)} {row.agentCount}</span>
              <span>{t(($) => $.page.columns.running)} {machine.runningCount}</span>
              <span>{t(($) => $.page.columns.queued)} {machine.queuedCount}</span>
              <span className="w-full">{t(($) => $.page.columns.slots)} <SlotsSummary daemons={row.daemons ?? [machine]} /></span>
            </span>
          )}
        </div>
      );
    }
    case "qoder": {
      const { connection } = row;
      const byQoder = t(($) => $.page.rows.provided_by, { vendor: "Qoder" });
      const error =
        connection.configured &&
        qoderStatus(connection) === "error" &&
        connection.lastError;
      return (
        <CollectionNameCell
          icon={<ProviderLogo provider="qoder_cloud" className="size-4 shrink-0" />}
          title={t(($) => $.qoder.cloud_title)}
          description={error || byQoder}
          trailing={
            connection.configured ? undefined : (
              <Button variant="outline" size="xs" onClick={onConnectQoder}>
                {t(($) => $.page.rows.connect)}
              </Button>
            )
          }
        />
      );
    }
    case "coming-soon":
      return (
        <CollectionNameCell
          icon={
            <span className="shrink-0 opacity-60">
              <ProviderLogo provider={row.provider} className="size-4" />
            </span>
          }
          title={row.name}
          description={t(($) => $.page.rows.provided_by, { vendor: row.vendor })}
          muted
        />
      );
    case "action": {
      const Icon = row.icon;
      return (
        <CollectionNameCell
          icon={
            <span className="flex size-5 shrink-0 items-center justify-center rounded-sm border border-dashed text-muted-foreground">
              <Icon aria-hidden="true" className="size-3" />
            </span>
          }
          title={row.title}
          description={row.description}
          trailing={<span className="shrink-0">{row.action}</span>}
        />
      );
    }
  }
}

// Only rows that get a menu may render this: CollectionList treats any
// element passed as `rowMenu` as a menu, so a row that should have none must
// get `null` from the `rowMenu` callback instead.
function RuntimeRowMenu({
  row,
}: {
  row: Extract<RuntimeRow, { kind: "machine" | "qoder" }>;
}) {
  const { t } = useT("runtimes");
  const { t: tCommon } = useT("common");
  const paths = useWorkspacePaths();
  const intentNavigate = useIntentNavigate();
  const [actionsOpen, setActionsOpen] = useState(false);
  const [renameOpen, setRenameOpen] = useState(false);
  const userId = useAuthStore((state) => state.user?.id);
  const wsId = useWorkspaceId();
  const daemonLabel = useDaemonLabel();
  if (row.kind === "qoder") {
    return (
      <CollectionRowMenu label={t(($) => $.list.row_actions_aria)}>
        <DropdownMenuItem
          onClick={() =>
            intentNavigate(
              paths.runtimeDetail(QODER_RUNTIME_LOCATOR),
              "foreground-tab",
              t(($) => $.qoder.cloud_title),
            )
          }
        >
          <ExternalLink aria-hidden="true" className="h-3.5 w-3.5" />
          {tCommon(($) => $.navigation.open_in_new_tab)}
        </DropdownMenuItem>
      </CollectionRowMenu>
    );
  }
  const { machine } = row;
  // Pending custom runtimes have no settings page yet.
  const runtimes = machine.runtimes.filter(
    (runtime) => !isPendingCustomRuntime(runtime),
  );
  const first = runtimes[0];
  const locator = daemonLocator(machine);
  const editable = runtimes.find((runtime) => userId && runtime.owner_id === userId);
  const editableSlots = runtimes.find((runtime) => runtime.owner_id === userId && runtime.status === "online" && runtime.daemon_slots);
  const slotsRuntime = editableSlots ?? (row.daemon ? editable : undefined);
  const dialogTitle = row.daemon && first ? daemonLabel(first) : machine.title;
  return (
    <>
      <CollectionRowMenu label={t(($) => $.list.row_actions_aria)} triggerClassName={row.daemon ? "opacity-100" : undefined}>
        <DropdownMenuItem
          onClick={() =>
            intentNavigate(paths.runtimeDetail(locator), "foreground-tab", machine.title)
          }
        >
          <ExternalLink aria-hidden="true" className="h-3.5 w-3.5" />
          {tCommon(($) => $.navigation.open_in_new_tab)}
        </DropdownMenuItem>
        {editable?.daemon_id && !isDesktopShell() && (
          <DropdownMenuItem onClick={() => setActionsOpen(true)}>
            {t(($) => $.sandbox.daemon_actions)}
          </DropdownMenuItem>
        )}
        {runtimes.length > 0 && (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuGroup>
              <DropdownMenuLabel>{t(($) => $.page.rows.runtime_settings)}</DropdownMenuLabel>
              {runtimes.map((runtime) => (
                <DropdownMenuItem
                  key={runtime.id}
                  render={<AppLink href={paths.runtimeSettings(locator, runtime.id)} />}
                >
                  <ProviderLogo provider={runtime.provider} className="size-3.5 shrink-0" />
                  {runtimeRowLabel(runtime, machine.title)}
                </DropdownMenuItem>
              ))}
            </DropdownMenuGroup>
          </>
        )}
      </CollectionRowMenu>
      <Dialog open={actionsOpen} onOpenChange={(next) => {
        setActionsOpen(next);
        if (!next) setRenameOpen(false);
      }}>
        <DialogContent showCloseButton={false}>
          <DialogHeader className="flex-row items-center justify-between">
            <DialogTitle>{dialogTitle}</DialogTitle>
            <DialogClose render={<Button variant="ghost" size="icon" className="size-11 shrink-0" aria-label={t(($) => $.sandbox.close)} />}>
              <XIcon />
            </DialogClose>
          </DialogHeader>
          <MachinePauseSection wsId={wsId} machineName={dialogTitle} runtimes={runtimes} editableRuntimeId={editable?.id ?? null} daemon={!!row.daemon} />
          {editable && <Button variant="outline" onClick={() => setRenameOpen(true)}>{t(($) => row.daemon ? $.sandbox.rename_daemon : $.machine.rename_dialog.title)}</Button>}
          {slotsRuntime && <RuntimeConcurrencyField runtime={slotsRuntime} target="daemon" canEdit allowOfflineDraft={!!row.daemon} />}
        </DialogContent>
      </Dialog>
      {actionsOpen && editable && (
        <RenameMachineDialog open={renameOpen} onOpenChange={setRenameOpen} wsId={wsId}
          runtimeId={editable.id} currentName={sharedCustomName(runtimes) ?? ""} daemon={!!row.daemon} />
      )}
    </>
  );
}

function WorkloadText({
  running,
  queued,
}: {
  running: number;
  queued: number;
}) {
  const { t } = useT("runtimes");
  if (running + queued === 0) return <>{t(($) => $.machine.metrics.workload_idle)}</>;
  return (
    <span className="truncate tabular-nums text-foreground">
      {t(($) => $.machine.metrics.workload_hint, { running, queued })}
    </span>
  );
}

function RuntimeWorkloadCell({ row }: { row: RuntimeRow }) {
  if (row.kind === "machine") {
    return row.machine.health === "online" ? (
      <WorkloadText running={row.machine.runningCount} queued={row.machine.queuedCount} />
    ) : (
      <CollectionEmptyValue />
    );
  }
  if (row.kind === "qoder") {
    return row.connection.configured && qoderStatus(row.connection) === "online" ? (
      <WorkloadText running={row.connection.activeRuns} queued={row.connection.queuedRuns} />
    ) : (
      <CollectionEmptyValue />
    );
  }
  return null;
}

function RuntimeStatusCell({
  row,
  bootstrapping,
}: {
  row: RuntimeRow;
  bootstrapping?: boolean;
}) {
  const { t } = useT("runtimes");
  const healthLabel = useHealthLabel();
  const timeAgo = useTimeAgo();
  switch (row.kind) {
    case "machine": {
      const { machine } = row;
      if (machine.isCurrent && bootstrapping && machine.runtimes.length === 0) {
        return (
          <>
            <Loader2 aria-hidden="true" className="size-3 shrink-0 animate-spin motion-reduce:animate-none" />
            <span className="truncate">{t(($) => $.page.bootstrapping.title)}</span>
          </>
        );
      }
      const online = machine.health === "online";
      if (row.daemons?.some((daemon) => daemon.health !== "online" || daemon.paused)) {
        return <DaemonWarnings daemons={row.daemons} />;
      }
      const label = (
        <span className={cn(machine.paused ? "whitespace-normal" : "truncate", online && "text-foreground")}>
          {healthLabel(machine.health)}
          {!online && machine.lastSeenAt ? ` · ${timeAgo(machine.lastSeenAt)}` : ""}
          {machine.paused ? ` · ${t(($) => $.machine.pause.badge)}` : ""}
        </span>
      );
      return (
        <>
          <HealthIcon health={machine.health} />
          {online && !machine.paused ? <MachineMirrorBadge machine={machine} fallback={label} /> : label}
        </>
      );
    }
    case "qoder": {
      if (!row.connection.configured) {
        return (
          <Badge variant="secondary">
            {t(($) => $.page.rows.not_connected)}
          </Badge>
        );
      }
      const status = qoderStatus(row.connection);
      return (
        <>
          <span aria-hidden="true" className={cn("size-1.5 shrink-0 rounded-full", QODER_DOT[status])} />
          <span
            className={cn(
              "truncate",
              status === "online" && "text-foreground",
              status === "error" && "text-destructive",
            )}
          >
            {t(($) => $.qoder[status])}
          </span>
        </>
      );
    }
    case "coming-soon":
      return <Badge variant="secondary">{t(($) => $.page.groups.cloud.coming_soon)}</Badge>;
    case "action":
      return null;
  }
}

/**
 * Entry point for creating Mika once a runtime exists.
 *
 * The action opens a picker rather than provisioning straight away. It used to
 * take `runtimes.find(online) ?? runtimes[0]` and create Mika on it silently —
 * but one machine commonly exposes every agent CLI it has installed (nine, on
 * the box this was reported from), so "the first online one" is arbitrary and
 * could well be a CLI the member never intended to run their Chief of Staff
 * on. Onboarding already makes this an explicit choice; this is the same
 * decision reached from a different entry point, so it asks the same way and
 * reuses the same two controls.
 */
function MikaSetupCard({
  workspaceId,
  runtimes,
  runtimesLoading,
  currentUserId,
}: {
  workspaceId: string;
  runtimes: AgentRuntime[];
  runtimesLoading?: boolean;
  currentUserId: string | null;
}) {
  const { t, i18n } = useT("runtimes");
  const navigation = useNavigation();
  const paths = useWorkspacePaths();
  const wsSlug = useRequiredWorkspaceSlug();
  const bootstrapMika = useBootstrapMika(workspaceId);

  const [open, setOpen] = useState(false);
  // Seeded with the old heuristic so the dialog opens on a sensible default;
  // the point is that it is now visible and changeable, not that it is unset.
  const defaultRuntimeId =
    runtimes.find((runtime) => runtime.status === "online")?.id ??
    runtimes[0]?.id ??
    "";
  const [choice, setChoice] = useState<MikaRuntimeSelection | null>(null);

  const value: MikaRuntimeSelection = choice ?? {
    runtimeId: defaultRuntimeId,
    model: "",
  };
  const runtimeId = value.runtimeId;

  const handleStart = async () => {
    if (!runtimeId || bootstrapMika.isPending) return;
    const lang = pickContentLang(i18n.language);
    try {
      const result = await bootstrapMika.mutateAsync({
        workspaceSlug: wsSlug,
        runtimeId,
        model: value.model || undefined,
        ...getMikaOnboarding(lang),
      });
      setOpen(false);
      navigation.push(paths.chatSession(result.chatSession.id));
    } catch (error) {
      toast.error(
        error instanceof Error ? error.message : t(($) => $.mika_setup.failed),
      );
    }
  };

  return (
    <>
      <div className="flex flex-col gap-4 rounded-xl border bg-card p-5 sm:flex-row sm:items-center">
        <span
          role="img"
          aria-label={t(($) => $.mika_setup.title)}
          className="flex size-10 shrink-0 select-none items-center justify-center rounded-full bg-muted text-title-lg leading-none"
        >
          {MIKA_PLACEHOLDER_EMOJI}
        </span>
        <div className="min-w-0 flex-1">
          <h2 className="text-body font-semibold">
            {t(($) => $.mika_setup.title)}
          </h2>
          <p className="mt-1 text-body leading-relaxed text-muted-foreground">
            {t(($) => $.mika_setup.description)}
          </p>
        </div>
        <Button className="shrink-0" onClick={() => setOpen(true)}>
          {t(($) => $.mika_setup.action)}
        </Button>
      </div>

      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="sm:max-w-[480px]">
          <DialogHeader>
            <DialogTitle>{t(($) => $.mika_setup.dialog_title)}</DialogTitle>
          </DialogHeader>

          <MikaRuntimeChoice
            runtimes={runtimes}
            runtimesLoading={runtimesLoading}
            currentUserId={currentUserId}
            value={value}
            onChange={setChoice}
            disabled={bootstrapMika.isPending}
          />

          <DialogFooter>
            <Button
              variant="ghost"
              onClick={() => setOpen(false)}
              disabled={bootstrapMika.isPending}
            >
              {t(($) => $.mika_setup.cancel)}
            </Button>
            <Button
              onClick={handleStart}
              disabled={!runtimeId || bootstrapMika.isPending}
            >
              {bootstrapMika.isPending && (
                <Loader2 aria-hidden className="size-4 animate-spin motion-reduce:animate-none" />
              )}
              {t(($) => $.mika_setup.action)}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}

function OrphanRuntimeProfiles({
  runtimes,
  now,
}: {
  runtimes: ReturnType<typeof pendingRuntimeFromProfile>[];
  now: number;
}) {
  const { t } = useT("runtimes");
  return (
    <section>
      <div className="mb-3">
        <h2 className="text-body font-semibold">
          {t(($) => $.profiles.unassigned_title)}
        </h2>
        <p className="mt-1 text-caption text-muted-foreground">
          {t(($) => $.profiles.unassigned_description)}
        </p>
      </div>
      <RuntimeList runtimes={runtimes} now={now} />
    </section>
  );
}

export default RuntimesPage;
