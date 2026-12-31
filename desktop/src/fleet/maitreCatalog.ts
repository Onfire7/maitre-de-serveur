// The Maître Catalog (issue #87): the project's own Catalog, read from git
// like a User Catalog (id "maitre") instead of bundled into the app, so a
// new entry reaches every Console without a Desktop release. The Fleet
// follows `stable` (moved only by a fast-forward from `main`) or `main`,
// as its kind "catalog_source" record says, signed by a Trusted Device.
//
// The clone in this app's data folder is the cache. At start the Console
// reads it as it is, with no network, then fetches the branch once; the
// Catalog page fetches it again when it opens (at most every five minutes)
// or on Refresh. There is no timer. A fetch that loads always replaces what
// was there; one that fails leaves the clone, whichever branch it holds.
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { invoke } from "@tauri-apps/api/core";
import { create, fromBinary, toBinary } from "@bufbuild/protobuf";
import { CatalogSourceSchema, type Record as Rec } from "@/gen/maitre/v1/fleet_pb";
import { UserCatalogSchema } from "@/gen/maitre/v1/service_pb";
import type { CatalogIndex } from "@/services";
import type { Target } from "@/transport";
import type { LoadedCatalog, Problem } from "./catalogs";
import { currentRecord, putSigned } from "./sign";

export const MAITRE_CATALOG_ID = "maitre";
export const MAITRE_CATALOG_URL = "https://github.com/Onfire7/maitre-catalog";
export const CATALOG_SOURCE_KIND = "catalog_source";
export const CATALOG_SOURCE_ID = "fleet";

export type CatalogBranch = "stable" | "main";

/** The branch the Fleet follows: stable unless it chose main. */
export function catalogBranch(records: Rec[] | undefined): CatalogBranch {
  const r = currentRecord(records, CATALOG_SOURCE_KIND, CATALOG_SOURCE_ID);
  if (!r || r.deleted) return "stable";
  try {
    return fromBinary(CatalogSourceSchema, r.body).branch === "main" ? "main" : "stable";
  } catch {
    return "stable";
  }
}

/** Choose the Fleet's branch, signed by this device. */
export async function saveCatalogBranch(t: Target, records: Rec[] | undefined, branch: CatalogBranch) {
  const body = toBinary(CatalogSourceSchema, create(CatalogSourceSchema, { branch }));
  await putSigned(t, { kind: CATALOG_SOURCE_KIND, id: CATALOG_SOURCE_ID, body }, currentRecord(records, CATALOG_SOURCE_KIND, CATALOG_SOURCE_ID));
}

const maitreCatalog = (branch: CatalogBranch) => create(UserCatalogSchema, { id: MAITRE_CATALOG_ID, name: "Maître Catalog", gitUrl: MAITRE_CATALOG_URL, gitBranch: branch });

const message = (e: unknown) => String((e as Error)?.message ?? e);

async function load(branch: CatalogBranch, cached: boolean): Promise<LoadedCatalog> {
  const res = await invoke<{ index: CatalogIndex & { problems?: Problem[] }; commit: string; dir: string; branch: string; fetched_unix_ms: number }>("catalog_load", {
    source: { id: MAITRE_CATALOG_ID, folder: "", git_url: MAITRE_CATALOG_URL, git_branch: branch, cached },
  });
  // The project's own entries carry no `catalog`, so a Service names them by id alone.
  return { catalog: maitreCatalog(res.branch === "main" ? "main" : "stable"), entries: res.index.entries, problems: res.index.problems ?? [], commit: res.commit, dir: res.dir, fetchedUnixMs: res.fetched_unix_ms };
}

/** The clone as it is, without the network; fails before the first fetch. */
export function readMaitre(branch: CatalogBranch): Promise<LoadedCatalog> {
  return load(branch, true);
}

/**
 * The branch fetched, or the clone with why the fetch failed. Fails only
 * when there is no clone to fall back on.
 */
export async function fetchMaitre(branch: CatalogBranch): Promise<LoadedCatalog> {
  try {
    return await load(branch, false);
  } catch (e) {
    const why = fetchProblem(message(e), branch);
    try {
      return { ...(await readMaitre(branch)), fetchError: why };
    } catch {
      throw new Error(why);
    }
  }
}

/** A fetch's error as the Catalog page says it. */
export function fetchProblem(err: string, branch: CatalogBranch): string {
  if (/couldn't find remote ref|reference not found|remote branch .* not found/i.test(err)) {
    return `The Maître Catalog has no ${branch} branch yet. Choose main under Preferences, or try again once it exists.`;
  }
  return err;
}

const CLONE = ["maitreCatalog", "clone"];

/** The Maître Catalog as this Console has it: the clone, then the branch fetched. */
export function useMaitreCatalog(records: Rec[] | undefined) {
  const qc = useQueryClient();
  const branch = catalogBranch(records);
  // Wait for the Fleet's records: before them the branch is not known.
  const ready = records !== undefined;
  const clone = { queryKey: CLONE, staleTime: Infinity, retry: false, queryFn: () => readMaitre(branch) };
  const cached = useQuery({ ...clone, enabled: ready });
  const fetched = useQuery({
    queryKey: ["maitreCatalog", "fetched", branch],
    enabled: ready,
    // A fetch that fell back on the clone is tried again when next looked at.
    staleTime: (q) => (q.state.data?.fetchError ? 0 : 5 * 60_000),
    retry: false,
    queryFn: async () => {
      // The clone is read first, so it shows without waiting for the network.
      await qc.fetchQuery(clone).catch(() => {});
      const l = await fetchMaitre(branch);
      if (!l.fetchError) qc.setQueryData(CLONE, l);
      return l;
    },
  });
  return {
    branch,
    data: fetched.data ?? cached.data,
    fetching: fetched.isFetching,
    /** Why the fetch failed with no clone to show instead. */
    error: fetched.error ? message(fetched.error) : undefined,
    refresh: () => fetched.refetch(),
  };
}
