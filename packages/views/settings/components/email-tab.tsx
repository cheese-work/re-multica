"use client";

import { useEffect, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type InstanceEmailState } from "@multica/core/api";
import { useAuthStore } from "@multica/core/auth";
import { Button } from "@multica/ui/components/ui/button";
import { Input } from "@multica/ui/components/ui/input";
import { getPasskey, isPasskeyPromptDismissed, passkeysUsable } from "../../auth/passkey";
import { useT } from "../../i18n";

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
  const user = useAuthStore((s) => s.user?.id);
  const client = useQueryClient();
  const busy = useRef(false);
  const [base, setBase] = useState(data.saved);
  const [draft, setDraft] = useState(() => draftFrom(data.saved));
  const [kind, setKind] = useState<(typeof kinds)[number]>("verification");
  const [phone, setPhone] = useState(false);
  const [dark, setDark] = useState(false);
  const [message, setMessage] = useState("");
  const [failed, setFailed] = useState(false);
  const [working, setWorking] = useState(false);
  const [tested, setTested] = useState<string>();
  const sender = JSON.stringify([draft.name.trim(), draft.address.trim()]);
  const dirty = fields.some((field) => draft[field] !== base[field]);
  const stale = data.saved.version !== base.version;
  const needsTest = (draft.name.trim() || data.defaults.name) !== (base.name || data.defaults.name) ||
    (draft.address.trim() || data.defaults.address) !== (base.address || data.defaults.address);
  const payload = JSON.stringify({ settings: draft, version: base.version, kind });
  const [previewBody, setPreviewBody] = useState(payload);
  useEffect(() => {
    const timer = setTimeout(() => setPreviewBody(payload), 250);
    return () => clearTimeout(timer);
  }, [payload]);
  const sample = useQuery({
    queryKey: ["emailPreview", user, previewBody],
    queryFn: async ({ signal }) => api.previewInstanceEmail(previewBody, signal),
    retry: false,
    gcTime: 0,
  });

  async function submit(save: boolean) {
    if (busy.current) return;
    busy.current = true;
    setWorking(true);
    setMessage("");
    setFailed(false);
    try {
      if (save) {
        const { ceremony, options } = await api.beginInstanceEmailSave(payload);
        const credential = await getPasskey(options);
        await api.request(route + "/confirm", {
          method: "POST",
          body: JSON.stringify({ settings: draft, version: base.version, proof: { method: "passkey", ceremony, credential } }),
        });
        const next = await api.instanceEmail();
        client.setQueryData(["instanceEmail", user], next);
        setBase(next.saved);
        setDraft(draftFrom(next.saved));
        setTested(undefined);
      } else {
        setTested(undefined);
        await api.request(route + "/test", { method: "POST", body: payload });
        setTested(sender);
      }
      setMessage(save ? t(($) => $.email.saved) : t(($) => $.email.sent));
    } catch (error) {
      if (save && isPasskeyPromptDismissed(error)) return;
      setFailed(true);
      setMessage(error instanceof Error ? error.message : t(($) => $.email.failed));
    } finally {
      busy.current = false;
      setWorking(false);
    }
  }

  return (
    <div className="space-y-4">
      <header><h2 className="text-lg font-semibold">{t(($) => $.email.title)}</h2><p className="text-sm text-muted-foreground">{t(($) => $.email.description)}</p></header>
      {data.saved.fallback && <p role="status" className="rounded-md border p-3 break-all">{t(($) => $.email.fallback, { saved: data.saved.address || data.saved.name, active: data.defaults.address })}</p>}
      {stale && <Button variant="outline" onClick={() => { setBase(data.saved); setDraft(draftFrom(data.saved)); setTested(undefined); }}>{t(($) => $.email.reload)}</Button>}
      <div className="grid gap-4 xl:grid-cols-2">
        <div className="space-y-3">
          {fields.map((field) => <div key={field} className="space-y-1">
            <label htmlFor={"email-" + field} className="text-sm font-medium">{t(($) => $.email.fields[field])}</label>
            <div className="flex items-center gap-2">
              <Input id={"email-" + field} value={draft[field]} placeholder={data.defaults[field]} maxLength={512} disabled={working} onChange={(e) => setDraft({ ...draft, [field]: e.target.value })} />
              <Button variant="ghost" aria-label={t(($) => $.email.reset_field, { field: t(($) => $.email.fields[field]) })} disabled={working || !draft[field]} onClick={() => setDraft({ ...draft, [field]: "" })}>{t(($) => $.email.reset)}</Button>
            </div>
            <p className="text-xs text-muted-foreground break-all">{data.saved[field] && !(data.saved.fallback && (field === "address" || field === "name")) ? t(($) => $.email.override, { value: data.saved[field] }) : t(($) => $.email.server, { value: data.defaults[field] || t(($) => $.email.fields_default[field]) })}</p>
          </div>)}
        </div>
        <section className="min-w-0 space-y-2">
          <div className="flex flex-wrap items-center gap-2">
            <select aria-label={t(($) => $.email.preview)} className="max-w-full rounded-md border bg-background p-2 text-sm" value={kind} onChange={(e) => setKind(kinds.find((value) => value === e.target.value) ?? "verification")}>{kinds.map((value) => <option key={value} value={value}>{t(($) => $.email.kinds[value])}</option>)}</select>
            <Button variant="outline" aria-pressed={phone} onClick={() => setPhone(!phone)}>{t(($) => $.email.phone)}</Button>
            <Button variant="outline" aria-pressed={dark} onClick={() => setDark(!dark)}>{t(($) => $.email.dark)}</Button>
          </div>
          {sample.data && <div className="rounded-md border p-2">
            <p className="text-xs break-all">{t(($) => $.email.from, { name: data.saved.fallback && tested !== sender ? data.defaults.name : draft.name || data.defaults.name, address: data.saved.fallback && tested !== sender ? data.defaults.address : draft.address || data.defaults.address })}</p>
            <p className="text-sm font-medium">{sample.data.subject}</p>
            <iframe title={t(($) => $.email.preview)} sandbox="" referrerPolicy="no-referrer" srcDoc={sample.data.html.replace("@media (prefers-color-scheme:dark)", dark ? "@media all" : "@media not all")} className="mx-auto block h-[27rem] w-full rounded-md" style={{ colorScheme: dark ? "dark" : "light", maxWidth: phone ? 360 : undefined }} />
          </div>}
          {sample.isError && <p role="status">{t(($) => $.email.preview_error)}</p>}
        </section>
      </div>
      <div className="sticky bottom-0 flex flex-wrap items-center gap-2 border-t bg-background py-2">
        <Button variant="outline" aria-disabled={working || stale} onClick={() => { if (!stale) void submit(false); }}>{t(($) => $.email.test)}</Button>
        <Button disabled={working || stale || !data.can_save || (!dirty && !(data.saved.fallback && tested === sender)) || (needsTest && (draft.name.trim() || draft.address.trim()) && tested !== sender) || !passkeysUsable()} onClick={() => void submit(true)}>{t(($) => $.email.save)}</Button>
        {(!data.can_save || !passkeysUsable()) && <p className="text-sm">{t(($) => $.email.passkey)}</p>}
        {message && <p role={failed ? "alert" : "status"} className="text-sm">{message}</p>}
      </div>
      <details>
        <summary className="cursor-pointer font-medium">{t(($) => $.email.history)}</summary>
        {data.history.length === 0 && <p>{t(($) => $.email.empty_history)}</p>}
        {data.history.map((entry, index) => <div key={entry.at + entry.actor} className="border-b py-2 text-sm break-all">
          <p>{entry.actor} · {new Date(entry.at).toLocaleString()}</p>
          {fields.filter((field) => entry.settings[field] !== (data.history[index + 1]?.settings[field] ?? "")).map((field) => <p key={field}>{t(($) => $.email.fields[field])} · {entry.settings[field] || t(($) => $.email.reset)}</p>)}
        </div>)}
      </details>
    </div>
  );
}
