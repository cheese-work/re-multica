"use client";

import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import type { InstanceEmailState } from "@multica/core/api/client";
import { useAuthStore } from "@multica/core/auth";
import { Button } from "@multica/ui/components/ui/button";
import { Input } from "@multica/ui/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@multica/ui/components/ui/select";
import { getPasskey, isPasskeyPromptDismissed, passkeysUsable } from "../../auth/passkey";
import { useLocale, useT } from "../../i18n";
import { useDebouncedValue } from "../../common/use-debounced-value";

const route = "/api/instance/email";
const fields = ["name", "address", "support", "logo", "footer"] as const;
const kinds = ["verification", "invitation", "deletion", "deleted", "setup", "notice"] as const;
function draftFrom(saved: InstanceEmailState["saved"]) {
  return { name: saved.name, address: saved.address, support: saved.support, logo: saved.logo, footer: saved.footer };
}

export function useInstanceEmail() {
  const user = useAuthStore((s) => s.user?.id);
  return useQuery({
    queryKey: ["instanceEmail", user],
    queryFn: async () => api.instanceEmail(),
    enabled: !!user,
    retry: false,
    staleTime: 15_000,
    gcTime: 0,
  });
}

export function EmailTab() {
  const query = useInstanceEmail();
  const user = useAuthStore((s) => s.user?.id);
  return query.data && <EmailEditor key={user} data={query.data} />;
}

function EmailEditor({ data }: { data: InstanceEmailState }) {
  const { t } = useT("settings");
  const locale = useLocale();
  const user = useAuthStore((s) => s.user?.id);
  const client = useQueryClient();
  const [base, setBase] = useState(data.saved);
  const [draft, setDraft] = useState(() => draftFrom(data.saved));
  const [kind, setKind] = useState<(typeof kinds)[number]>("verification");
  const [phone, setPhone] = useState(false);
  const [dark, setDark] = useState(false);
  const [tested, setTested] = useState<string>();
  const sender = JSON.stringify([draft.name.trim(), draft.address.trim()]);
  const dirty = fields.some((field) => draft[field] !== base[field]);
  const stale = data.saved.version !== base.version;
  const needsTest = (draft.name.trim() || data.defaults.name) !== (base.name || data.defaults.name) ||
    (draft.address.trim() || data.defaults.address) !== (base.address || data.defaults.address);
  const payload = JSON.stringify({ settings: draft, version: base.version, kind });
  const previewBody = useDebouncedValue(payload, 250);
  const sample = useQuery({
    queryKey: ["emailPreview", user, previewBody],
    queryFn: async ({ signal }) => api.previewInstanceEmail(previewBody, signal),
    retry: false,
    gcTime: 0,
  });

  const mutation = useMutation({
    mutationFn: async (save: boolean) => {
      if (!save) {
        setTested(undefined);
        await api.request(route + "/test", { method: "POST", body: payload });
        setTested(sender);
        return t(($) => $.email.sent);
      }
      try {
        const { ceremony, options } = await api.beginInstanceEmailSave(payload);
        const credential = await getPasskey(options);
        await api.request(route + "/confirm", {
          method: "POST",
          body: JSON.stringify({ settings: draft, version: base.version, proof: { method: "passkey", ceremony, credential } }),
        });
      } catch (error) {
        if (isPasskeyPromptDismissed(error)) return "";
        throw error;
      }
      const next = await api.instanceEmail();
      if (!next) throw new Error(t(($) => $.email.failed));
      client.setQueryData(["instanceEmail", user], next);
      setBase(next.saved);
      setDraft(draftFrom(next.saved));
      setTested(undefined);
      return t(($) => $.email.saved);
    },
  });
  const working = mutation.isPending;
  const message = mutation.error?.message ?? mutation.data;

  return (
    <div className="space-y-4">
      <header><h2 className="text-title-sm font-semibold">{t(($) => $.email.title)}</h2><p className="text-label text-muted-foreground">{t(($) => $.email.description)}</p></header>
      {data.saved.fallback && <p role="status" className="rounded-md border p-3 break-all">{t(($) => $.email.fallback, { saved: data.saved.address || data.saved.name, active: data.defaults.address })}</p>}
      {stale && <Button variant="outline" onClick={() => { setBase(data.saved); setDraft(draftFrom(data.saved)); setTested(undefined); }}>{t(($) => $.email.reload)}</Button>}
      <div className="grid gap-4 xl:grid-cols-2">
        <div className="space-y-3">
          {fields.map((field) => <div key={field} className="space-y-1">
            <label htmlFor={"email-" + field} className="text-label font-medium">{t(($) => $.email.fields[field])}</label>
            <div className="flex items-center gap-2">
              <Input id={"email-" + field} value={draft[field]} placeholder={data.defaults[field]} maxLength={512} disabled={working} onChange={(e) => setDraft({ ...draft, [field]: e.target.value })} />
              <Button variant="ghost" aria-label={t(($) => $.email.reset_field, { field: t(($) => $.email.fields[field]) })} disabled={working || !draft[field]} onClick={() => setDraft({ ...draft, [field]: "" })}>{t(($) => $.email.reset)}</Button>
            </div>
            <p className="text-caption text-muted-foreground break-all">{data.saved[field] && !(data.saved.fallback && (field === "address" || field === "name")) ? t(($) => $.email.override, { value: data.saved[field] }) : t(($) => $.email.server, { value: data.defaults[field] || t(($) => $.email.fields_default[field]) })}</p>
          </div>)}
        </div>
        <section className="min-w-0 space-y-2">
          <div className="flex flex-wrap items-center gap-2">
            <Select
              items={kinds.map((value) => ({ value, label: t(($) => $.email.kinds[value]) }))}
              value={kind}
              onValueChange={(value) => { if (value) setKind(value); }}
            >
              <SelectTrigger aria-label={t(($) => $.email.preview)} className="max-w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {kinds.map((value) => (
                  <SelectItem key={value} value={value}>{t(($) => $.email.kinds[value])}</SelectItem>
                ))}
              </SelectContent>
            </Select>
            <Button variant="outline" aria-pressed={phone} onClick={() => setPhone(!phone)}>{t(($) => $.email.phone)}</Button>
            <Button variant="outline" aria-pressed={dark} onClick={() => setDark(!dark)}>{t(($) => $.email.dark)}</Button>
          </div>
          {sample.data && <div className="rounded-md border p-2">
            <p className="text-caption break-all">{t(($) => $.email.from, { name: data.saved.fallback && tested !== sender ? data.defaults.name : draft.name || data.defaults.name, address: data.saved.fallback && tested !== sender ? data.defaults.address : draft.address || data.defaults.address })}</p>
            <p className="text-label font-medium">{sample.data.subject}</p>
            <iframe title={t(($) => $.email.preview)} sandbox="" referrerPolicy="no-referrer" srcDoc={sample.data.html.replace("@media (prefers-color-scheme:dark)", dark ? "@media all" : "@media not all")} className="mx-auto block h-[27rem] w-full rounded-md" style={{ colorScheme: dark ? "dark" : "light", maxWidth: phone ? 360 : undefined }} />
          </div>}
          {(sample.isError || sample.data === null) && <p role="status">{t(($) => $.email.preview_error)}</p>}
        </section>
      </div>
      <div className="sticky bottom-0 flex flex-wrap items-center gap-2 border-t bg-background py-2">
        <Button variant="outline" aria-disabled={working || stale} onClick={() => { if (!stale && !working) mutation.mutate(false); }}>{t(($) => $.email.test)}</Button>
        <Button disabled={working || stale || !data.can_save || (!dirty && !(data.saved.fallback && tested === sender)) || (needsTest && (draft.name.trim() || draft.address.trim()) && tested !== sender) || !passkeysUsable()} onClick={() => mutation.mutate(true)}>{t(($) => $.email.save)}</Button>
        {(!data.can_save || !passkeysUsable()) && <p className="text-label">{t(($) => $.email.passkey)}</p>}
        {message && (mutation.isError ? <p role="alert">{message}</p> : <p role="status">{message}</p>)}
      </div>
      <details>
        <summary className="cursor-pointer font-medium">{t(($) => $.email.history)}</summary>
        {data.history.length === 0 && <p>{t(($) => $.email.empty_history)}</p>}
        {data.history.map((entry, index) => <div key={entry.at + entry.actor} className="border-b py-2 text-label break-all">
          <p>{entry.actor && (entry.actor + " · ")}{new Date(entry.at).toLocaleString(locale)}</p>
          {fields.filter((field) => entry.settings[field] !== (data.history[index + 1]?.settings[field] ?? "")).map((field) => <p key={field}>{t(($) => $.email.fields[field])} · {entry.settings[field] || t(($) => $.email.reset)}</p>)}
        </div>)}
      </details>
    </div>
  );
}
