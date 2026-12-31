// @vitest-environment jsdom
// The Maître Catalog read from git (issue #87): the branch the Fleet chose,
// the clone read without the network, a fetch that falls back to it, and
// the same markers of what changed as User Catalogs have.
import { beforeEach, describe, expect, it, vi } from "vitest";

const invoke = vi.fn();
vi.mock("@tauri-apps/api/core", () => ({ invoke: (...args: unknown[]) => invoke(...args) }));

import { create, toBinary } from "@bufbuild/protobuf";
import { CatalogSourceSchema, RecordSchema } from "@/gen/maitre/v1/fleet_pb";
import { catalogKey, type CatalogEntry } from "@/services";
import { changeCount, changesSince, markSeen } from "./catalogs";
import { CATALOG_SOURCE_KIND, MAITRE_CATALOG_URL, catalogBranch, fetchMaitre, fetchProblem, readMaitre } from "./maitreCatalog";

const source = (branch: string, deleted = false) => create(RecordSchema, { kind: CATALOG_SOURCE_KIND, id: "fleet", deleted, body: toBinary(CatalogSourceSchema, create(CatalogSourceSchema, { branch })) });
const entry = (id: string): CatalogEntry => ({ id, name: id, summary: "s", description: "", icon: "", category: "tools", image: "i", version: "1", exposure: "private", own_login: false, infrastructure: false, volumes: [], quadlet: "" });
const answer = (ids: string[], commit = "c0ffee", fetched = 1000, branch = "stable") => ({ index: { format: 1, entries: ids.map(entry), problems: [] }, commit, dir: "/data/catalogs/maitre", branch, fetched_unix_ms: fetched });

beforeEach(() => {
  invoke.mockReset();
  localStorage.clear();
});

describe("the Maître Catalog", () => {
  it("follows stable unless the Fleet chose main", () => {
    expect(catalogBranch(undefined)).toBe("stable");
    expect(catalogBranch([source("main")])).toBe("main");
    expect(catalogBranch([source("")])).toBe("stable");
    expect(catalogBranch([source("main", true)])).toBe("stable");
  });

  it("reads its clone as it is at start, and fetches the branch when asked", async () => {
    invoke.mockResolvedValue(answer(["jellyfin"]));
    const cached = await readMaitre("main");
    expect(invoke).toHaveBeenLastCalledWith("catalog_load", { source: { id: "maitre", folder: "", git_url: MAITRE_CATALOG_URL, git_branch: "main", cached: true } });
    // Its entries are the project's own: keyed by their id alone.
    expect(catalogKey(cached.entries[0])).toBe("jellyfin");
    expect(cached.fetchedUnixMs).toBe(1000);
    expect(cached.commit).toBe("c0ffee");
    await fetchMaitre("stable");
    expect(invoke).toHaveBeenLastCalledWith("catalog_load", { source: { id: "maitre", folder: "", git_url: MAITRE_CATALOG_URL, git_branch: "stable", cached: false } });
  });

  it("uses the clone when a fetch fails, saying why", async () => {
    invoke.mockImplementation(async (_cmd: string, a: { source: { cached: boolean } }) => {
      if (!a.source.cached) throw "fetch https://github.com/Onfire7/maitre-catalog: no network";
      return answer(["jellyfin"], "c0ffee", 500);
    });
    // Even the clone of the other branch, named for what it is.
    const l = await fetchMaitre("main");
    expect(l.catalog.gitBranch).toBe("stable");
    expect(l.entries.map((e) => e.id)).toEqual(["jellyfin"]);
    expect(l.fetchedUnixMs).toBe(500);
    expect(l.fetchError).toContain("no network");
  });

  it("fails when there is neither a fetch nor a clone, so the page can offer a retry", async () => {
    invoke.mockRejectedValue("no network");
    await expect(fetchMaitre("stable")).rejects.toThrow("no network");
  });

  it("says a missing branch plainly", () => {
    expect(fetchProblem("clone https://github.com/Onfire7/maitre-catalog: couldn't find remote ref \"refs/heads/stable\"", "stable")).toMatch(/has no stable branch yet/);
    expect(fetchProblem("clone x: reference not found", "stable")).toMatch(/has no stable branch yet/);
    expect(fetchProblem("dial tcp: no route to host", "stable")).toBe("dial tcp: no route to host");
  });

  it("marks what was added, changed and removed, as User Catalogs do", async () => {
    invoke.mockResolvedValue(answer(["a", "gone"]));
    const before = await fetchMaitre("stable");
    markSeen(before);
    invoke.mockResolvedValue(answer(["a", "new"]));
    const ch = changesSince(await fetchMaitre("stable"));
    expect(ch.added.map((e) => e.id)).toEqual(["new"]);
    expect(ch.removed).toEqual(["gone"]);
    expect(changeCount(ch)).toBe(2);
  });
});
