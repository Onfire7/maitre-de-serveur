// @vitest-environment jsdom
// Decision 332: the Remote tab keeps several domains for the Fleet, the
// main one and further ones, each with its two DNS records.
import "@/test/dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { create, toBinary, fromBinary } from "@bufbuild/protobuf";
import { EntryNodeSchema, FleetDomainSchema, NodeSchema, RecordSchema, type Record as Rec } from "@/gen/maitre/v1/fleet_pb";
import type { FleetSnapshot } from "@/fleet/useFleet";

const put = vi.fn(async () => undefined);
vi.mock("@/fleet/sign", async (orig) => ({ ...(await orig<typeof import("@/fleet/sign")>()), putSigned: (...a: unknown[]) => put(...(a as [])) }));
// No Node to ask for the home's public address.
vi.mock("@/transport", () => ({
  transportFor: () => ({
    unary: async () => {
      throw new Error("offline");
    },
    stream: async () => {
      throw new Error("offline");
    },
  }),
}));

import { DomainSection } from "./DomainSection";

const A = "a".repeat(64);
const record = (domain: string, moreDomains: string[]): Rec =>
  create(RecordSchema, { kind: "fleet_domain", id: "fleet", ownerNodeId: A, body: toBinary(FleetDomainSchema, create(FleetDomainSchema, { domain, moreDomains, web: create(EntryNodeSchema, { enabled: true }) })) });
const snap = (records: Rec[]) => ({ anchor: { addr: "192.168.4.74:7443", nodeId: A }, nodes: [create(NodeSchema, { nodeId: A, name: "Boulder" })], records, status: new Map(), specs: [] }) as unknown as FleetSnapshot;
const show = (records: Rec[]) =>
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <DomainSection snap={snap(records)} />
    </QueryClientProvider>,
  );
/** The FleetDomain last written. */
const written = async () => {
  await waitFor(() => expect(put).toHaveBeenCalled());
  const [, rec] = put.mock.calls[put.mock.calls.length - 1] as unknown as [unknown, { kind: string; id: string; body: Uint8Array }];
  expect(rec.kind).toBe("fleet_domain");
  expect(rec.id).toBe("fleet");
  const d = fromBinary(FleetDomainSchema, rec.body);
  return { domain: d.domain, more: d.moreDomains, web: !!d.web?.enabled };
};

beforeEach(() => put.mockClear());

describe("the Fleet's domains on the Remote tab (332)", () => {
  it("lists the two DNS records of every domain", () => {
    show([record("home.example.com", ["example.org"])]);
    for (const name of ["home.example.com", "*.home.example.com", "*.example.org"]) expect(screen.getAllByText(name).length).toBeGreaterThan(0);
    expect(screen.getByText("Services at your domains")).toBeTruthy();
    expect(screen.getByText(/published at name\.home\.example\.com or name\.example\.org/)).toBeTruthy();
  });

  it("offers nothing more before there is a first domain", () => {
    show([]);
    expect(screen.queryByLabelText("More domains")).toBeNull();
    expect(screen.getByText("Services at your domain")).toBeTruthy();
  });

  it("adds a further domain, lower-case, and not one it has", async () => {
    show([record("home.example.com", ["example.org"])]);
    const input = screen.getByLabelText("More domains") as HTMLInputElement;
    const add = screen.getByRole("button", { name: "Add" }) as HTMLButtonElement;
    expect(add.disabled).toBe(true);
    fireEvent.change(input, { target: { value: "example.org" } });
    expect(screen.getByText("example.org is one of your domains already.")).toBeTruthy();
    expect(add.disabled).toBe(true);
    fireEvent.change(input, { target: { value: "nas.local" } });
    expect(add.disabled).toBe(true);
    fireEvent.change(input, { target: { value: " Example.NET. " } });
    expect(add.disabled).toBe(false);
    fireEvent.click(add);
    // The forwards and the rest of the record are kept.
    expect(await written()).toEqual({ domain: "home.example.com", more: ["example.org", "example.net"], web: true });
  });

  it("makes a further domain the main one, the old main one staying", async () => {
    show([record("home.example.com", ["example.org", "example.net"])]);
    fireEvent.click(screen.getAllByRole("button", { name: "Make main" })[1]);
    expect(await written()).toEqual({ domain: "example.net", more: ["home.example.com", "example.org"], web: true });
  });

  it("removes a further domain, and puts the next in the main one's place when that goes", async () => {
    show([record("home.example.com", ["example.org", "example.net"])]);
    fireEvent.click(screen.getByRole("button", { name: "Remove example.org" }));
    expect(await written()).toEqual({ domain: "home.example.com", more: ["example.net"], web: true });
    put.mockClear();
    fireEvent.change(screen.getByLabelText("Domain"), { target: { value: "" } });
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    expect(await written()).toEqual({ domain: "example.org", more: ["example.net"], web: true });
  });

  it("moves a further domain up when it is typed as the main one", async () => {
    show([record("home.example.com", ["example.org"])]);
    fireEvent.change(screen.getByLabelText("Domain"), { target: { value: "example.org" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await written()).toEqual({ domain: "example.org", more: [], web: true });
  });
});
