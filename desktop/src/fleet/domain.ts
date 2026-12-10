// The Fleet's own domain (decision 218): the app reaches the Fleet at
// <domain>:7443 through whichever Node holds the "app" role, and Caddy on
// the "web" Node answers Services published at <service>.<domain>. Kept on
// this device too, so a Console started away from home knows where to go
// before it has read the Fleet.
//
// Decision 332: the Fleet has several domains. Its main one is the one a
// new Service's address defaults to; the app is reached at any of them, and
// a Service is published under any.
import { fromBinary } from "@bufbuild/protobuf";
import { FleetDomainSchema, type FleetDomain, type Record as Rec } from "@/gen/maitre/v1/fleet_pb";
import { PublicSettingsSchema } from "@/gen/maitre/v1/service_pb";
import type { FleetSnapshot } from "./useFleet";

export const DOMAIN_KIND = "fleet_domain";
export const APP_PORT = 7443;
export type Role = "app" | "web";

const DOMAIN_KEY = "maitre.fleet.domain";
const HOLDER_KEY = "maitre.fleet.appHolder";
const NAME_KEY = "maitre.fleet.domainName";
const LINKS_KEY = "maitre.fleet.domainLinks";

/** The Fleet's one email for Let's Encrypt (decision 114), kept in public_settings. */
export function acmeEmail(records: Rec[] | undefined): string {
  const r = records?.find((x) => x.kind === "public_settings" && !x.deleted);
  return r ? fromBinary(PublicSettingsSchema, r.body).acmeEmail : "";
}

export function fleetDomain(records: Rec[] | undefined): FleetDomain | undefined {
  const r = records?.find((x) => x.kind === DOMAIN_KIND && !x.deleted);
  return r ? fromBinary(FleetDomainSchema, r.body) : undefined;
}

/** A Fleet's domains: its main one, then the further ones (decision 332). */
export function domainsOf(d: Pick<FleetDomain, "domain" | "moreDomains"> | undefined): string[] {
  const out: string[] = [];
  for (const x of [d?.domain ?? "", ...(d?.moreDomains ?? [])]) {
    const n = x.trim().toLowerCase();
    if (n && !out.includes(n)) out.push(n);
  }
  return out;
}

/** The domain a name on the internet is under, of these; "" for none. A
 * name under a domain is covered by that domain's *.domain record. */
export function domainOver(host: string, domains: string[]): string {
  return domains.find((d) => host.endsWith(`.${d}`)) ?? "";
}

/** Which Node holds a role and how its forwarding stands, from gossip. */
export function holderOf(snap: FleetSnapshot | undefined, role: Role): { nodeId: string; state: string } | undefined {
  for (const [nodeId, st] of snap?.status ?? []) {
    const h = st.entries?.find((e) => e.role === role);
    if (h) return { nodeId, state: h.state };
  }
  return undefined;
}

/** Remembers the domains and the app's Node for the next start away from
 * home. Each is kept as a list with spaces between, so what a Console from
 * before several domains kept still reads as its one. */
export function rememberDomain(snap: FleetSnapshot) {
  const d = fleetDomain(snap.records);
  const names = domainsOf(d).join(" ");
  const app = d?.app?.enabled ? names : "";
  try {
    if (app) localStorage.setItem(DOMAIN_KEY, app);
    else localStorage.removeItem(DOMAIN_KEY);
    if (names) localStorage.setItem(NAME_KEY, names);
    else localStorage.removeItem(NAME_KEY);
    if (d?.domain && d.domainLinks) localStorage.setItem(LINKS_KEY, "1");
    else localStorage.removeItem(LINKS_KEY);
    const h = holderOf(snap, "app");
    if (h) localStorage.setItem(HOLDER_KEY, h.nodeId);
  } catch {
    /* no storage */
  }
}

function kept(key: string): string[] {
  try {
    return (localStorage.getItem(key) ?? "").split(" ").filter(Boolean);
  } catch {
    return [];
  }
}

/** The addresses the app tries when no Node answers at home: <domain>:7443
 * for each of the Fleet's domains, the main one first. */
export function domainAddrs(): string[] {
  return kept(DOMAIN_KEY).map((d) => `${d}:${APP_PORT}`);
}

/** The first of domainAddrs, or "". */
export function domainAddr(): string {
  return domainAddrs()[0] ?? "";
}

/** Node ids in the order to try through the domain: the last holder first. */
export function domainOrder(ids: string[]): string[] {
  let first = "";
  try {
    first = localStorage.getItem(HOLDER_KEY) ?? "";
  } catch {
    /* no storage */
  }
  return [...ids].sort((a, b) => Number(b === first) - Number(a === first));
}

const hostRE = /^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$/;

/** A usable public name, as the Node checks it (direct.ValidHost). */
export function validDomain(h: string): boolean {
  if ([".local", ".localhost", ".home.arpa", ".internal", ".lan"].some((s) => h.endsWith(s))) return false;
  return h.length <= 253 && hostRE.test(h);
}

/** Whether Service links use their address at the domain, at home too
 * (decision 329), as last read. */
export function domainLinks(): boolean {
  try {
    return localStorage.getItem(LINKS_KEY) === "1";
  } catch {
    return false;
  }
}

/** The Fleet's domains as last read, the main one first: Services publish
 * under them. */
export function fleetDomainNames(): string[] {
  return kept(NAME_KEY);
}

/** The Fleet's main domain as last read, "" for none. */
export function fleetDomainName(): string {
  return fleetDomainNames()[0] ?? "";
}
