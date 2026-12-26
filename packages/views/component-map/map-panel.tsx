"use client";

// What one component is, where its work is, and what it gets from and gives to.
import type { Ref } from "react";
import { useQuery } from "@tanstack/react-query";
import { linksOf, type ComponentMapData, type MapComponent, type MapEdge } from "@multica/core/docs/component-map";
import { componentOwnerOptions } from "@multica/core/docs/component-map-queries";
import { useWorkspaceId } from "@multica/core/hooks";
import { useWorkspacePaths } from "@multica/core/paths";
import { ArrowLeft, X } from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import { DocMentionCard } from "../docs/components/doc-mention-card";
import { IssueMentionCard } from "../issues/components/issue-mention-card";
import { AppLink } from "../navigation";
import { useT } from "../i18n";
import { StatusShape } from "./map-boxes";

const ROW = "block w-full rounded-md border px-3 py-2 text-left text-body";

interface MapPanelProps {
  map: ComponentMapData;
  component: MapComponent;
  components: MapComponent[];
  backRef: Ref<HTMLButtonElement>;
  onSelect: (id: string) => void;
  onClose: () => void;
  onEdit: (line: number) => void;
}

export function MapPanel({ map, component, components, backRef, onSelect, onClose, onEdit }: MapPanelProps) {
  const { t } = useT("docs");
  const links = linksOf(component.links);
  const incoming = map.edges.filter((e) => e.to === component.id && e.from !== component.id);
  const outgoing = map.edges.filter((e) => e.from === component.id && e.to !== component.id);
  const neighbour = (edge: MapEdge, id: string, incomingEdge: boolean) => (
    <li key={`${edge.line}-${id}`}>
      <Neighbour
        id={id}
        local={components.find((c) => c.id === id)}
        label={edge.state === "works" ? edge.label : `${edge.label} · ${t(($) => $.map.edge[edge.state as "missing" | "conflict"])}`}
        incoming={incomingEdge}
        onSelect={onSelect}
      />
    </li>
  );
  return (
    <div className="space-y-4 p-4">
      <div className="flex items-start gap-2">
        <Button ref={backRef} variant="ghost" size="icon-sm" className="@[40rem]:hidden" aria-label={t(($) => $.map.back)} onClick={onClose}>
          <ArrowLeft />
        </Button>
        <h2 className="min-w-0 flex-1 text-title font-semibold wrap-anywhere">{component.name}</h2>
        <Button variant="ghost" size="icon-sm" className="hidden @[40rem]:inline-flex" aria-label={t(($) => $.map.close)} onClick={onClose}>
          <X />
        </Button>
      </div>
      <p className="text-body text-muted-foreground">{component.problem}</p>
      <p className="flex items-center gap-1.5 text-caption text-muted-foreground">
        <StatusShape status={component.status} />
        {t(($) => $.map.status[component.status])}
      </p>
      {links.issues.length + links.docs.length + links.web.length > 0 && (
        <section>
          <h3 className="mb-1.5 text-caption font-medium text-muted-foreground">{t(($) => $.map.links)}</h3>
          <ul className="space-y-1.5 text-body">
            {links.issues.map((link) => (
              <li key={link.id} className="min-w-0"><IssueMentionCard issueId={link.id} fallbackLabel={link.label} /></li>
            ))}
            {links.docs.map((link) => (
              <li key={link.id} className="min-w-0"><DocMentionCard docId={link.id} fallbackLabel={link.label} /></li>
            ))}
            {links.web.map((link) => (
              <li key={link.url} className="min-w-0 truncate">
                <a href={link.url} target="_blank" rel="noreferrer" className="underline underline-offset-3">{link.label || link.url}</a>
              </li>
            ))}
          </ul>
        </section>
      )}
      {incoming.length + outgoing.length > 0 && (
        <section>
          <h3 className="mb-1.5 text-caption font-medium text-muted-foreground">{t(($) => $.map.neighbours)}</h3>
          <ul className="space-y-1.5">
            {incoming.map((e) => neighbour(e, e.from, true))}
            <li className={`${ROW} border-brand @[40rem]:hidden`}>{t(($) => $.map.you_are_here, { name: component.name })}</li>
            {outgoing.map((e) => neighbour(e, e.to, false))}
          </ul>
        </section>
      )}
      <Button variant="outline" size="sm" onClick={() => onEdit(component.line)}>
        {t(($) => $.map.edit)}
      </Button>
    </div>
  );
}

function Neighbour({
  id,
  local,
  label,
  incoming,
  onSelect,
}: {
  id: string;
  local?: MapComponent;
  label: string;
  incoming: boolean;
  onSelect: (id: string) => void;
}) {
  const { t } = useT("docs");
  const wsId = useWorkspaceId();
  const p = useWorkspacePaths();
  const { data: owner, isPending } = useQuery({ ...componentOwnerOptions(wsId, id), enabled: !local });
  const name = local?.name ?? owner?.name ?? id;
  const text = (
    <>
      <span className="block truncate text-foreground">
        {incoming ? t(($) => $.map.from, { name }) : t(($) => $.map.to, { name })}
      </span>
      <span className="block text-caption text-muted-foreground">{label}</span>
    </>
  );
  if (local) {
    return (
      <button type="button" onClick={() => onSelect(id)} className={`${ROW} cursor-pointer hover:bg-accent focus-visible:outline-2 focus-visible:outline-ring`}>
        {text}
      </button>
    );
  }
  if (owner) {
    return (
      <AppLink href={p.docDetail(owner.docId)} newTabTitle={owner.docTitle} className={`${ROW} hover:bg-accent`}>
        {text}
        <span className="block truncate text-caption text-muted-foreground">
          {t(($) => $.map.other_map, { title: owner.docTitle || t(($) => $.untitled) })}
        </span>
      </AppLink>
    );
  }
  return (
    <div className={ROW}>
      {text}
      {!isPending && <span className="block text-caption text-muted-foreground">{t(($) => $.map.no_map)}</span>}
    </div>
  );
}
