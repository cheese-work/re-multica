"use client";

import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useCurrentWorkspace } from "@multica/core/paths";
import { useCurrentMember } from "@multica/core/permissions";
import { Button } from "@multica/ui/components/ui/button";
import { Input } from "@multica/ui/components/ui/input";
import { Label } from "@multica/ui/components/ui/label";
import { useT } from "../../i18n";
import { SettingsCard, SettingsReadOnlyNotice, SettingsTab } from "./settings-layout";

export function ModelConnectionTab() {
  const { t } = useT("settings");
  const workspace = useCurrentWorkspace();
  const { role } = useCurrentMember(workspace?.id ?? "");

  if (!workspace) return null;
  if (role !== "owner" && role !== "admin") {
    return <SettingsTab title={t(($) => $.model_connections.title)}><SettingsReadOnlyNotice wsId={workspace.id} /></SettingsTab>;
  }

  return <ModelConnectionForm key={workspace.id} workspace={workspace} />;
}

function ModelConnectionForm({ workspace }: { workspace: { id: string; slug: string } }) {
  const { t } = useT("settings");
  const queryClient = useQueryClient();
  const [runtimeChoice, setRuntimeChoice] = useState<string>();
  const [keyEntry, setKeyEntry] = useState("");
  const queryKey = ["model-connection", workspace.id];
  const connection = useQuery({
    queryKey,
    queryFn: () => api.getModelConnection(workspace.id),
  });
  const runtimes = useQuery({
    queryKey: ["model-connection-runtimes", workspace.id],
    queryFn: () => api.listRuntimes({ workspace_id: workspace.id }, workspace.slug),
    enabled: connection.data?.available === true,
  });
  const [saving, setSaving] = useState(false);
  const [saveFailed, setSaveFailed] = useState(false);

  async function save(input: Parameters<typeof api.saveModelConnection>[1]) {
    setSaving(true);
    setSaveFailed(false);
    test.reset();
    try {
      const saved = await api.saveModelConnection(workspace.id, input);
      queryClient.setQueryData(queryKey, saved);
      setKeyEntry("");
      setRuntimeChoice(undefined);
    } catch {
      setSaveFailed(true);
    } finally {
      setSaving(false);
    }
  }
  const test = useMutation({ mutationFn: () => api.testModelConnection(workspace.id) });
  const busy = saving || test.isPending;
  const current = connection.data;
  const runtimeId = runtimeChoice ?? current?.runtime_id ?? "";
  const needsKey = !current?.configured || current.runtime_id !== runtimeId;

  return (
    <SettingsTab title={t(($) => $.model_connections.title)}>
        <SettingsCard>
          {connection.isPending && <p role="status">{t(($) => $.model_connections.loading)}</p>}
          {connection.isError && <p role="alert">{t(($) => $.model_connections.load_failed)}</p>}
          {current && (
            <form className="flex flex-col gap-3 p-4" onSubmit={(event) => {
              event.preventDefault();
              void save({ enabled: current.enabled && !needsKey, runtime_id: runtimeId, credential: keyEntry.trim() });
            }}>
              <p>{current.enabled
                ? t(($) => $.model_connections.enabled)
                : t(($) => $.model_connections.disabled)}</p>
              {!current.available && <p>{t(($) => $.model_connections.unavailable)}</p>}
              {current.available && (
                <>
                  <Label htmlFor="model-connection-runtime">{t(($) => $.model_connections.runtime)}</Label>
                  <select
                    id="model-connection-runtime"
                    className="w-full rounded-md border border-input bg-background px-3 py-2 text-sm"
                    value={runtimeId}
                    disabled={busy || runtimes.isPending || runtimes.isError}
                    onChange={(event) => setRuntimeChoice(event.target.value)}
                  >
                    <option value="">{t(($) => $.model_connections.choose_runtime)}</option>
                    {runtimes.data?.filter((runtime) => runtime.provider === "claude" && !runtime.profile_id).map((runtime) => (
                      <option key={runtime.id} value={runtime.id}>{runtime.custom_name || runtime.name || runtime.id}</option>
                    ))}
                  </select>
                  {runtimes.isError && <p role="alert">{t(($) => $.model_connections.load_failed)}</p>}
                  <Label htmlFor="model-connection-key">{t(($) => $.model_connections.key)}</Label>
                  <Input id="model-connection-key" type="password" autoComplete="new-password" maxLength={2048}
                    value={keyEntry} disabled={busy} onChange={(event) => setKeyEntry(event.target.value)} />
                </>
              )}
              <div className="flex flex-wrap gap-2">
                <Button type="submit" disabled={!current.available || busy || !runtimeId || (needsKey && !keyEntry.trim())}>
                  {t(($) => $.model_connections.save)}
                </Button>
                <Button type="button" variant="outline" disabled={!current.available || !current.configured || busy}
                  onClick={() => test.mutate()}>
                  {t(($) => $.model_connections.test)}
                </Button>
                {current.enabled && <Button type="button" variant="outline" disabled={busy}
                  onClick={() => void save({ enabled: false })}>{t(($) => $.model_connections.disable)}</Button>}
                {current.available && current.configured && !current.enabled && (
                  <Button type="button" variant="outline" disabled={busy}
                    onClick={() => void save({ enabled: true, runtime_id: current.runtime_id })}>
                    {t(($) => $.model_connections.enable)}
                  </Button>
                )}
              </div>
              {saveFailed && <p role="alert">{t(($) => $.model_connections.save_failed)}</p>}
              {test.isPending && <p role="status">{t(($) => $.model_connections.testing)}</p>}
              {(test.isError || test.data === false) && <p role="alert">{t(($) => $.model_connections.test_failed)}</p>}
              {test.data === true && <p role="status">{t(($) => $.model_connections.test_passed)}</p>}
            </form>
          )}
        </SettingsCard>
    </SettingsTab>
  );
}
