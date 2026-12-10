// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from "vitest";
import { create, toBinary } from "@bufbuild/protobuf";
import { EntryNodeSchema, FleetDomainSchema, RecordSchema } from "@/gen/maitre/v1/fleet_pb";
import type { FleetSnapshot } from "./useFleet";
import { PublicSettingsSchema } from "@/gen/maitre/v1/service_pb";
import { acmeEmail, domainAddr, domainAddrs, domainOrder, domainOver, domainsOf, fleetDomain, fleetDomainName, fleetDomainNames, holderOf, rememberDomain, validDomain } from "./domain";

function snapWith(app: boolean, holder?: string): FleetSnapshot {
  const body = toBinary(FleetDomainSchema, create(FleetDomainSchema, { domain: "home.example.com", app: create(EntryNodeSchema, { enabled: app }) }));
  const status = new Map([
    ["a", { entries: [] }],
    ["b", { entries: holder === "b" ? [{ role: "app", state: "forwarded 7443/tcp at eero" }] : [] }],
  ]);
  return { records: [create(RecordSchema, { kind: "fleet_domain", id: "fleet", body })], status } as unknown as FleetSnapshot;
}

beforeEach(() => localStorage.clear());

describe("the Fleet's domain", () => {
  it("is remembered for a start away from home only when the app's forward is on", () => {
    rememberDomain(snapWith(false));
    expect(domainAddr()).toBe("");
    expect(fleetDomainName()).toBe("home.example.com");
    rememberDomain(snapWith(true, "b"));
    expect(domainAddr()).toBe("home.example.com:7443");
  });

  it("tries the Node that held the app's forward first", () => {
    rememberDomain(snapWith(true, "b"));
    expect(domainOrder(["a", "b", "c"])).toEqual(["b", "a", "c"]);
    expect(holderOf(snapWith(true, "b"), "app")).toEqual({ nodeId: "b", state: "forwarded 7443/tcp at eero" });
    expect(holderOf(snapWith(true, "b"), "web")).toBeUndefined();
  });

  it("takes names on the internet only", () => {
    expect(validDomain("home.example.com")).toBe(true);
    expect(validDomain("nas.local")).toBe(false);
    expect(validDomain("Home.Example.com")).toBe(false);
    expect(validDomain("localhost")).toBe(false);
  });
});

describe("a Fleet with several domains (332)", () => {
  const snapOf = (app: boolean, moreDomains: string[]): FleetSnapshot => {
    const body = toBinary(FleetDomainSchema, create(FleetDomainSchema, { domain: "home.example.com", moreDomains, app: create(EntryNodeSchema, { enabled: app }) }));
    return { records: [create(RecordSchema, { kind: "fleet_domain", id: "fleet", body })], status: new Map() } as unknown as FleetSnapshot;
  };

  it("has its main domain first, then the further ones, none twice", () => {
    const snap = snapOf(true, [" Example.ORG ", "home.example.com", "", "example.net"]);
    expect(domainsOf(fleetDomain(snap.records))).toEqual(["home.example.com", "example.org", "example.net"]);
    expect(domainsOf(undefined)).toEqual([]);
  });

  it("is reached at any of them away from home, the main one first", () => {
    rememberDomain(snapOf(true, ["example.org"]));
    expect(domainAddrs()).toEqual(["home.example.com:7443", "example.org:7443"]);
    expect(domainAddr()).toBe("home.example.com:7443");
    expect(fleetDomainNames()).toEqual(["home.example.com", "example.org"]);
    expect(fleetDomainName()).toBe("home.example.com");
    rememberDomain(snapOf(false, ["example.org"]));
    expect(domainAddrs()).toEqual([]);
    expect(fleetDomainNames()).toEqual(["home.example.com", "example.org"]);
  });

  it("reads what a Console from before kept as its one domain", () => {
    localStorage.setItem("maitre.fleet.domain", "home.example.com");
    localStorage.setItem("maitre.fleet.domainName", "home.example.com");
    expect(domainAddrs()).toEqual(["home.example.com:7443"]);
    expect(fleetDomainNames()).toEqual(["home.example.com"]);
  });

  it("knows which domain's wildcard record covers a name", () => {
    const domains = ["home.example.com", "example.org"];
    expect(domainOver("blog.example.org", domains)).toBe("example.org");
    expect(domainOver("a.b.home.example.com", domains)).toBe("home.example.com");
    expect(domainOver("example.org", domains)).toBe("");
    expect(domainOver("blog.elsewhere.net", domains)).toBe("");
  });
});

describe("the certificate email", () => {
  it("is the Fleet's public_settings, ignoring a deleted one", () => {
    const rec = (deleted: boolean) => create(RecordSchema, { kind: "public_settings", id: "fleet", deleted, body: toBinary(PublicSettingsSchema, create(PublicSettingsSchema, { acmeEmail: "me@example.com" })) });
    expect(acmeEmail([rec(false)])).toBe("me@example.com");
    expect(acmeEmail([rec(true)])).toBe("");
    expect(acmeEmail(undefined)).toBe("");
  });
});
