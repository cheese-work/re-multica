"use client";

import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError } from "@multica/core/api";
import { useCurrentWorkspace } from "@multica/core/paths";
import { Badge } from "@multica/ui/components/ui/badge";
import { Button } from "@multica/ui/components/ui/button";
import { Input } from "@multica/ui/components/ui/input";
import { Label } from "@multica/ui/components/ui/label";
import { useLocale, useT } from "../../i18n";
import { SettingsCard, SettingsReadOnlyNotice, SettingsTab } from "./settings-layout";

const setupSteps = ["runtime", "key", "test", "enable"] as const;

export function ModelConnectionTab() {
  const workspace = useCurrentWorkspace();
  if (!workspace) return null;

  return <ModelConnectionForm key={workspace.id} workspace={workspace} />;
}

function ModelConnectionForm({ workspace }: { workspace: { id: string; slug: string } }) {
  const { t } = useT("settings");
  const locale = useLocale();
  const queryClient = useQueryClient();
  const [runtimeChoice, setRuntimeChoice] = useState<string>();
  const [keyEntry, setKeyEntry] = useState("");
  const [draftRevision, setDraftRevision] = useState<number>();
  const queryKey = ["model-connection", workspace.id];
  const connection = useQuery({
    queryKey,
    queryFn: () => api.getModelConnection(workspace.id),
    refetchInterval: 30_000,
  });
  const runtimes = useQuery({
    queryKey: ["model-connection-runtimes", workspace.id],
    queryFn: () => api.listRuntimes({ workspace_id: workspace.id }, workspace.slug),
    enabled: connection.data?.available === true,
    refetchInterval: 30_000,
  });
  const [saving, setSaving] = useState(false);
  const [saveFeedback, setSaveFeedback] = useState<"saved" | "changed" | "failed">();
  const [confirmDisable, setConfirmDisable] = useState(false);
  const [openStep, setOpenStep] = useState<(typeof setupSteps)[number]>();
  const keyInput = useRef<HTMLInputElement>(null);
  const disableButton = useRef<HTMLButtonElement>(null);
  const cancelDisableButton = useRef<HTMLButtonElement>(null);
  const test = useMutation({
    mutationFn: () => api.testModelConnection(workspace.id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey }),
    onError: () => queryClient.invalidateQueries({ queryKey }),
  });
  const busy = saving || test.isPending;
  const current = connection.data;
  const latestTest = current?.tested_at && test.data?.tested_at === current.tested_at ? test.data : undefined;
  const runtimeId = runtimeChoice ?? current?.runtime_id ?? "";
  const credential = keyEntry.trim();
  const runtimeChanged = runtimeId !== (current?.runtime_id ?? "");
  const dirty = runtimeChanged || credential !== "";
  const needsKey = !current?.configured || runtimeChanged;
  const machines = runtimes.data?.filter((runtime) => runtime.provider === "claude" && !runtime.profile_id) ?? [];
  const selected = machines.find((runtime) => runtime.id === current?.runtime_id);
  const eligible = new Set(current?.eligible_runtime_ids ?? []);
  const draftChanged = draftRevision !== undefined && draftRevision !== current?.revision;
  const canSave = current?.available && !busy && dirty && !draftChanged &&
    eligible.has(runtimeId) && (!needsKey || credential !== "");
  const checked = current?.sonnet_check === "passed" && current?.opus_check === "passed";
  const currency = new Intl.NumberFormat(locale, { style: "currency", currency: "USD", maximumFractionDigits: 0 });
  const dateTime = new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeStyle: "short" });
  const date = (value?: string) => value && Number.isFinite(Date.parse(value)) ? dateTime.format(Date.parse(value)) : "";
  const machineName = (runtime: (typeof machines)[number]) => runtime.custom_name || runtime.name || runtime.id;
  const currentStep = current?.enabled || (checked && !dirty) ? "enable"
    : current?.configured && !dirty ? "test" : eligible.has(runtimeId) ? "key" : "runtime";
  const visibleStep = openStep ?? currentStep;
  const savedMachineIneligible = current?.configured && !eligible.has(current.runtime_id);
  const canTest = current?.available && current.configured && !busy && !dirty && eligible.has(runtimeId);

  useEffect(() => {
    if (confirmDisable) cancelDisableButton.current?.focus();
  }, [confirmDisable]);

  function replaceKey() {
    setOpenStep("key");
    requestAnimationFrame(() => keyInput.current?.focus());
  }

  function clearFeedback() {
    setSaveFeedback(undefined);
    test.reset();
  }

  function discardDraft() {
    setKeyEntry("");
    setRuntimeChoice(undefined);
    setDraftRevision(undefined);
    setOpenStep(undefined);
    clearFeedback();
  }

  function cancelDisable() {
    setConfirmDisable(false);
    disableButton.current?.focus();
  }

  async function save(input: Parameters<typeof api.saveModelConnection>[1], saveDraft = false) {
    setSaving(true);
    clearFeedback();
    try {
      const saved = await api.saveModelConnection(workspace.id, { ...input, revision: current?.revision });
      queryClient.setQueryData(queryKey, saved);
      setConfirmDisable(false);
      setOpenStep(undefined);
      if (saveDraft) {
        discardDraft();
        setSaveFeedback("saved");
      }
    } catch (error) {
      if (error instanceof ApiError && error.status === 409) {
        setSaveFeedback("changed");
        await queryClient.invalidateQueries({ queryKey });
      } else {
        setSaveFeedback("failed");
      }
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
            <form className="flex flex-col gap-4 p-4" onSubmit={(event) => {
              event.preventDefault();
              if (canSave) void save({ enabled: current.enabled && !needsKey, runtime_id: runtimeId, credential }, true);
            }}>
              <section aria-labelledby="model-connection-status" className="space-y-2 border-b border-border pb-4">
                <h2 id="model-connection-status" className="font-medium">
                  {current.enabled ? t(($) => $.model_connections.on) : t(($) => $.model_connections.off)}
                </h2>
                <p>{current.enabled
                  ? t(($) => $.model_connections.enabled, { machine: selected ? machineName(selected) : t(($) => $.model_connections.selected_machine) })
                  : t(($) => $.model_connections.disabled)}</p>
                <dl className="grid gap-2 rounded-md bg-muted p-3 text-caption sm:grid-cols-2">
                  <div>
                    <dt className="text-muted-foreground">{t(($) => $.model_connections.source)}</dt>
                    <dd>{t(($) => $.model_connections[current.enabled ? "workspace_connection" : "machine_account"])}</dd>
                  </div>
                  <div>
                    <dt className="text-muted-foreground">{t(($) => $.model_connections.runtime)}</dt>
                    <dd className="break-words">{selected ? machineName(selected) : current.runtime_id || "—"}</dd>
                  </div>
                </dl>
                <p className="text-caption text-muted-foreground">
                  {t(($) => $.model_connections.models_budget, { amount: currency.format(5) })}
                </p>
                {current.enabled && date(current.enabled_at) && <p>{t(($) => $.model_connections.on_since, { time: date(current.enabled_at) })}</p>}
                {current.enabled && selected && selected.status !== "online" && <p role="status">{t(($) => $.model_connections.machine_offline)}</p>}
                {current.enabled && current.available && !checked && <p role="status">{t(($) => $.model_connections.checks_needed)}</p>}
              </section>
              {!current.available && <p>{t(($) => $.model_connections.unavailable)}</p>}
              {current.available && (
                <>
                  <ol aria-label={t(($) => $.model_connections.setup)} className="grid grid-cols-2 gap-2 text-caption sm:grid-cols-4">
                    {setupSteps.map((step) => (
                      <li key={step}>
                        <button type="button" aria-controls={`model-connection-step-${step}`}
                          aria-label={t(($) => $.model_connections.open_step, { step: t(($) => $.model_connections[step]) })}
                          aria-current={currentStep === step ? "step" : undefined}
                          aria-expanded={visibleStep === step || (step === "test" && visibleStep === "enable") || (step === "enable" && visibleStep === "test")}
                          onClick={() => setOpenStep(step)}
                          className="block w-full rounded-md border border-border px-2 py-1.5 text-start aria-[current=step]:border-primary aria-[current=step]:font-semibold">
                          {t(($) => $.model_connections[step])}
                        </button>
                      </li>
                    ))}
                  </ol>
                  <fieldset id="model-connection-step-runtime" hidden={visibleStep !== "runtime"} className="min-w-0 space-y-2" tabIndex={-1}
                    disabled={busy || current.enabled || runtimes.isPending || runtimes.isError}>
                    <legend className="font-medium">{t(($) => $.model_connections.runtime)}</legend>
                    {!runtimeId && <p className="text-caption">{t(($) => $.model_connections.choose_runtime)}</p>}
                    {machines.map((runtime) => (
                      <label key={runtime.id} className="flex flex-wrap items-center gap-2 rounded-md border border-border p-2">
                        <input type="radio" name="model-connection-runtime" value={runtime.id}
                          checked={runtimeId === runtime.id} disabled={!eligible.has(runtime.id)}
                          onChange={() => {
                            setDraftRevision(draftRevision ?? current.revision);
                            setRuntimeChoice(runtime.id);
                            setOpenStep("runtime");
                            clearFeedback();
                          }} />
                        <span className="min-w-0 break-words">{machineName(runtime)}</span>
                        <Badge variant={runtime.status === "online" ? "success" : "neutral"}>
                          {t(($) => $.model_connections[runtime.status === "online" ? "online" : "offline"])}
                        </Badge>
                        {!eligible.has(runtime.id) && <span className="text-caption text-muted-foreground">{t(($) => $.model_connections.machine_unavailable)}</span>}
                      </label>
                    ))}
                    {!current.enabled && eligible.has(runtimeId) && <Button type="button" variant="outline" onClick={replaceKey}>{t(($) => $.model_connections.key)}</Button>}
                    {runtimes.isError && <p role="alert">{t(($) => $.model_connections.load_failed)}</p>}
                    {runtimes.isSuccess && eligible.size === 0 && <p>{t(($) => $.model_connections.no_machine)}</p>}
                  </fieldset>
                  <section id="model-connection-step-key" hidden={visibleStep !== "key"} tabIndex={-1} className="space-y-2 border-t border-border pt-4">
                    <Label htmlFor="model-connection-key">{t(($) => $.model_connections.key)}</Label>
                    <Input ref={keyInput} id="model-connection-key" type="password" autoComplete="new-password" maxLength={2048}
                      aria-describedby={current.configured ? "model-connection-key-hint" : undefined}
                      value={keyEntry} disabled={busy || !eligible.has(runtimeId)} onChange={(event) => {
                        setDraftRevision(draftRevision ?? current.revision);
                        setKeyEntry(event.target.value);
                        clearFeedback();
                      }} />
                    {current.configured && (
                      <div id="model-connection-key-hint" className="text-caption text-muted-foreground">
                        <p>{date(current.key_saved_at)
                          ? t(($) => $.model_connections.key_receipt, { time: date(current.key_saved_at), name: current.key_saved_by || t(($) => $.model_connections.unknown_author) })
                          : t(($) => $.model_connections.key_saved)}</p>
                        <p>{t(($) => $.model_connections.key_replacement, { count: current.active_runs })}</p>
                      </div>
                    )}
                    <Button type="submit" disabled={!canSave}>{t(($) => $.model_connections.save)}</Button>
                  </section>
                </>
              )}
              {current.available && (
                <section id="model-connection-step-test" hidden={visibleStep !== "test" && visibleStep !== "enable"} tabIndex={-1} className="space-y-2 border-t border-border pt-4" aria-labelledby="model-connection-checks">
                  <h2 id="model-connection-checks" className="font-medium">{t(($) => $.model_connections.check_models)}</h2>
                  <ul aria-live="polite" className="space-y-1">
                    {([
                      ["Claude Sonnet 5.6", latestTest?.sonnet_check ?? current.sonnet_check],
                      ["Claude Opus 5.6", latestTest?.opus_check ?? current.opus_check],
                    ] as const).map(([model, result]) => (
                      <li key={model} className="space-y-1 rounded-md border border-border p-2">
                        <span className="font-medium">{model}</span>
                        {date(current.tested_at) && <time className="ms-2 text-caption text-muted-foreground" dateTime={current.tested_at}>{date(current.tested_at)}</time>}
                        <div className="flex flex-wrap items-center gap-2">
                          <Badge variant={result === "passed" ? "success" : result ? "warning" : "neutral"}>
                            {t(($) => $.model_connections.results[result === "passed" ? "passed" : result ? "attention" : "untested"])}
                          </Badge>
                          {result && result !== "passed" && <p>{t(($) => $.model_connections.results[result])}</p>}
                        </div>
                        {(result === "key_rejected" || result === "key_unreadable" || result === "model_unavailable" || result === "quota_exhausted") && (
                          <Button type="button" size="sm" variant="outline" disabled={busy || !eligible.has(runtimeId)}
                            onClick={replaceKey}>{t(($) => $.model_connections.key)}</Button>
                        )}
                      </li>
                    ))}
                  </ul>
                  <p className="text-caption text-muted-foreground">{t(($) => $.model_connections.test_cost)}</p>
                  {savedMachineIneligible && (
                    <p id="model-connection-test-blocked" className="text-caption text-muted-foreground">
                      {t(($) => $.model_connections.machine_unavailable)}
                    </p>
                  )}
                  <Button type="button" variant="outline" disabled={!canTest}
                    aria-describedby={savedMachineIneligible ? "model-connection-test-blocked" : undefined}
                    onClick={() => {
                      setSaveFeedback(undefined);
                      setOpenStep(undefined);
                      test.mutate();
                    }}>
                    {t(($) => $.model_connections.test)}
                  </Button>
                </section>
              )}
              <section id="model-connection-step-enable" hidden={current.available && visibleStep !== "test" && visibleStep !== "enable"} tabIndex={-1} className="space-y-2 border-t border-border pt-4">
                {current.available && !current.enabled && !checked && <p>{t(($) => $.model_connections.checks_needed)}</p>}
                {current.enabled && (
                  <Button ref={disableButton} type="button" variant="outline" disabled={busy}
                    aria-expanded={confirmDisable} aria-controls={confirmDisable ? "model-connection-disable-confirmation" : undefined}
                    onClick={() => setConfirmDisable(true)}>{t(($) => $.model_connections.disable)}</Button>
                )}
                {current.available && !current.enabled && (
                  <Button type="button" variant="outline" disabled={busy || dirty || !current.configured || !checked || !eligible.has(current.runtime_id)}
                    onClick={() => void save({ enabled: true, runtime_id: current.runtime_id })}>
                    {t(($) => $.model_connections.enable)}
                  </Button>
                )}
              </section>
              {confirmDisable && current.enabled && (
                <div id="model-connection-disable-confirmation" className="flex flex-col gap-2 rounded-md border border-input p-3"
                  role="group" aria-labelledby="model-connection-disable-impact"
                  onKeyDown={(event) => {
                    if (event.key === "Escape" && !saving) {
                      event.stopPropagation();
                      cancelDisable();
                    }
                  }}>
                  <p id="model-connection-disable-impact">{t(($) => $.model_connections.disable_impact, { count: current.active_runs })}</p>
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
              {dirty && <p role="status">{t(($) => $.model_connections.save_before_test)}</p>}
              {(draftChanged || saveFeedback === "changed") && (
                <div role="alert">
                  <p>{t(($) => $.model_connections.changed)}</p>
                  <Button type="button" variant="outline" onClick={discardDraft}>{t(($) => $.model_connections.discard)}</Button>
                </div>
              )}
              {saveFeedback === "saved" && <p role="status">{t(($) => $.model_connections.saved)}</p>}
              {saveFeedback === "failed" && <p role="alert">{t(($) => $.model_connections.save_failed)}</p>}
              {test.isPending && <p role="status">{t(($) => $.model_connections.testing)}</p>}
              {test.isError && <p role="alert">{t(($) => $.model_connections.test_failed)}</p>}
            </form>
          )}
        </SettingsCard>
    </SettingsTab>
  );
}
