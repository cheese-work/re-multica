"use client";

import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useCurrentWorkspace } from "@multica/core/paths";
import { Button } from "@multica/ui/components/ui/button";
import { Input } from "@multica/ui/components/ui/input";
import { Label } from "@multica/ui/components/ui/label";
import { useT } from "../../i18n";
import { SettingsCard, SettingsReadOnlyNotice, SettingsTab } from "./settings-layout";

export function ModelConnectionTab() {
  const workspace = useCurrentWorkspace();
  if (!workspace) return null;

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
  const [saveFeedback, setSaveFeedback] = useState<"saved" | "runtimeChanged" | "failed">();
  const [confirmDisable, setConfirmDisable] = useState(false);
  const disableButton = useRef<HTMLButtonElement>(null);
  const cancelDisableButton = useRef<HTMLButtonElement>(null);
  const test = useMutation({ mutationFn: () => api.testModelConnection(workspace.id) });
  const busy = saving || test.isPending;
  const current = connection.data;
  const runtimeId = runtimeChoice ?? current?.runtime_id ?? "";
  const credential = keyEntry.trim();
  const runtimeChanged = runtimeId !== (current?.runtime_id ?? "");
  const dirty = runtimeChanged || credential !== "";
  const needsKey = !current?.configured || runtimeChanged;
  const canSave = current?.available && !busy && dirty && runtimeId !== "" && (!needsKey || credential !== "");

  useEffect(() => {
    if (confirmDisable) cancelDisableButton.current?.focus();
  }, [confirmDisable]);

  function clearFeedback() {
    setSaveFeedback(undefined);
    test.reset();
  }

  function cancelDisable() {
    setConfirmDisable(false);
    disableButton.current?.focus();
  }

  async function save(input: Parameters<typeof api.saveModelConnection>[1], saveDraft = false) {
    setSaving(true);
    clearFeedback();
    try {
      const saved = await api.saveModelConnection(workspace.id, input);
      queryClient.setQueryData(queryKey, saved);
      setConfirmDisable(false);
      if (saveDraft) {
        setKeyEntry("");
        setRuntimeChoice(undefined);
        setSaveFeedback(current?.enabled && current.runtime_id !== saved.runtime_id && !saved.enabled
          ? "runtimeChanged"
          : "saved");
      }
    } catch {
      setSaveFeedback("failed");
    } finally {
      setSaving(false);
    }
  }

  if (current?.can_manage === false) {
    return (
      <SettingsTab title={t(($) => $.model_connections.title)}>
        <SettingsReadOnlyNotice wsId={workspace.id} />
      </SettingsTab>
    );
  }

  return (
    <SettingsTab title={t(($) => $.model_connections.title)}>
        <SettingsCard>
          {connection.isPending && <p role="status">{t(($) => $.model_connections.loading)}</p>}
          {connection.isError && <p role="alert">{t(($) => $.model_connections.load_failed)}</p>}
          {current && (
            <form className="flex flex-col gap-3 p-4" onSubmit={(event) => {
              event.preventDefault();
              if (canSave) void save({ enabled: current.enabled && !needsKey, runtime_id: runtimeId, credential }, true);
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
                    className="w-full rounded-md border border-input bg-background px-3 py-2 text-body"
                    value={runtimeId}
                    disabled={busy || runtimes.isPending || runtimes.isError}
                    onChange={(event) => {
                      setRuntimeChoice(event.target.value);
                      clearFeedback();
                    }}
                  >
                    <option value="">{t(($) => $.model_connections.choose_runtime)}</option>
                    {runtimes.data?.filter((runtime) => runtime.provider === "claude" && !runtime.profile_id).map((runtime) => (
                      <option key={runtime.id} value={runtime.id}>{runtime.custom_name || runtime.name || runtime.id}</option>
                    ))}
                  </select>
                  {runtimes.isError && <p role="alert">{t(($) => $.model_connections.load_failed)}</p>}
                  <Label htmlFor="model-connection-key">{t(($) => $.model_connections.key)}</Label>
                  <Input id="model-connection-key" type="password" autoComplete="new-password" maxLength={2048}
                    aria-describedby={current.configured ? "model-connection-key-hint" : undefined}
                    value={keyEntry} disabled={busy} onChange={(event) => {
                      setKeyEntry(event.target.value);
                      clearFeedback();
                    }} />
                  {current.configured && (
                    <div id="model-connection-key-hint" className="text-caption text-muted-foreground">
                      <p>{t(($) => $.model_connections.key_saved)}</p>
                      <p>{t(($) => $.model_connections.key_replacement)}</p>
                    </div>
                  )}
                </>
              )}
              <div className="flex flex-wrap gap-2">
                <Button type="submit" disabled={!canSave}>
                  {t(($) => $.model_connections.save)}
                </Button>
                <Button type="button" variant="outline" disabled={!current.available || !current.configured || busy || dirty}
                  onClick={() => {
                    setSaveFeedback(undefined);
                    test.mutate();
                  }}>
                  {t(($) => $.model_connections.test)}
                </Button>
                {current.enabled && (
                  <Button ref={disableButton} type="button" variant="outline" disabled={busy}
                    aria-expanded={confirmDisable} aria-controls={confirmDisable ? "model-connection-disable-confirmation" : undefined}
                    onClick={() => setConfirmDisable(true)}>{t(($) => $.model_connections.disable)}</Button>
                )}
                {current.available && current.configured && !current.enabled && (
                  <Button type="button" variant="outline" disabled={busy}
                    onClick={() => void save({ enabled: true, runtime_id: current.runtime_id })}>
                    {t(($) => $.model_connections.enable)}
                  </Button>
                )}
              </div>
              {confirmDisable && current.enabled && (
                <div id="model-connection-disable-confirmation" className="flex flex-col gap-2 rounded-md border border-input p-3"
                  role="group" aria-labelledby="model-connection-disable-impact"
                  onKeyDown={(event) => {
                    if (event.key === "Escape" && !saving) {
                      event.stopPropagation();
                      cancelDisable();
                    }
                  }}>
                  <p id="model-connection-disable-impact">{t(($) => $.model_connections.disable_impact)}</p>
                  <div className="flex flex-wrap gap-2">
                    <Button ref={cancelDisableButton} type="button" variant="outline" disabled={saving} onClick={cancelDisable}>
                      {t(($) => $.model_connections.keep_enabled)}
                    </Button>
                    <Button type="button" variant="destructive" disabled={busy} onClick={() => void save({ enabled: false })}>
                      {t(($) => $.model_connections.confirm_disable)}
                    </Button>
                  </div>
                </div>
              )}
              {dirty && current.configured && (
                <p className="text-caption text-muted-foreground">{t(($) => $.model_connections.save_before_test)}</p>
              )}
              {saveFeedback === "saved" && <p role="status">{t(($) => $.model_connections.saved)}</p>}
              {saveFeedback === "runtimeChanged" && <p role="status">{t(($) => $.model_connections.runtime_changed_off)}</p>}
              {saveFeedback === "failed" && <p role="alert">{t(($) => $.model_connections.save_failed)}</p>}
              {test.isPending && <p role="status">{t(($) => $.model_connections.testing)}</p>}
              {(test.isError || test.data === false) && <p role="alert">{t(($) => $.model_connections.test_failed)}</p>}
              {test.data === true && <p role="status">{t(($) => $.model_connections.test_passed)}</p>}
            </form>
          )}
        </SettingsCard>
    </SettingsTab>
  );
}
