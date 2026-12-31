// @vitest-environment jsdom
// Issue #87: Preferences chooses which branch of the Maître Catalog the
// Fleet follows, as a record signed by this device and put through the anchor.
import "@/test/dom";
import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { create, fromBinary, toBinary } from "@bufbuild/protobuf";
import { CatalogSourceSchema, RecordSchema, type Record as Rec } from "@/gen/maitre/v1/fleet_pb";
import type { FleetSnapshot } from "@/fleet/useFleet";
import type { DeviceInfo } from "@/state";

const put = vi.fn(async () => undefined);
vi.mock("@/fleet/sign", async (orig) => ({ ...(await orig<typeof import("@/fleet/sign")>()), putSigned: (...a: unknown[]) => put(...(a as [])) }));

import { PreferencesDialog } from "./Preferences";

const A = "a".repeat(64);
const source = (branch: string) => create(RecordSchema, { kind: "catalog_source", id: "fleet", ownerNodeId: A, body: toBinary(CatalogSourceSchema, create(CatalogSourceSchema, { branch })) });
const snap = (records: Rec[]) => ({ anchor: { addr: "192.168.4.74:7443", nodeId: A }, records }) as unknown as FleetSnapshot;
const device = { fingerprint: "f".repeat(64), public_key_path: "/k" } as DeviceInfo;
const prefs = (s?: FleetSnapshot) => render(<QueryClientProvider client={new QueryClient()}><PreferencesDialog open onClose={() => {}} device={device} snap={s} onAddDev={() => {}} /></QueryClientProvider>);

describe("the Catalog branch in Preferences", () => {
  it("shows stable until the Fleet chose main, and writes main signed through the anchor", async () => {
    prefs(snap([]));
    expect(screen.getByRole("button", { name: "Stable" }).getAttribute("aria-pressed")).toBe("true");
    fireEvent.click(screen.getByRole("button", { name: "Main" }));
    await waitFor(() => expect(put).toHaveBeenCalled());
    const [target, rec] = put.mock.calls[0] as unknown as [{ addr: string; fingerprint: string }, { kind: string; id: string; body: Uint8Array }];
    expect(target).toEqual({ addr: "192.168.4.74:7443", fingerprint: A });
    expect(rec.kind).toBe("catalog_source");
    expect(rec.id).toBe("fleet");
    expect(fromBinary(CatalogSourceSchema, rec.body).branch).toBe("main");
  });

  it("shows the Fleet's choice, and cannot choose without a Fleet", () => {
    const { unmount } = prefs(snap([source("main")]));
    expect(screen.getByRole("button", { name: "Main" }).getAttribute("aria-pressed")).toBe("true");
    unmount();
    prefs(undefined);
    expect((screen.getByRole("button", { name: "Main" }) as HTMLButtonElement).disabled).toBe(true);
  });
});
