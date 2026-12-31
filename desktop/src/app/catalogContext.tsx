// The Catalog entries this Console has loaded (issue #87), for anything that
// shows a Service's entry: its icon, summary, settings' labels. The Maître
// Catalog comes from its clone, read at start with no network; User
// Catalogs (plan C9) from their own reads. Before the Maître Catalog has
// been fetched once there are no entries, and Services show a generic icon.
import { createContext, useContext, useMemo, type ReactNode } from "react";
import type { Record as Rec } from "@/gen/maitre/v1/fleet_pb";
import { catalogKey, type CatalogEntry } from "@/services";
import { useCatalogs, type LoadedCatalog } from "@/fleet/catalogs";
import { useMaitreCatalog } from "@/fleet/maitreCatalog";

interface Loaded {
  /** Every loaded entry by catalogKey, the id a Service's spec names it by. */
  byId: Map<string, CatalogEntry>;
  /** The Maître Catalog, once read. */
  maitre?: LoadedCatalog;
}

const CatalogContext = createContext<Loaded>({ byId: new Map() });

export function CatalogProvider({ records, deviceId, children }: { records: Rec[] | undefined; deviceId: string; children: ReactNode }) {
  const maitre = useMaitreCatalog(records);
  const user = useCatalogs(records, deviceId);
  const value = useMemo(() => {
    const byId = new Map<string, CatalogEntry>();
    for (const e of maitre.data?.entries ?? []) byId.set(catalogKey(e), e);
    for (const l of user.data ?? []) for (const e of l.entries) byId.set(catalogKey(e), e);
    return { byId, maitre: maitre.data };
  }, [maitre.data, user.data]);
  return <CatalogContext.Provider value={value}>{children}</CatalogContext.Provider>;
}

/** A Service's Catalog entry, by the id its spec names it by; undefined until loaded. */
export function useCatalogEntry(catalogId: string): CatalogEntry | undefined {
  return useContext(CatalogContext).byId.get(catalogId);
}

/** The Maître Catalog as loaded, for its credits. */
export function useLoadedMaitre(): LoadedCatalog | undefined {
  return useContext(CatalogContext).maitre;
}
