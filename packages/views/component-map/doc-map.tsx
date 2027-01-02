"use client";

// The part of the doc page that knows about component maps: which view shows,
// the `Map | Text` switch, and the way from the map back to a line of the text.
import { useEffect, useMemo, useState } from "react";
import type { Doc as SharedDoc } from "yjs";
import { parseMap } from "@multica/core/docs/component-map";
import { Tabs, TabsList, TabsTrigger } from "@multica/ui/components/ui/tabs";
import { sharedMarkdown } from "../docs/components/use-doc-collab";
import { COLLAB_FIELD } from "../editor/schema/codec";
import { useT } from "../i18n";

export type DocView = "map" | "text";

/** A doc with a map id and at least one component row, readable or not. */
function mapOf(content: string) {
  const map = parseMap(content);
  return map && (map.components.length > 0 || map.errors.length > 0) ? map : null;
}

/**
 * A map doc opens on its map. A doc that turns into a map while it is open
 * stays on its text: the view must not change under someone who is typing.
 */
export function useDocMap(content: string, linkedThread: string | null, document?: SharedDoc) {
  const storedMap = useMemo(() => mapOf(content), [content]);
  const liveDocument = storedMap ? document : undefined;
  const [shared, setShared] = useState<{ document: SharedDoc; content: string }>();
  useEffect(() => {
    if (!liveDocument) return;
    const body = liveDocument.getXmlFragment(COLLAB_FIELD);
    const update = () => setShared({ document: liveDocument, content: sharedMarkdown(liveDocument) });
    body.observeDeep(update);
    update();
    return () => body.unobserveDeep(update);
  }, [liveDocument]);

  const mapContent = shared && shared.document === liveDocument ? shared.content : content;
  const map = useMemo(() => (mapContent === content ? storedMap : mapOf(mapContent)), [mapContent, content, storedMap]);
  const [view, setView] = useState<DocView>(() => (map && !linkedThread ? "map" : "text"));
  useEffect(() => {
    if (linkedThread) setView("text");
  }, [linkedThread]);
  return { map, mapContent, view, setView, showMap: map !== null && view === "map" };
}

export function DocViewSwitch({ view, onChange }: { view: DocView; onChange: (view: DocView) => void }) {
  const { t } = useT("docs");
  return (
    <Tabs value={view} onValueChange={(value) => onChange(value as DocView)} className="mb-4">
      <TabsList aria-label={t(($) => $.map.view)}>
        <TabsTrigger value="map">{t(($) => $.map.view_map)}</TabsTrigger>
        <TabsTrigger value="text">{t(($) => $.map.view_text)}</TabsTrigger>
      </TabsList>
    </Tabs>
  );
}

/** Scrolls the text to the component id written on a Markdown line. */
export function revealMapLine(body: HTMLElement | null, content: string, line: number) {
  const lines = content.split("\n");
  const id = lines[line - 1]?.match(/`([a-z0-9-]+\/[a-z0-9-]+)`/)?.[1];
  if (!body || !id) return;
  // The id stands in several rows; take the one at the same position in the page.
  const nth = lines.slice(0, line - 1).join("\n").split(`\`${id}\``).length - 1;
  const codes = [...body.querySelectorAll("code")].filter((code) => code.textContent === id);
  (codes[nth] ?? codes[0])?.scrollIntoView({ block: "center" });
}
