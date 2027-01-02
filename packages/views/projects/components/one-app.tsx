"use client";

import { useState, useRef, useLayoutEffect, useSyncExternalStore } from "react";
import { QueryClient, useQuery } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useAuthStore } from "@multica/core/auth";
import { projectResourceKeys } from "@multica/core/projects";
import type { Project } from "@multica/core/types";
import { Button } from "@multica/ui/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from "@multica/ui/components/ui/dialog";
import { Input } from "@multica/ui/components/ui/input";
import { Bot, FolderGit, FolderOpen, User } from "@multica/ui/icons";
import { cn } from "@multica/ui/lib/utils";
import { repoShortLabel } from "../../common/github-url";
import { useT } from "../../i18n";

type Access = NonNullable<Awaited<ReturnType<typeof api.getProjectAccessMap>>>;

export function OneApp({ project }: { project: Project }) {
  const { t } = useT("projects");
  const viewer = useAuthStore((s) => s.user?.id);
  if (!viewer || project.visibility !== "private") return null;
  return (
    <Dialog key={project.id + viewer}>
      <DialogTrigger render={<Button variant="outline" className="min-h-11" />}>{t(($) => $.one_app.title)}</DialogTrigger>
      <DialogContent className="min-w-0 grid-cols-1 sm:max-w-[min(68rem,95%)] sm:p-6">
        <DialogHeader>
          <DialogTitle className="pr-8 text-title font-semibold">{t(($) => $.one_app.title)}</DialogTitle>
          <DialogDescription className="break-words">{t(($) => $.one_app.description, { name: project.title })}</DialogDescription>
        </DialogHeader>
        <Room project={project} viewer={viewer} />
      </DialogContent>
    </Dialog>
  );
}

function subscribeOnline(refresh: () => void) {
  window.addEventListener("online", refresh);
  window.addEventListener("offline", refresh);
  return () => {
    window.removeEventListener("online", refresh);
    window.removeEventListener("offline", refresh);
  };
}

function Room({ project: { workspace_id: ws, id }, viewer }: { project: Project; viewer: string }) {
  const { t } = useT("projects");
  const { t: common } = useT("common");
  const online = useSyncExternalStore(subscribeOnline, () => navigator.onLine, () => true);
  const [target, setTarget] = useState<Access["people"][number] | null>(null);
  const [picking, setPicking] = useState(false);
  const [search, setSearch] = useState("");
  const [previewClient] = useState(() => new QueryClient());
  const focusEntry = useRef(false);
  const entryRef = useRef<HTMLButtonElement>(null);
  const statusRef = useRef<HTMLParagraphElement>(null);
  const searchRef = useRef<HTMLInputElement>(null);
  const scroll = useRef<{ panel: HTMLElement; top: number } | null>(null);
  const query = useQuery({
    queryKey: [...projectResourceKeys.list(ws, id), "access-map", viewer],
    queryFn: ({ signal }) => api.getProjectAccessMap(ws, id, viewer, signal),
    enabled: online, retry: false, gcTime: 0, staleTime: 0, networkMode: "always", refetchOnMount: "always",
  });
  const room = online && !query.isFetching && !query.isError ? query.data : null;
  const canPreview = !!room?.can_view_as;
  const eligible = canPreview && !!target && room.people.some((p) => p.kind === "person" && p.id === target.id);
  const preview = useQuery({
    queryKey: ["preview", ws, id, viewer, target?.id, query.dataUpdatedAt],
    queryFn: ({ signal }) => api.getProjectAccessMap(ws, id, viewer, signal, target!.id),
    enabled: eligible, retry: false, gcTime: 0, networkMode: "always",
  }, previewClient);
  const data = target ? (eligible && !preview.isFetching && !preview.isError ? preview.data : null) : room;
  const loading = online && (query.isFetching || (eligible && preview.isFetching));
  const choosing = canPreview && picking;

  useLayoutEffect(() => {
    if (choosing) searchRef.current?.focus();
    else if (focusEntry.current && entryRef.current) {
      entryRef.current.focus({ preventScroll: true });
      focusEntry.current = false;
      if (scroll.current && !target) {
        scroll.current.panel.scrollTop = scroll.current.top;
        scroll.current = null;
      }
    }
  }, [choosing, canPreview, target]);

  useLayoutEffect(() => {
    if (target) statusRef.current?.focus();
  }, [target]);

  function closePicker() {
    focusEntry.current = true;
    setPicking(false);
  }

  return <>
    {(canPreview || target) && <div className="sticky -top-4 z-10 flex flex-wrap items-center justify-between gap-2 rounded-lg bg-surface-raised px-2 py-2 sm:-top-6">
      {target && <div className="min-w-0 flex-1">
        <p ref={statusRef} tabIndex={-1} role="status" className="break-words font-semibold">
          {t(($) => $.one_app.viewing_as, { name: target.name })}
        </p>
        <p className="text-caption text-muted-foreground">{t(($) => $.one_app.hidden_access)}</p>
      </div>}
      {canPreview && <Button ref={entryRef} variant="outline" className="min-h-11" onClick={(event) => {
        const panel = event.currentTarget.closest<HTMLElement>('[data-slot="dialog-content"]');
        if (panel && !target) scroll.current = { panel, top: panel.scrollTop };
        setSearch("");
        setPicking(true);
      }}>{target ? t(($) => $.one_app.switch_person) : t(($) => $.one_app.view_as)}</Button>}
      {target && <Button variant="outline" className="min-h-11" onClick={() => {
        focusEntry.current = true;
        setPicking(false);
        setTarget(null);
      }}>{t(($) => $.one_app.exit_view)}</Button>}
    </div>}
    {choosing && <section aria-label={t(($) => $.one_app.view_as)} className="space-y-2" onKeyDown={(event) => {
      if (event.key !== "Escape") return;
      event.preventDefault();
      event.stopPropagation();
      if (search) setSearch("");
      else closePicker();
    }}>
      <Input ref={searchRef} type="search" aria-label={t(($) => $.one_app.search_people)}
        placeholder={t(($) => $.one_app.search_people)} className="min-h-11"
        value={search} onChange={(event) => setSearch(event.currentTarget.value)} />
      <div className="max-h-64 space-y-1 overflow-y-auto">
        {room.people.filter((p) => p.kind === "person" && p.name.toLocaleLowerCase().includes(search.trim().toLocaleLowerCase())).map((p) => (
          <Button key={p.id} variant="ghost" className="h-auto min-h-11 w-full justify-start whitespace-normal break-all text-left" onClick={() => {
            if (target?.id === p.id) closePicker();
            else {
              setTarget(p);
              setPicking(false);
            }
          }}>{p.id === viewer ? t(($) => $.one_app.you, { name: p.name }) : p.name}</Button>
        ))}
      </div>
      <Button variant="outline" className="min-h-11" onClick={closePicker}>{common(($) => $.cancel)}</Button>
    </section>}
    {loading ? <p role="status">{common(($) => $.loading)}</p> : data ? (
      <div hidden={choosing}><AccessMap key={target?.id ?? ""} data={data} /></div>
    ) : (
      <div role="alert" className="space-y-2">
        <p>{t(($) => $.one_app.failed)}</p>
        <Button variant="outline" className="min-h-11" onClick={() => {
          if (navigator.onLine) void query.refetch();
        }}>{t(($) => $.access.retry)}</Button>
      </div>
    )}
  </>;
}

function AccessMap({ data }: { data: Access }) {
  const { t } = useT("projects");
  const [focus, setFocus] = useState("");
  const [page, setPage] = useState(0);
  const rowsRef = useRef(new Map<string, HTMLButtonElement>());
  const person = t(($) => $.one_app.person);
  const agent = t(($) => $.one_app.agent);
  const room = t(($) => $.one_app.room);
  const sources = data.sources.map((s) => ({
    key: s.id, kind: "source", icon: s.resource_type === "github_repo" ? FolderGit : FolderOpen,
    name: s.label?.trim() || (s.resource_type === "github_repo" ? repoShortLabel(s.resource_ref.url) : s.resource_ref.label || s.resource_ref.local_path),
  }));
  const people = data.people.map((p) => ({ ...p, key: p.kind + p.id, icon: p.kind === "agent" ? Bot : User }));
  const items = [...sources, ...people];
  const selected = items.find((item) => item.key === focus);
  const start = 6 * page;
  const nodes = items.slice(start, start + 6);
  const positions = nodes.map((_, i) => {
    const angle = 2 * Math.PI * i / nodes.length;
    return { x: 50 + 35 * Math.sin(angle), y: 50 + 36 * Math.cos(angle) };
  });
  const names = (kind: string) => items.filter((item) => item.kind === kind).map((item) => item.name).join(", ");
  const agents = names("agent");
  function choose(key: string, fromMap = false) {
    setFocus(key);
    if (key) setPage(Math.floor(items.findIndex((item) => item.key === key) / 6));
    if (fromMap || !key) {
      const row = rowsRef.current.get(key || focus);
      row?.focus();
      row?.scrollIntoView?.({ block: "nearest" });
    }
  }
  const list = (rows: typeof items) => rows.map(({ key, name, kind, icon: Icon }) => (
    <div className="border-t" key={key}>
      <Button variant="ghost" aria-pressed={focus === key} aria-expanded={focus === key} onClick={() => choose(key)}
        ref={(el) => { if (el) rowsRef.current.set(key, el); else rowsRef.current.delete(key); }}
        className="h-auto min-h-11 w-full justify-start gap-3 py-2 text-left aria-pressed:bg-muted">
        <Icon aria-hidden="true" />
        <span className="min-w-0 flex-1 whitespace-normal break-words"><span>{name}</span>
          <span className="block text-caption font-normal text-muted-foreground">{kind !== "source" && (kind === "agent" ? agent : person) + " · "}{room}</span>
        </span>
        <span className="max-w-[40%] whitespace-normal text-caption font-normal text-muted-foreground">{kind === "source" ? t(($) => $.one_app.access) : t(($) => $.one_app.reach)}</span>
      </Button>
      {focus === key && <div role="status" className="space-y-1 break-words px-3 py-2 text-caption">
        {kind === "source" ? <>
          <p><strong>{t(($) => $.lead.members_group)}</strong> · {names("person")}</p>
          {agents && <p><strong>{t(($) => $.one_app.agents)}</strong> · {agents}</p>}
          <p className="text-muted-foreground">{t(($) => $.one_app.last)}</p>
        </> : <p>{room} · {names("source") || t(($) => $.resources.empty_read_only)}</p>}
        <Button variant="outline" className="min-h-11" onClick={() => choose("")}>{t(($) => $.one_app.clear)}</Button>
      </div>}
    </div>
  ));
  return (
    <div className="grid items-start gap-5 md:grid-cols-[minmax(0,4fr)_minmax(0,5fr)]">
      <div className="min-w-0">
        <h3 className="mb-2 font-semibold">{t(($) => $.one_app.sources)}</h3>
        {sources.length ? list(sources) : <p>{t(($) => $.resources.empty_read_only)}</p>}
        <h3 className="mt-5 mb-2 font-semibold">{t(($) => $.one_app.people)}</h3>
        {list(people)}
      </div>
      <section className="min-w-0 rounded-lg border p-3 md:sticky md:top-0">
        <h3 className="font-semibold">{t(($) => $.one_app.map)}</h3>
        <div className="relative h-72 md:h-96">
          <svg aria-hidden="true" viewBox="0 0 100 100" preserveAspectRatio="none" className="size-full fill-none stroke-muted-foreground/60">
            <ellipse cx="50" cy="50" rx="40" ry="43" vectorEffect="non-scaling-stroke" />
            {positions.map(({ x, y }, i) => <line key={i} x1="50" y1="50" x2={x} y2={y} vectorEffect="non-scaling-stroke" />)}
          </svg>
          <span className="absolute top-1/2 left-1/2 max-w-[34%] -translate-1/2 truncate rounded-lg bg-foreground px-2 py-3 text-caption font-semibold text-background md:text-body">{data.name}</span>
          {nodes.map(({ key, name }, i) => (
            <Button key={key} variant="outline" title={name} aria-pressed={focus === key} onClick={() => choose(key, true)}
              style={{ left: positions[i]!.x + "%", top: positions[i]!.y + "%" }}
              className={cn("absolute min-h-11 max-w-[30%] min-w-11 -translate-1/2 bg-surface-raised px-1 text-caption md:px-2 md:text-body aria-pressed:ring-2 aria-pressed:ring-ring",
                selected && selected.kind !== "source" && selected.key !== key && people.some((p) => p.key === key) && "opacity-50")}>
              <span className="truncate">{name}</span>
            </Button>
          ))}
        </div>
        <p className="break-words border-t pt-2 text-caption text-muted-foreground">{room} · {selected?.name ?? data.name}</p>
        {items.length > 6 && <div className="mt-2 flex flex-wrap gap-1">
          {Array.from({ length: Math.ceil(items.length / 6) }, (_, i) => (
            <Button key={i} variant="outline" className="min-h-11 min-w-11" aria-current={page === i ? "page" : undefined}
              onClick={() => { setPage(i); setFocus(""); }}>{i * 6 + 1}–{Math.min((i + 1) * 6, items.length)}</Button>
          ))}
        </div>}
      </section>
    </div>
  );
}
