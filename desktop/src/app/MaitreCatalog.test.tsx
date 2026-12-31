// @vitest-environment jsdom
// The Maître Catalog on the Catalog page (issue #87): fetched as the page
// opens, with its revision and when it was fetched; "Fetching the Catalog…"
// and a retry before the first fetch that works; an entry merged since the
// last look marked as new after Refresh; and Services' icons from the clone.
import "@/test/dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { TooltipProvider } from "@/components/ui/tooltip";
import type { CatalogEntry } from "@/services";
import type { FleetSnapshot } from "@/fleet/useFleet";

const invoke = vi.fn();
vi.mock("@tauri-apps/api/core", () => ({ invoke: (...args: unknown[]) => invoke(...args) }));

import { CatalogPage } from "./CatalogPage";
import { CatalogProvider } from "./catalogContext";
import { ServiceIcon } from "./status";

const entry = (id: string, name: string): CatalogEntry => ({ id, name, summary: `${name} does things`, description: "", icon: `data:image/svg+xml;base64,${id}`, category: "tools", image: "i", version: "1", exposure: "private", own_login: false, infrastructure: false, volumes: [], quadlet: "" });
const snap = { records: [], specs: [], nodes: [], spaces: [], drives: [], devices: [], status: new Map() } as unknown as FleetSnapshot;

/** catalog_load as the helper answers: the clone (cached) and the network, each a list of entries or down. */
function helper(state: { clone?: CatalogEntry[]; remote?: CatalogEntry[]; commit?: string }) {
  invoke.mockImplementation(async (cmd: string, a: { source: { id: string; cached: boolean } }) => {
    if (cmd !== "catalog_load" || a.source.id !== "maitre") throw new Error(`unexpected ${cmd}`);
    const list = a.source.cached ? state.clone : state.remote;
    if (!list) throw a.source.cached ? "this Catalog has not been fetched on this computer yet" : "fetch https://github.com/Onfire7/maitre-catalog: dial tcp: no route to host";
    if (!a.source.cached) state.clone = list;
    return { index: { format: 1, entries: list }, commit: state.commit ?? "abcdef0123456789", dir: "/data/catalogs/maitre", branch: "stable", fetched_unix_ms: Date.now() - 120_000 };
  });
}

function page(children = <CatalogPage snap={snap} deviceId="me" onInstall={async () => {}} />) {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <TooltipProvider>
        <CatalogProvider records={snap.records} deviceId="me">
          {children}
        </CatalogProvider>
      </TooltipProvider>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  invoke.mockReset();
  localStorage.clear();
});

describe("the Maître Catalog page", () => {
  it("says it is fetching, with a retry, until a fetch works", async () => {
    const state: Parameters<typeof helper>[0] = {};
    helper(state);
    page();
    expect(screen.getByText("Fetching the Catalog…")).toBeTruthy();
    expect(await screen.findByText(/no route to host/)).toBeTruthy();
    expect(screen.queryByText("Nothing in the Catalog matches.")).toBeNull();
    state.remote = [entry("jellyfin", "Jellyfin")];
    fireEvent.click(screen.getByRole("button", { name: /Try again/ }));
    expect(await screen.findByText("Jellyfin")).toBeTruthy();
    expect(screen.getByText(/stable branch/)).toBeTruthy();
    expect(screen.getByText("abcdef01")).toBeTruthy();
    expect(screen.getByText(/fetched 2 min ago/)).toBeTruthy();
  });

  it("shows the clone when the network is down, saying so", async () => {
    helper({ clone: [entry("jellyfin", "Jellyfin")] });
    page();
    expect(await screen.findByText("Jellyfin")).toBeTruthy();
    expect(await screen.findByText(/Could not fetch it now: .*no route to host/)).toBeTruthy();
  });

  it("marks an entry merged since the last look as new after Refresh", async () => {
    const state: Parameters<typeof helper>[0] = { remote: [entry("jellyfin", "Jellyfin")] };
    helper(state);
    page();
    const card = await screen.findByText("Jellyfin");
    expect(within(card.closest("button")!).queryByText("new")).toBeNull();
    state.remote = [entry("jellyfin", "Jellyfin"), entry("t3-code", "T3 Code")];
    state.commit = "fedcba9876543210";
    fireEvent.click(screen.getByRole("button", { name: /Refresh/ }));
    const added = await screen.findByText("T3 Code");
    expect(within(added.closest("button")!).getByText("new")).toBeTruthy();
    expect(screen.getByText(/Maître Catalog/, { selector: "b" })).toBeTruthy();
    expect(screen.getByText(/changed since you last looked: 1 new/)).toBeTruthy();
    expect(screen.getByText("fedcba98")).toBeTruthy();
  });

  it("gives an installed Service its icon from the clone, with no network, and a generic one before", async () => {
    helper({});
    const { container, unmount } = page(<ServiceIcon catalogId="jellyfin" word="Online" />);
    await waitFor(() => expect(invoke).toHaveBeenCalled());
    expect(container.querySelector("img")).toBeNull();
    unmount();
    helper({ clone: [entry("jellyfin", "Jellyfin")] });
    const again = page(<ServiceIcon catalogId="jellyfin" word="Online" />);
    await waitFor(() => expect(again.container.querySelector("img")?.getAttribute("src")).toBe("data:image/svg+xml;base64,jellyfin"));
  });

  it("shows the clone at start before the network answers, then what was fetched", async () => {
    helper({ clone: [entry("jellyfin", "Jellyfin")], remote: [entry("jellyfin", "Jellyfin"), entry("memos", "Memos")] });
    const answer = invoke.getMockImplementation()!;
    let online = () => {};
    const network = new Promise<void>((r) => (online = r));
    invoke.mockImplementation(async (cmd: string, a: { source: { cached: boolean } }) => {
      if (!a.source.cached) await network;
      return answer(cmd, a);
    });
    const { container } = page(<><ServiceIcon catalogId="jellyfin" word="Online" /><ServiceIcon catalogId="memos" word="Online" /></>);
    await waitFor(() => expect(container.querySelectorAll("img").length).toBe(1));
    online();
    await waitFor(() => expect(container.querySelectorAll("img").length).toBe(2));
    expect(invoke.mock.calls.map((c) => c[1].source.cached)).toEqual([true, false]);
  });
});
