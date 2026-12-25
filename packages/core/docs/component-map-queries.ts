import { queryOptions } from "@tanstack/react-query";
import { api } from "../api";
import { parseMap } from "./component-map";
import { docKeys } from "./queries";

/**
 * The map that holds a component. An edge names a component of another map by
 * id only, so the doc is found by search and then read.
 */
export function componentOwnerOptions(wsId: string, componentId: string) {
  return queryOptions({
    queryKey: [...docKeys.all(wsId), "component-owner", componentId],
    queryFn: async () => {
      // A map that only points to the component matches too, hence several hits.
      const { docs } = await api.searchDocs({ q: `\`${componentId}\``, limit: 5 });
      for (const hit of docs) {
        const doc = await api.getDoc(hit.id);
        const found = parseMap(doc.content)?.components.find((c) => c.id === componentId);
        if (found) return { docId: doc.id, docTitle: doc.title, name: found.name };
      }
      return null;
    },
    staleTime: 30_000,
  });
}
