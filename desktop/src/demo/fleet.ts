// The demo Fleet's state and its clockwork (decision 153). Two Nodes, five
// Services in mixed states, two Spaces, Drives with unsorted files, a device
// asking to join. `tick()` advances the script one second; the transport in
// ./transport.ts answers RPCs from this state, and `window.demo` exposes it
// so a prototype can be nudged from the console.
import { create, toBinary, fromBinary, type MessageInitShape } from "@bufbuild/protobuf";
import {
  FleetDomainSchema,
  FleetSchema,
  FleetSettingsSchema,
  GrantSchema,
  GrantsNeededSchema,
  type GrantsNeeded,
  NodeSchema,
  UpdateRun_Outcome,
  TrustedDeviceSchema,
  UpdatePolicySchema,
  type Record as Rec,
  RecordSchema,
  UpdateRunSchema,
} from "@/gen/maitre/v1/fleet_pb";
import { ServiceSpecSchema, ServiceStatus_State, type ServiceSpec, type ServiceStatus, PublicSettingsSchema, UserCatalogsSchema } from "@/gen/maitre/v1/service_pb";
import { MY_FOLDER } from "./catalogs";
import { DOMAIN_KIND, domainsOf } from "@/fleet/domain";
import { scenario, tickProtection, type DemoDrain, type NodeParity } from "./protection";
import { DriveRecordSchema, SpaceSchema, type Drive, type Space, type DriveRecord } from "@/gen/maitre/v1/storage_pb";
import type { NodeMetrics } from "@/gen/maitre/v1/node_pb";
import { UpdateStatus_State, type UpdateStatus } from "@/gen/maitre/v1/node_pb";
import { JobPhaseSchema, type Entry, type Job, type MoveRequest } from "@/gen/maitre/v1/files_pb";
import { TailscaleConfigSchema } from "@/gen/maitre/v1/tailscale_pb";
import bundledCatalog from "@/catalog/index.json";
import { isScratch, scratchSpace, unprotected } from "@/scratch";

export const NODE_A = "a1".repeat(32);
export const NODE_B = "b2".repeat(32);
export const DEVICE_ID = "c3".repeat(32);
export const RECOVERY_ID = "d4".repeat(32);
export const INSTALLER_ID = "e5".repeat(32);
export const FLEET_ID = "f6".repeat(16);

const GiB = 1024 ** 3;

/** The demo Node's grant record id; the real one is the server's GrantID. */
export const grantId = (nodeId: string, service: string, option: string, component = "") => `${nodeId.slice(0, 8)}/${service}/${component ? `${component}/` : ""}${option}`;

const repository = (image: string) => image.replace(/@.*$/, "").replace(/:[^/:]*$/, "");

const PROTECTED = /^(AddCapability|AddDevice|PodmanArgs|GlobalArgs|SecurityLabelDisable|SeccompProfile|Sysctl|Privileged|Pid|Ipc|UserNS)=|^Network=(host|lan)$|^Volume=\//;

/**
 * The protected options of a Quadlet (decision 189), worded as the Node
 * words them, roughly: the demo has no classifier of its own.
 */
/**
 * A Catalog template with its features and settings filled in, as far as
 * the demo needs (G9): {{ if .Grants.x }}…{{ else }}…{{ end }},
 * {{ with .Settings.K }}…{{ . }}…{{ end }} and {{ .Settings.K }}; other
 * fields stay as they are.
 */
export function renderDemo(tmpl: string, spec: Pick<ServiceSpec, "optionalGrants" | "settings">): string {
  const tokens = tmpl.split(/(\{\{-?\s*.*?\s*-?\}\})/);
  let i = 0;
  const block = (dot: string): string => {
    let out = "";
    while (i < tokens.length) {
      const t = tokens[i];
      const m = /^\{\{-?\s*(.*?)\s*-?\}\}$/.exec(t);
      if (!m) {
        out += t;
        i++;
        continue;
      }
      const action = m[1];
      if (action === "end" || action === "else") return out;
      i++;
      const cond = /^(if|with) \.(Grants|Settings)\.(\w+)$/.exec(action);
      if (cond) {
        const value = cond[2] === "Grants" ? (spec.optionalGrants[cond[3]] ? "true" : "") : (spec.settings[cond[3]] ?? "");
        const yes = block(cond[1] === "with" ? value : dot);
        let no = "";
        if (tokens[i] && /\{\{-?\s*else\s*-?\}\}/.test(tokens[i])) {
          i++;
          no = block(dot);
        }
        i++; // end
        out += value ? yes : no;
      } else if (action === ".") out += dot;
      else if (/^\.Settings\.(\w+)$/.test(action)) out += spec.settings[action.slice(10)] ?? "";
      else out += t;
    }
    return out;
  };
  return block("");
}

/** The unit files the demo Node would write for a spec, with each line's
 * source, as the Node's own renderer reports them (ADR 0010): the
 * bundle's template, then the person's overrides, then the agent's own
 * lines. Faithful in shape, not in every detail; the demo has no Podman. */
export function demoUnits(spec: ServiceSpec, tunnelFor: ServiceSpec[] = []): { name: string; body: string; sources: string[] }[] {
  const multi = spec.components.length > 0;
  const parts = multi ? spec.components.map((c) => ({ name: c.name, image: c.image, quadlet: c.quadlet })) : [{ name: "", image: spec.image, quadlet: spec.quadlet }];
  const pages = spec.pages.length ? spec.pages : spec.webPort ? [{ name: "web", component: spec.webComponent, port: spec.webPort, hostPort: spec.webHostPort }] : [];
  const webComponent = pages[0]?.component ?? spec.webComponent;
  const out: { name: string; body: string; sources: string[] }[] = [];
  if (multi) out.push(lines([[`# Generated by Maître for Service "${spec.name}". Do not edit.`, "agent"], ["[Network]", "agent"], [`NetworkName=maitre-${spec.name}`, "agent"], ["Options=isolate=true", "agent"], ["DNS=10.90.0.2", "agent"]], `maitre-${spec.name}.network`));
  for (const part of parts) {
    const rows: [string, string][] = [];
    const add = (text: string) => rows.push([text, "agent"]);
    add(`# Generated by Maître for Service "${spec.name}"${part.name ? ` component "${part.name}"` : ` (Catalog entry "${spec.catalogId}")`}. Do not edit.`);
    add("[Unit]");
    add(`Description=Maître Service ${spec.name}${part.name ? ` (${part.name})` : ""}`);
    if (multi) add(`PartOf=${spec.name}.target`);
    if (spec.networkKind === "tunnel") {
      add(`BindsTo=${spec.networkTarget}.service`);
      add(`After=${spec.networkTarget}.service`);
    }
    for (const d of tunnelFor) add(`Wants=${d.name}.service`);
    add("");
    // The template, then the overrides of this component. The fields
    // renderDemo leaves (it only reads conditionals) are filled in, so the
    // Setup page shows a unit and not a template.
    const body = fillFields(renderDemo(part.quadlet, spec), spec, part.image).replace(/\n+$/, "");
    for (const l of body.split("\n")) rows.push([l, "template"]);
    if (spec.networkKind === "tunnel" || spec.networkKind === "host") {
      for (let i = rows.length - 1; i >= 0; i--) {
        const key = rows[i][0].split("=")[0]?.trim();
        if (rows[i][1] === "template" && (key === "Network" || key === "PublishPort" || (spec.networkKind === "tunnel" && key === "HostName"))) rows.splice(i, 1);
      }
      if (spec.networkKind === "host") add("Network=host");
    }
    // Decision 327: an address of its own on the home network, beside the
    // shared network it keeps. Nothing of it is published on the Node.
    if (spec.networkKind === "lan") {
      for (let i = rows.length - 1; i >= 0; i--) {
        if (rows[i][1] === "template" && rows[i][0].split("=")[0]?.trim() === "PublishPort") rows.splice(i, 1);
      }
      add(`Network=maitre-lan.network:ip=${spec.lanAddress}`);
    }
    const mine = spec.overrides.filter((o) => o.component === part.name);
    for (const o of mine) {
      if (o.remove) {
        for (let i = rows.length - 1; i >= 0; i--) {
          const [k, v] = rows[i][0].split("=");
          if (k?.trim() === o.key && (!o.value || v === o.value)) rows.splice(i, 1);
        }
      } else rows.push([`${o.key}=${o.value}`, "override"]);
    }
    if (!mine.some((o) => o.remove && o.key === "NoNewPrivileges")) add("NoNewPrivileges=true");
    if (spec.networkKind !== "tunnel" && !mine.some((o) => o.key === "HostName")) add(`HostName=${part.name || spec.name}`);
    if (spec.networkKind === "tunnel") add(`Network=container:${spec.networkTarget}`);
    else if (!multi && spec.address) {
      // The template joins the shared network; the address goes on its line.
      for (const r of rows) if (r[0].trim() === "Network=maitre.network") r[0] = `Network=maitre.network:ip=${spec.address}`;
    } else if (multi) {
      add(`Network=maitre-${spec.name}.network:alias=${part.name}`);
      if (part.name === webComponent) add(`Network=maitre.network:alias=${spec.name}${spec.address ? `,ip=${spec.address}` : ""}`);
    }
    if (spec.networkKind === "service") add(`Network=maitre-${spec.networkTarget}.network:alias=${spec.name}`);
    if (spec.networkKind !== "tunnel") for (const p of pages.filter((x) => (x.component ?? "") === part.name)) if (p.hostPort) add(`PublishPort=127.0.0.1:${p.hostPort}:${p.port}`);
    for (const d of tunnelFor) for (const p of (d.pages.length ? d.pages : [])) if (p.hostPort) add(`PublishPort=127.0.0.1:${p.hostPort}:${p.port}`);
    add(`Label=dev.maitre.service=${spec.name}`);
    if (multi) add(`Label=dev.maitre.component=${part.name}`);
    add("");
    add("[Service]");
    add("Restart=on-failure");
    add("");
    add("[Install]");
    add(multi ? `WantedBy=${spec.name}.target` : "WantedBy=multi-user.target default.target");
    out.push(lines(rows, `${part.name ? `${spec.name}-${part.name}` : spec.name}.container`));
  }
  if (multi) out.push(lines([[`# Generated by Maître for Service "${spec.name}". Do not edit.`, "agent"], ["[Unit]", "agent"], [`Description=Maître Service ${spec.name}`, "agent"], ["[Install]", "agent"], ["WantedBy=multi-user.target default.target", "agent"]], `${spec.name}.target`));
  return out;
}

/** The remaining template fields of a rendered body: the image, the
 * Service's name, the shared network and each volume's folder. */
function fillFields(body: string, spec: ServiceSpec, image: string): string {
  return body.replace(/\{\{-?\s*(.*?)\s*-?\}\}/g, (whole, action: string) => {
    if (action === ".Image") return image;
    if (action === ".Name") return spec.name;
    if (action === ".Network") return "maitre.network";
    const vol = /^\.Volumes\.(\w+)$/.exec(action);
    if (vol) return `/var/mnt/pools/${spec.volumeSpaces[vol[1]] ?? "general"}/.Services/${spec.name}/${vol[1]}`;
    return whole;
  });
}

function lines(rows: [string, string][], name: string) {
  return { name, body: rows.map((r) => r[0]).join("\n") + "\n", sources: rows.map((r) => r[1]) };
}

export function protectedOptions(quadlet: string, networkKind = ""): string[] {
  const out: string[] = [];
  // Decision 327: the Node names this grant itself, from the network it
  // writes onto the unit, so it is in no template to be found below.
  if (networkKind === "lan") out.push("Network=lan");
  let section = "";
  for (const raw of quadlet.split("\n")) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const head = /^\[(\w+)\]$/.exec(line);
    if (head) section = head[1];
    else if (section !== "Container" && section !== "Unit" && section !== "Install") out.push(`[${section}] ${line}`);
    else if (section === "Container" && PROTECTED.test(line) && !line.includes("{{")) out.push(line);
  }
  return out;
}
const TiB = 1024 ** 4;

/** Past updates that took these many seconds, a week apart, ending before `until`. */
/** Weekly updated runs ending at until: secs from start to back up, down of them restarting. */
function pastRuns(until: number, secs: number[], down: number[]): MessageInitShape<typeof UpdateRunSchema>[] {
  return secs.map((d, i) => {
    const end = until - (secs.length - 1 - i) * 7 * 86400_000;
    return { startedUnixMs: BigInt(end - d * 1000), restartedUnixMs: BigInt(end - down[i] * 1000), endedUnixMs: BigInt(end), target: "ghcr.io/onfire7/maitre-server:stable", outcome: UpdateRun_Outcome.UPDATED };
  });
}

export interface DemoNode {
  nodeId: string;
  name: string;
  letter: string;
  addr: string;
  /** False while the script has it switched off or rebooting. */
  reachable: boolean;
  /** When this Node was last heard from by anyone, frozen while unreachable. */
  lastSeenUnixMs: number;
  /** This device does not reach it straight: the anchor's Relay carries its calls (ADR 0012). */
  relayed?: boolean;
  metrics: NodeMetrics;
  metricsUnixMs: number;
  update: UpdateStatus;
  rebootAt?: number;
  imageRef: string;
  imageDigest: string;
  bootedUnixMs: number;
  publicIp: string;
  portMapping: string;
  /** What the other Node has trouble calling on this one (ADR 0007). */
  problems?: string[];
  /** Decision 214: when its record says it started updating, and its past updates. */
  updatingSince?: number;
  runs: MessageInitShape<typeof UpdateRunSchema>[];
}

export interface DemoService {
  spec: ServiceSpec;
  state: ServiceStatus_State;
  healthy: boolean;
  restarts: number;
  message: string;
  startedUnixMs: number;
  forwardState: string;
  /** Script: the tick at which a Starting Service comes up. */
  readyAt?: number;
  /** Script: restart-looping; bumps restarts every few seconds. */
  looping?: boolean;
  statusUnixMs: number;
  /** A Service of several containers: a component that is not as the Service is. */
  componentStates?: Record<string, { state: ServiceStatus_State; message?: string; restarts?: number }>;
}

export interface DemoDrive extends Omit<Drive, "$typeName" | "record" | "folders"> {
  nodeId: string;
  record?: DriveRecord;
  folders: { name: string; kind: "space" | "orphan" | "unsorted"; spaceId: string }[];
  /** A Drive that stopped answering (`?scenario=failed`): its record stays, ListDrives does not show it. */
  missing?: boolean;
}

interface FileNode {
  name: string;
  dir: boolean;
  size: number;
  modified: number;
  /** Drive ids that hold a copy (Pool scope) or the one Drive (Drive scope). */
  drives: string[];
  nodeId: string;
  /** Copies on other Nodes (a folder of a spanning Space exists on each). */
  also?: { nodeId: string; drives: string[] }[];
  children?: FileNode[];
}

export interface DemoJob extends Omit<Job, "$typeName" | "request"> {
  request: MoveRequest;
  nodeId: string;
  onDone?: () => void;
  /** Seconds each of the move's steps takes in the demo (decision 331). */
  ticks?: number[];
}

/** A demo move's steps: counting, copying, checking and removing, at the
 * demo's pace of 180 MB a second, each estimated exactly. */
function demoPhases(files: bigint, bytes: bigint): { phases: Job["phases"]; ticks: number[] } {
  const data = Math.max(1, Math.ceil(Number(bytes) / 180_000_000));
  const ticks = [2, data, Math.max(1, Math.round(data * 0.8)), 2];
  const phases = ["counting", "copying", "verifying", "removing"].map((name, i) =>
    create(JobPhaseSchema, { name, state: i === 0 ? "running" : "waiting", filesTotal: i === 0 ? 0n : files, bytesTotal: i === 0 ? 0n : bytes, estimatedMs: 0n }),
  );
  return { phases, ticks };
}

/** One second of a demo move: the running step goes on, then the next. */
function tickPhases(j: DemoJob): boolean {
  const i = j.phases.findIndex((p) => p.state === "running");
  if (i < 0 || !j.ticks) return true;
  const p = j.phases[i];
  p.elapsedMs += 1000n;
  p.fraction = Math.min(1, p.fraction + 1 / j.ticks[i]);
  const counting = p.name === "counting";
  p.filesDone = counting ? BigInt(Math.round(Number(j.phases[1].filesTotal) * p.fraction)) : BigInt(Math.round(Number(p.filesTotal) * p.fraction));
  p.bytesDone = counting ? BigInt(Math.round(Number(j.phases[1].bytesTotal) * p.fraction)) : BigInt(Math.round(Number(p.bytesTotal) * p.fraction));
  if (p.name === "copying") j.bytesDone = p.bytesDone;
  if (p.fraction < 1) return false;
  p.state = "done";
  if (counting) {
    p.filesTotal = j.phases[1].filesTotal;
    p.bytesTotal = j.phases[1].bytesTotal;
    // The count is in: every step is estimated.
    j.phases.forEach((x, k) => (x.estimatedMs = BigInt(j.ticks![k] * 1000)));
  }
  const next = j.phases[i + 1];
  if (!next) return true;
  next.state = "running";
  return false;
}

function metrics(
  init: Partial<Omit<NodeMetrics, "memoryTotalBytes" | "memoryUsedBytes" | "poolTotalBytes" | "poolUsedBytes" | "systemDiskTotalBytes" | "systemDiskUsedBytes" | "imageStoreTotalBytes" | "imageStoreUsedBytes">> & {
    memoryTotalBytes?: number;
    memoryUsedBytes?: number;
    poolTotalBytes?: number;
    poolUsedBytes?: number;
    systemDiskTotalBytes?: number;
    systemDiskUsedBytes?: number;
    imageStoreTotalBytes?: number;
    imageStoreUsedBytes?: number;
  },
): NodeMetrics {
  const big = (v: number | undefined, d: bigint) => (v === undefined ? d : BigInt(Math.round(v)));
  return {
    cpuPercent: 0,
    poolFallback: false,
    netRxBytesPerSec: 0,
    netTxBytesPerSec: 0,
    temperatureC: 40,
    load1m: 0.3,
    ...init,
    memoryTotalBytes: big(init.memoryTotalBytes, BigInt(16 * GiB)),
    memoryUsedBytes: big(init.memoryUsedBytes, BigInt(4 * GiB)),
    poolTotalBytes: big(init.poolTotalBytes, 0n),
    poolUsedBytes: big(init.poolUsedBytes, 0n),
    // The Node's own disk, which had no gauge until a full one took a real
    // Node down for twenty hours (decisions 315-321). Six times a 2 GB
    // image is decision 321's root; the image store has left it for a
    // Drive, which is 319.
    systemDiskTotalBytes: big(init.systemDiskTotalBytes, BigInt(12 * GiB)),
    systemDiskUsedBytes: big(init.systemDiskUsedBytes, BigInt(Math.round(4.1 * GiB))),
    imageStoreTotalBytes: big(init.imageStoreTotalBytes, BigInt(26 * GiB)),
    imageStoreUsedBytes: big(init.imageStoreUsedBytes, BigInt(Math.round(9.4 * GiB))),
    imageStoreDir: init.imageStoreDir ?? "/var/mnt/drives/internal/.maitre/imagestore",
  } as NodeMetrics;
}

function idle(image: string, digest: string): UpdateStatus {
  return {
    booted: { image, digest, version: "0.9.3", timestamp: "2026-10-20T03:12:00Z" },
    state: UpdateStatus_State.IDLE,
    message: "",
    progress: 0,
    target: "",
    supported: true,
    lastRollback: "",
    rollout: "",
    available: "",
    rollbackQueued: false,
    typicalUpdateMs: 0n,
    typicalDowntimeMs: 0n,
    rollback: { image, digest: "sha256:" + "7e".repeat(32), version: "0.9.2", timestamp: "2026-10-13T03:10:00Z" },
  } as UpdateStatus;
}

const catalogEntries = (bundledCatalog as { entries: { id: string; name: string; image: string; quadlet: string; exposure?: string; infrastructure?: boolean; host_ports?: string[]; web?: { port: number; path?: string }; health?: { http?: string }; volumes?: { name: string; path: string; size?: string; shared?: boolean; scratch?: string }[] }[] }).entries;

type SpecInit = Exclude<MessageInitShape<typeof ServiceSpecSchema>, ServiceSpec>;

function specFromCatalog(id: string, name: string, nodeId: string, webHostPort: number, extra: Partial<SpecInit> = {}): ServiceSpec {
  const e = catalogEntries.find((c) => c.id === id);
  if (!e) throw new Error(`demo: no Catalog entry ${id}`);
  return create(ServiceSpecSchema, {
    name,
    catalogId: id,
    image: e.image,
    nodeId,
    settings: {},
    exposure: e.exposure ?? "private",
    volumeSpaces: Object.fromEntries((e.volumes ?? []).map((v) => [v.name, v.name === "media" ? "media" : "general"])),
    createdUnixMs: BigInt(Date.now() - 14 * 86400_000),
    webHostPort,
    autoUpdate: true,
    quadlet: e.quadlet,
    infrastructure: !!e.infrastructure,
    webPort: e.web?.port ?? 0,
    webPath: e.web?.path ?? "/",
    healthHttp: e.health?.http ?? "",
    pages: e.web ? [{ name: "web", port: e.web.port, path: e.web.path ?? "/", healthHttp: e.health?.http ?? "", hostPort: webHostPort }] : [],
    volumes: (e.volumes ?? []).map((v) => ({ name: v.name, path: v.path, size: v.size ?? "", shared: !!v.shared, scratch: v.scratch ?? "" })),
    // Shared volumes point at the top of their Space (decision 175).
    volumeFolders: Object.fromEntries((e.volumes ?? []).filter((v) => v.shared).map((v) => [v.name, ""])),
    hostPorts: e.host_ports ?? [],
    ...extra,
  } as SpecInit);
}

/** A VPN client as a Tunnel (ADR 0010): no Page of its own, and other
 * Services may join its network. */
function tunnel(nodeId: string, t: number): ServiceSpec {
  return create(ServiceSpecSchema, {
    name: "vpn",
    catalogId: "gluetun",
    image: "docker.io/qmcgaw/gluetun:v3.41.3@sha256:" + "7a".repeat(32),
    nodeId,
    exposure: "private",
    createdUnixMs: BigInt(t - 30 * 86400_000),
    autoUpdate: true,
    tunnel: true,
    quadlet: "[Container]\nImage={{ .Image }}\nContainerName={{ .Name }}\nAddCapability=NET_ADMIN\nAddDevice=/dev/net/tun\nEnvironment=VPN_SERVICE_PROVIDER={{ .Settings.PROVIDER }}\n",
    settings: { PROVIDER: "mullvad" },
    volumes: [],
    volumeSpaces: {},
  });
}

/** Immich as a Service of four containers, the server publishing its web page. */
function immich(nodeId: string, webHostPort: number, t: number): ServiceSpec {
  const pin = (image: string, d: string) => `${image}@sha256:${d.repeat(32)}`;
  return create(ServiceSpecSchema, {
    name: "immich",
    catalogId: "immich",
    nodeId,
    exposure: "remote",
    createdUnixMs: BigInt(t - 21 * 86400_000),
    webHostPort,
    webPort: 2283,
    webPath: "/",
    healthHttp: "/api/server/ping",
    webComponent: "server",
    // Two Pages (ADR 0010): the library everyone uses and the admin page.
    pages: [
      { name: "web", label: "Library", component: "server", port: 2283, path: "/", healthHttp: "/api/server/ping", hostPort: webHostPort },
      { name: "admin", label: "Admin", component: "server", port: 2283, path: "/admin", hostPort: webHostPort + 100 },
    ],
    autoUpdate: false,
    volumes: [
      { name: "library", path: "/data", size: "" },
      { name: "models", path: "/cache", size: "" },
      { name: "database", path: "/var/lib/postgresql/data", size: "" },
    ],
    volumeSpaces: { library: "general", models: "general", database: "general" },
    settings: { DB_PASSWORD: "k3v9-demo-generated" },
    components: [
      { name: "server", image: pin("ghcr.io/immich-app/immich-server:v2.1.0", "1a"), quadlet: "[Container]\nImage={{ .Image }}\nEnvironment=DB_HOSTNAME=database\nEnvironment=DB_PASSWORD={{ .Settings.DB_PASSWORD }}\nEnvironment=REDIS_HOSTNAME=redis\nVolume={{ .Volumes.library }}:/data:Z\nHealthCmd=curl -fs http://localhost:2283/api/server/ping\n", after: ["redis", "database"] },
      { name: "machine-learning", image: pin("ghcr.io/immich-app/immich-machine-learning:v2.1.0", "2b"), quadlet: "[Container]\nImage={{ .Image }}\nVolume={{ .Volumes.models }}:/cache:Z\n", egress: true },
      { name: "redis", image: pin("docker.io/valkey/valkey:8-bookworm", "3c"), quadlet: "[Container]\nImage={{ .Image }}\nHealthCmd=redis-cli ping\n", waitHealthy: true },
      { name: "database", image: pin("ghcr.io/immich-app/postgres:14-vectorchord0.4.3-pgvectors0.2.0", "4d"), previousImage: pin("ghcr.io/immich-app/postgres:14-vectorchord0.4.2-pgvectors0.2.0", "4e"), quadlet: "[Container]\nImage={{ .Image }}\nEnvironment=POSTGRES_PASSWORD={{ .Settings.DB_PASSWORD }}\nEnvironment=POSTGRES_USER=postgres\nEnvironment=POSTGRES_DB=immich\nVolume={{ .Volumes.database }}:/var/lib/postgresql/data:Z\nShmSize=128mb\n", waitHealthy: true },
    ],
  } as SpecInit);
}

export class DemoFleet {
  now = Date.now();
  tickCount = 0;
  fleetName = "Home";
  nodes: DemoNode[];
  services: DemoService[];
  spaces: Space[];
  drives: DemoDrive[];
  records: Rec[] = [];
  /** ADR 0009: Drains under way and each Node's parity, from ./protection. */
  drains: DemoDrain[] = [];
  parity = new Map<string, NodeParity>();
  jobs: DemoJob[] = [];
  trustedDevices = [
    { deviceId: DEVICE_ID, name: "Sean's laptop", recoveryOnly: false, addedUnixMs: Date.now() - 30 * 86400_000, nodeScope: "" },
    { deviceId: RECOVERY_ID, name: "Recovery Phrase", recoveryOnly: true, addedUnixMs: Date.now() - 30 * 86400_000, nodeScope: "" },
  ];
  /** A device that scanned a code and waits for approval (shows on Devices). */
  pendingDevice = { id: "9a".repeat(32), name: "Kitchen tablet", machine: "iPad" };
  /** An Installer on the LAN (shows under Nodes > Add a Node). */
  installer = { id: INSTALLER_ID, name: "Cedar", machine: "Intel NUC", addr: "10.0.0.9:7443", pairingCode: "482 913", provisioning: false, progress: 0, log: [] as string[] };
  files = new Map<string, FileNode[]>();
  /** Contents uploaded in the browser, by demoBlobKey, for previews. */
  blobs = new Map<string, Blob>();
  private listeners = new Set<() => void>();
  private nextJob = 1;

  constructor() {
    const t = this.now;
    this.nodes = [
      {
        nodeId: NODE_A,
        name: "Alder",
        letter: "A",
        addr: "10.0.0.5:7443",
        reachable: true,
        lastSeenUnixMs: t,
        metrics: metrics({ cpuPercent: 12, memoryTotalBytes: 32 * GiB, memoryUsedBytes: 9.5 * GiB, poolTotalBytes: 3.6 * TiB, poolUsedBytes: 1.9 * TiB, temperatureC: 47, load1m: 0.8, netRxBytesPerSec: 1.2e6, netTxBytesPerSec: 4.8e6 }),
        metricsUnixMs: t,
        // The Node's own medians of the runs below (Basalt has too few).
        update: { ...idle("ghcr.io/onfire7/maitre-server:stable", "sha256:" + "3a".repeat(32)), typicalUpdateMs: 262_000n, typicalDowntimeMs: 95_000n } as UpdateStatus,
        imageRef: "ghcr.io/onfire7/maitre-server:stable",
        imageDigest: "sha256:" + "3a".repeat(32),
        bootedUnixMs: t - 6 * 86400_000,
        publicIp: "203.0.113.5",
        portMapping: "router: eero",
        runs: pastRuns(t - 6 * 86400_000, [262, 301, 248], [95, 110, 88]),
      },
      {
        nodeId: NODE_B,
        name: "Basalt",
        letter: "B",
        addr: "10.0.0.6:7443",
        reachable: true,
        lastSeenUnixMs: t,
        relayed: true,
        metrics: metrics({ cpuPercent: 61, memoryTotalBytes: 16 * GiB, memoryUsedBytes: 11 * GiB, poolTotalBytes: 1.8 * TiB, poolUsedBytes: 0.4 * TiB, temperatureC: 58, load1m: 2.4, netRxBytesPerSec: 0.3e6, netTxBytesPerSec: 0.1e6 }),
        metricsUnixMs: t,
        // The registry has a newer stable image for Basalt (its Update button).
        update: { ...idle("ghcr.io/onfire7/maitre-server:stable", "sha256:" + "3a".repeat(32)), available: "sha256:" + "4b".repeat(32) } as UpdateStatus,
        imageRef: "ghcr.io/onfire7/maitre-server:stable",
        imageDigest: "sha256:" + "3a".repeat(32),
        bootedUnixMs: t - 2 * 3600_000,
        publicIp: "203.0.113.5",
        portMapping: "router: eero",
        runs: pastRuns(t - 2 * 3600_000, [412, 377], [140, 122]),
      },
    ];
    this.spaces = [
      create(SpaceSchema, { spaceId: "general", name: "General", placement: "local_first", requireTags: [], nodeIds: [], priority: 0, createdUnixMs: BigInt(t - 30 * 86400_000), spanNodes: false, exclusive: false, defaultForNew: true, ownerId: 61000, color: "oklch(0.72 0.17 55)" }),
      // ADR 0009: a Mirrored Space (decision 255) for app data, and Media at Parity Level 1.
      create(SpaceSchema, { spaceId: "appdata", name: "App data", placement: "most_free", requireTags: [], nodeIds: [], priority: 5, createdUnixMs: BigInt(t - 10 * 86400_000), spanNodes: false, exclusive: false, defaultForNew: false, ownerId: 61002, color: "oklch(0.65 0.15 145)", mirrored: true }),
      create(SpaceSchema, { spaceId: "media", name: "Media", placement: "most_free", requireTags: ["hdd"], nodeIds: [], priority: 10, createdUnixMs: BigInt(t - 20 * 86400_000), spanNodes: true, exclusive: true, defaultForNew: false, ownerId: 61001, color: "oklch(0.62 0.14 250)", parityLevel: 1 }),
    ];
    const drive = (nodeId: string, id: string, name: string, model: string, size: number, free: number, { record: recOpts, ...opts }: Partial<DemoDrive> = {}): DemoDrive => ({
      nodeId,
      device: opts.device ?? `/dev/${id}`,
      disk: opts.disk ?? opts.device ?? `/dev/${id}`,
      driveId: id,
      model,
      serial: "SN" + id.toUpperCase(),
      sizeBytes: BigInt(Math.round(size)),
      removable: false,
      rotational: opts.rotational ?? true,
      transport: opts.transport ?? "sata",
      fstype: "ext4",
      label: "",
      system: false,
      adopted: true,
      mountPath: `/var/mnt/drives/${id}`,
      autoTags: opts.autoTags ?? ["hdd"],
      freeBytes: BigInt(Math.round(free)),
      suggestedName: "",
      spaces: opts.spaces ?? ["general"],
      folders: opts.folders ?? [{ name: "general", kind: "space", spaceId: "general" }],
      record: create(DriveRecordSchema, { driveId: id, nodeId, name, model, serial: "SN" + id.toUpperCase(), sizeBytes: BigInt(Math.round(size)), fstype: "ext4", autoTags: opts.autoTags ?? ["hdd"], tags: recOpts?.tags ?? [], origin: recOpts?.origin ?? "formatted", addedUnixMs: BigInt(t - 25 * 86400_000), role: recOpts?.role ?? "", disks: recOpts?.disks ?? [] }),
      ...opts,
    });
    this.drives = [
      drive(NODE_A, "nvme0n1", "Apollo", "Samsung 980 PRO", 0.9 * TiB, 0.55 * TiB, { device: "/dev/nvme0n1", rotational: false, transport: "nvme", autoTags: ["ssd", "internal"], spaces: ["general"], record: { origin: "internal", tags: [] } as unknown as DriveRecord }),
      drive(NODE_A, "sda", "Atlas", "WD Red Plus 4TB", 4 * TiB, 2.1 * TiB, { spaces: ["media"], folders: [{ name: "media", kind: "space", spaceId: "media" }] }),
      drive(NODE_A, "sdb", "Aspen", "WD Red Plus 4TB", 4 * TiB, 2.9 * TiB, { spaces: ["media"], folders: [{ name: "media", kind: "space", spaceId: "media" }, { name: "photos-2019", kind: "orphan", spaceId: "photos" }] }),
      // ADR 0009: a Drive with unsorted files that could become a second Parity Drive, Alder's Parity Drive, and a Mirrored Drive on Basalt.
      drive(NODE_A, "sdc", "Ash", "Toshiba N300 6TB", 6 * TiB, 4.5 * TiB, { spaces: ["media"], folders: [{ name: "media", kind: "space", spaceId: "media" }, { name: "Downloads", kind: "unsorted", spaceId: "" }] }),
      drive(NODE_A, "sdd", "Arbor", "Seagate IronWolf 8TB", 8 * TiB, 8 * TiB, { spaces: [], folders: [], record: { role: "parity", tags: [] } as unknown as DriveRecord }),
      drive(NODE_B, "sdb", "Bluff", "2 × Samsung 870 EVO 2TB", 2 * TiB, 1.4 * TiB, { device: "/dev/sdb + /dev/sdc", disk: "/dev/sdb", rotational: false, autoTags: ["ssd", "medium"], spaces: ["appdata"], folders: [{ name: "appdata", kind: "space", spaceId: "appdata" }], record: { role: "mirrored", disks: ["S6PNNS0T123456A", "S6PNNS0T123457B"], tags: [] } as unknown as DriveRecord }),
      drive(NODE_B, "nvme0n1", "Birch", "Kingston NV2", 0.5 * TiB, 0.42 * TiB, { device: "/dev/nvme0n1", rotational: false, transport: "nvme", autoTags: ["ssd", "internal"], record: { origin: "internal", tags: [] } as unknown as DriveRecord }),
      drive(NODE_B, "sda", "Basin", "Seagate IronWolf 8TB", 8 * TiB, 3.0 * TiB, { spaces: ["media"], folders: [{ name: "media", kind: "space", spaceId: "media" }, { name: "Downloads", kind: "unsorted", spaceId: "" }, { name: "old-backups", kind: "unsorted", spaceId: "" }], record: { origin: "adopted", tags: [] } as unknown as DriveRecord }),
      // Two blank disks on Basalt, for a Mirrored Drive or a Parity Drive.
      ...["sdd", "sde"].map((id) => ({ ...drive(NODE_B, id, "", "Crucial MX500 2TB", 2 * TiB, 2 * TiB, { spaces: [], folders: [] }), adopted: false, record: undefined, fstype: "", suggestedName: "Bramble" })),
    ];
    // ADR 0009's screenshot fixtures: a held parity update, or a failed Drive.
    if (scenario === "failed") {
      const atlas = this.drives.find((d) => d.driveId === "sda" && d.nodeId === NODE_A)!;
      atlas.missing = true;
      this.parity.set(NODE_A, { lastSync: t - 9 * 3600_000, lastScrub: t - 3 * 86400_000, job: "", progress: 0, jobDriveId: "", held: "Atlas is not connected. A sync now would record its files as deleted.", unprotected: 214, missing: ["sda"] });
    }
    // A Parity Drive switch that formatted the disk and lost track of it.
    if (scenario === "lost-parity") Object.assign(this.drives.find((d) => d.driveId === "sde" && d.nodeId === NODE_B)!, { fstype: "btrfs", label: "maitre-parity-bramble", model: "Seagate IronWolf 12TB", sizeBytes: BigInt(12 * TiB) });
    if (scenario === "held") this.parity.set(NODE_A, { lastSync: t - 33 * 3600_000, lastScrub: t - 3 * 86400_000, job: "", progress: 0, jobDriveId: "", held: "1412 of 22780 protected files (6%) were deleted since the last sync. If that was not you, they can still be restored; a sync now makes it final.", unprotected: 1412, missing: [] });
    this.services = [
      this.service(specFromCatalog("jellyfin", "jellyfin", NODE_A, 20001, { quadlet: catalogEntries.find((c) => c.id === "jellyfin")!.quadlet.replace("[Container]\n", "[Container]\nAddDevice=/dev/dri\n") }), ServiceStatus_State.RUNNING, { healthy: true, startedUnixMs: t - 6 * 86400_000 }),
      this.service(specFromCatalog("adguard-home", "adguard", NODE_A, 20002), ServiceStatus_State.RUNNING, { healthy: true, startedUnixMs: t - 6 * 86400_000 }),
      this.service(specFromCatalog("uptime-kuma", "uptime", NODE_B, 20001), ServiceStatus_State.STARTING, { readyAt: 25, message: "pulling image" }),
      this.service(specFromCatalog("minecraft", "minecraft", NODE_B, 0, { settings: { EULA: "false" }, forwardPorts: true }), ServiceStatus_State.FAILED, { restarts: 7, looping: true, message: "exited with code 1: you must accept the EULA (setting EULA=true)", forwardState: "25565/tcp forwarded by eero" }),
      this.service(create(ServiceSpecSchema, { name: "paperless", catalogId: "paperless-ngx", image: "ghcr.io/paperless-ngx/paperless-ngx:2.14@sha256:" + "9b".repeat(32), nodeId: NODE_A, exposure: "remote", volumeSpaces: { data: "general", media: "general" }, createdUnixMs: BigInt(t - 40 * 86400_000), webHostPort: 20003, webPort: 8000, webPath: "/", quadlet: "[Container]\nImage={{ .Image }}\n", volumes: [{ name: "data", path: "/usr/src/paperless/data", size: "" }, { name: "media", path: "/usr/src/paperless/media", size: "" }], autoUpdate: false }), ServiceStatus_State.STOPPED, { message: "stopped by you" }),
      // A Service of several containers (plan C1): Immich's server, its
      // machine learning, Valkey and Postgres, the database waited for.
      this.service(immich(NODE_A, 20004, t), ServiceStatus_State.RUNNING, { healthy: true, startedUnixMs: t - 3 * 86400_000, componentStates: { "machine-learning": { state: ServiceStatus_State.RUNNING, restarts: 2 } } }),
      // ADR 0010: a Tunnel, which offers no Page of its own, and a
      // download manager whose traffic goes through it.
      this.service(tunnel(NODE_B, t), ServiceStatus_State.RUNNING, { healthy: true, startedUnixMs: t - 2 * 86400_000 }),
      this.service(specFromCatalog("qbittorrent", "qbittorrent", NODE_B, 20005, { networkKind: "tunnel", networkTarget: "vpn", overrides: [{ component: "", key: "Environment", value: "WEBUI_PORT=8080" }] }), ServiceStatus_State.RUNNING, { healthy: true, startedUnixMs: t - 2 * 86400_000 }),
    ];
    // Every Service has an address of the Fleet's network, unique across
    // it and kept through a move (ADR 0010).
    this.services.forEach((s, i) => (s.spec.address = `10.90.0.${10 + i}`));
    this.seedFiles();
    // Jellyfin transcodes on the GPU, granted when it was installed.
    const dri = "AddDevice=/dev/dri";
    // Plan C9: a community Catalog the Fleet follows, and a folder of the
    // user's own on this computer.
    this.records.push(this.rec("catalogs", "fleet", NODE_A, toBinary(UserCatalogsSchema, create(UserCatalogsSchema, { catalogs: [
      { id: "community-extras", name: "Community extras", gitUrl: "https://codeberg.org/homelab/maitre-extras.git", addedUnixMs: BigInt(t - 9 * 86400_000) },
      { id: "my-apps", name: "My apps", folder: MY_FOLDER, folderDevice: DEVICE_ID, addedUnixMs: BigInt(t - 2 * 86400_000) },
    ] })), false, BigInt(t - 2 * 86400_000)));
    this.records.push(this.rec("grant", grantId(NODE_A, "jellyfin", dri), NODE_A, toBinary(GrantSchema, create(GrantSchema, { nodeId: NODE_A, service: "jellyfin", option: dri, imageRepository: "docker.io/jellyfin/jellyfin", grantedUnixMs: BigInt(t - 14 * 86400_000), deviceName: "Sean's laptop" })), false, BigInt(t - 14 * 86400_000)));
    this.rebuildRecords();
  }

  /** The protected options of a spec without a live grant, as a Node would refuse them. */
  grantsNeeded(spec: ServiceSpec, nodeId: string): GrantsNeeded | undefined {
    const live = new Set(this.records.filter((r) => r.kind === "grant" && !r.deleted).map((r) => r.id));
    if (spec.components.length) {
      // Per component, for its own image (plan C4), as the Node asks.
      const need = spec.components.flatMap((c) => protectedOptions(renderDemo(c.quadlet, spec), spec.networkKind).map((option) => ({ c, option, id: grantId(nodeId, spec.name, option, c.name) }))).filter((x) => !live.has(x.id));
      if (need.length === 0) return undefined;
      return create(GrantsNeededSchema, { nodeId, service: spec.name, options: need.map((x) => x.option), grantIds: need.map((x) => x.id), components: need.map((x) => x.c.name), imageRepositories: need.map((x) => repository(x.c.image)) });
    }
    const options = protectedOptions(renderDemo(spec.quadlet, spec), spec.networkKind).filter((o) => !live.has(grantId(nodeId, spec.name, o)));
    if (options.length === 0) return undefined;
    return create(GrantsNeededSchema, { nodeId, service: spec.name, imageRepository: repository(spec.image), options, grantIds: options.map((o) => grantId(nodeId, spec.name, o)) });
  }

  private service(spec: ServiceSpec, state: ServiceStatus_State, init: Partial<DemoService>): DemoService {
    return { spec, state, healthy: false, restarts: 0, message: "", startedUnixMs: 0, forwardState: "", statusUnixMs: this.now, ...init };
  }

  // --- records -----------------------------------------------------------

  private rec(kind: string, id: string, owner: string, body: Uint8Array, deleted = false, signedUnixMs?: bigint): Rec {
    const old = this.records.find((r) => r.kind === kind && r.id === id);
    return create(RecordSchema, { kind, id, ownerNodeId: owner, version: BigInt(Number(old?.version ?? 0n) + 1), updatedUnixMs: BigInt(this.now), body, deleted, signedUnixMs: signedUnixMs || old?.signedUnixMs || BigInt(this.now) });
  }

  /** Rebuild the synced database from the model. Versions bump on every call. */
  /** The unit files this Node would write for a spec (ADR 0010), with the
   * ports a Tunnel publishes for the Services on it. */
  unitsOf(spec: ServiceSpec): { name: string; body: string; sources: string[] }[] {
    const onIt = spec.tunnel ? this.services.filter((s) => s.spec.networkKind === "tunnel" && s.spec.networkTarget === spec.name).map((s) => s.spec) : [];
    return demoUnits(spec, onIt);
  }

  rebuildRecords() {
    const out: Rec[] = [];
    out.push(this.rec("fleet", FLEET_ID, NODE_A, toBinary(FleetSchema, create(FleetSchema, { fleetId: FLEET_ID, name: this.fleetName, createdUnixMs: BigInt(this.now - 30 * 86400_000) }))));
    for (const n of this.nodes) {
      out.push(this.rec("node", n.nodeId, n.nodeId, toBinary(NodeSchema, create(NodeSchema, { nodeId: n.nodeId, name: n.name, publicKeyPem: `-----BEGIN PUBLIC KEY-----\ndemo ${n.letter}\n-----END PUBLIC KEY-----\n`, addresses: [n.addr, `${n.name.toLowerCase()}.local:7443`, ...(n.letter === "A" ? ["100.64.0.5:7443"] : [])], provisionedUnixMs: BigInt(this.now - 30 * 86400_000), imageRef: n.imageRef, imageDigest: n.imageDigest, bootedUnixMs: BigInt(n.bootedUnixMs), letter: n.letter, updating: n.updatingSince ? { startedUnixMs: BigInt(n.updatingSince), target: n.update.target } : undefined, updates: n.runs }))));
    }
    for (const d of this.trustedDevices) {
      out.push(this.rec("trusted_device", d.deviceId, NODE_A, toBinary(TrustedDeviceSchema, create(TrustedDeviceSchema, { deviceId: d.deviceId, name: d.name, publicKeyPem: "demo", recoveryOnly: d.recoveryOnly, addedUnixMs: BigInt(d.addedUnixMs), nodeScope: d.nodeScope }))));
    }
    for (const s of this.spaces) out.push(this.rec("space", s.spaceId, NODE_A, toBinary(SpaceSchema, s)));
    for (const d of this.drives) if (d.record) out.push(this.rec("drive", d.driveId + "@" + d.nodeId.slice(0, 4), d.nodeId, toBinary(DriveRecordSchema, d.record)));
    for (const s of this.services) out.push(this.rec("service", s.spec.name, s.spec.nodeId, toBinary(ServiceSpecSchema, s.spec)));
    out.push(this.rec("update_policy", "fleet", NODE_A, toBinary(UpdatePolicySchema, create(UpdatePolicySchema, { automatic: true, windowStartHour: 3, windowEndHour: 5, stageHours: 24, paused: false }))));
    out.push(this.rec("tailscale", "fleet", NODE_A, toBinary(TailscaleConfigSchema, create(TailscaleConfigSchema, { oauthClientId: "k7Hs2demoClientId", oauthClientSecret: "tskey-client-demo", tag: "tag:maitre", addedUnixMs: BigInt(this.now - 12 * 86400_000) }))));
    if (!this.records.some((r) => r.kind === "public_settings")) out.push(this.rec("public_settings", "fleet", NODE_A, toBinary(PublicSettingsSchema, create(PublicSettingsSchema, { acmeEmail: "" }))));
    // Decision 282: the Fleet's time zone, set once; a cleared one stays cleared.
    if (!this.records.some((r) => r.kind === "fleet_settings")) out.push(this.rec("fleet_settings", "fleet", NODE_A, toBinary(FleetSettingsSchema, create(FleetSettingsSchema, { timeZone: "America/New_York" }))));
    // Keep tombstones, and the kinds the model does not hold (grants, Catalogs, the domain, the certificate email).
    for (const r of this.records) if ((r.deleted || ["grant", "catalogs", "fleet_domain", "public_settings", "fleet_settings"].includes(r.kind)) && !out.some((o) => o.kind === r.kind && o.id === r.id)) out.push(r);
    this.records = out;
    this.changed();
  }

  /** PutRecord as the owner would apply it: body replaces, version bumps, model follows for kinds it knows. */
  putRecord(r: { kind: string; id: string; body?: Uint8Array; deleted?: boolean; signedUnixMs?: bigint }): Rec {
    const old = this.records.find((x) => x.kind === r.kind && x.id === r.id);
    // Decision 189's replay rule; the demo checks no signature.
    if (old && r.signedUnixMs && r.signedUnixMs <= old.signedUnixMs) throw new Error(`this change to ${r.kind} ${r.id} was signed before the version it would replace`);
    // What a Node refuses (storage.ValidateSpace), before anything changes.
    if (r.kind === "space" && !r.deleted && r.body) {
      const sp = fromBinary(SpaceSchema, r.body);
      if (sp.scratchForNew && !unprotected(sp)) throw new Error("the Scratch Space holds files a Service can make again, so it has no Parity Level, one copy and plain Drives, and does not span Nodes");
    }
    const owner = old?.ownerNodeId ?? NODE_A;
    const rec = this.rec(r.kind, r.id, owner, r.deleted ? new Uint8Array() : (r.body ?? new Uint8Array()), !!r.deleted, r.signedUnixMs);
    this.records = [...this.records.filter((x) => !(x.kind === r.kind && x.id === r.id)), rec];
    if (r.kind === "space") {
      this.spaces = this.spaces.filter((s) => s.spaceId !== r.id);
      if (!r.deleted && r.body) {
        const sp = fromBinary(SpaceSchema, r.body);
        if (sp.defaultForNew) for (const s of this.spaces) s.defaultForNew = false;
        this.spaces.push(sp);
      }
    } else if (r.kind === "fleet" && r.body) {
      this.fleetName = fromBinary(FleetSchema, r.body).name;
    } else if (r.kind === "trusted_device") {
      this.trustedDevices = this.trustedDevices.filter((d) => d.deviceId !== r.id);
      if (!r.deleted && r.body) {
        const d = fromBinary(TrustedDeviceSchema, r.body);
        this.trustedDevices.push({ deviceId: d.deviceId, name: d.name, recoveryOnly: d.recoveryOnly, addedUnixMs: Number(d.addedUnixMs), nodeScope: d.nodeScope });
        if (d.deviceId === this.pendingDevice.id) this.pendingDevice = { id: "", name: "", machine: "" };
      }
    } else if (r.kind === "node" && r.deleted) {
      this.nodes = this.nodes.filter((n) => n.nodeId !== r.id);
      this.services = this.services.filter((s) => s.spec.nodeId !== r.id);
    } else if (r.kind === "service" && r.deleted) {
      this.services = this.services.filter((s) => s.spec.name !== r.id);
    } else if (r.kind === "drive" && r.deleted) {
      this.drives = this.drives.filter((d) => d.driveId + "@" + d.nodeId.slice(0, 4) !== r.id);
    }
    this.changed();
    return rec;
  }

  // --- status -------------------------------------------------------------

  node(id: string): DemoNode {
    const n = this.nodes.find((x) => x.nodeId === id);
    if (!n) throw new Error(`demo: no Node ${id}`);
    return n;
  }

  /** How the Desktop's dial last reached this Node, as the `node_way` command says it. */
  wayOf(nodeId: string): "direct" | "relayed" | null {
    const n = this.nodes.find((x) => x.nodeId === nodeId);
    if (!n?.reachable) return null;
    return n.relayed ? "relayed" : "direct";
  }

  nodeByAddr(addr: string): DemoNode | undefined {
    return this.nodes.find((n) => n.addr === addr || `${n.name.toLowerCase()}.local:7443` === addr);
  }

  /** The Fleet's domains, the main one first (decision 332). */
  domains(): string[] {
    const r = this.records.find((x) => x.kind === DOMAIN_KIND && !x.deleted);
    return r ? domainsOf(fromBinary(FleetDomainSchema, r.body)) : [];
  }

  status(s: DemoService): ServiceStatus {
    const node = this.nodes.find((n) => n.nodeId === s.spec.nodeId);
    const pages: { name: string; path: string; exposure?: string }[] = s.spec.pages.length ? s.spec.pages : s.spec.webPort > 0 ? [{ name: "web", path: s.spec.webPath }] : [];
    const web = pages.length > 0;
    // The first Page is the Service's own name, the others <service>-<page>
    // (ADR 0010).
    const host = (i: number) => (i === 0 ? s.spec.name : `${s.spec.name}-${pages[i].name}`);
    // At the user's domain for a direct Page, else its tailnet name.
    const remoteOf = (p: (typeof pages)[number], i: number) => {
      const exposure = p.exposure || s.spec.exposure;
      if (exposure === "direct") return `https://${s.spec.publicHost || host(i)}`;
      return exposure !== "private" ? `https://${host(i)}.home-fleet.ts.net` : "";
    };
    const directHosts = (p: (typeof pages)[number], i: number): string[] => {
      if ((p.exposure || s.spec.exposure) !== "direct") return [];
      const own = p.exposure ? (p as { publicHost?: string; morePublicHosts?: string[] }) : s.spec;
      return [own.publicHost || host(i), ...(own.morePublicHosts ?? [])];
    };
    return {
      spec: s.spec,
      state: s.state,
      healthy: s.healthy,
      restarts: s.restarts,
      message: s.message,
      url: web ? `http://${s.spec.name}.local${pages[0].path === "/" ? "" : (pages[0].path ?? "")}` : "",
      startedUnixMs: BigInt(s.startedUnixMs),
      remoteUrl: web ? remoteOf(pages[0], 0) : "",
      remoteState: s.spec.exposure !== "private" ? "up" : "",
      pages: pages.map((p, i) => ({
        name: p.name,
        url: `http://${host(i)}.local${p.path === "/" ? "" : (p.path ?? "")}`,
        remoteUrl: remoteOf(p, i),
        remoteState: (p.exposure || s.spec.exposure) !== "private" ? "up" : "",
        // The demo's router loops its own address back in (decision 329).
        homeState: (p.exposure || s.spec.exposure) === "direct" ? "up" : "",
        // Every address of a Page at the domain (decision 332): the demo's
        // DNS has the Fleet's own names, and waits for any other.
        hosts: directHosts(p, i).map((h) => {
          const up = h === (s.spec.publicHost || host(i)) || this.domains().some((d) => h.endsWith(`.${d}`));
          return { host: h, url: up ? `https://${h}` : "", state: up ? "up" : `waiting for DNS: point ${h} at ${node?.publicIp || "your home"}`, homeState: up ? "up" : "" };
        }),
        healthy: s.healthy,
      })),
      forwardState: s.forwardState || (s.spec.forwardPorts && node ? `${s.spec.hostPorts.join(", ")} forwarded by ${node.portMapping.replace("router: ", "")}` : ""),
      components: s.spec.components.map((c) => {
        const own = s.componentStates?.[c.name];
        // A component scripted otherwise holds its state only while the Service runs.
        const state = own && s.state === ServiceStatus_State.RUNNING ? own.state : s.state;
        return { name: c.name, state, healthy: state === ServiceStatus_State.RUNNING && s.healthy, restarts: own?.restarts ?? 0, message: (own && s.state === ServiceStatus_State.RUNNING ? own.message : undefined) ?? (state === s.state ? s.message : "") };
      }),
    } as ServiceStatus;
  }

  /** A Node's metrics with its Drives' fill, as the agent reports them. */
  metricsOf(n: DemoNode): NodeMetrics {
    return { ...n.metrics, drives: this.drives.filter((d) => d.nodeId === n.nodeId && d.adopted).map((d) => ({ driveId: d.driveId, totalBytes: d.sizeBytes, usedBytes: d.sizeBytes - d.freeBytes })) } as NodeMetrics;
  }

  servicesOn(nodeId: string): ServiceStatus[] {
    return this.services.filter((s) => s.spec.nodeId === nodeId).map((s) => this.status(s));
  }

  // --- script -------------------------------------------------------------

  /** Switch a Node off or on, as if the plug was pulled. */
  /** Out-of-sync copies the Nodes report (decision 168), e.g. after an old Node refused a tombstone. */
  syncGaps: { nodeId: string; aheadNodeId: string; count: number; records: string[] }[] = [];

  setSyncGaps(gaps: { nodeId: string; aheadNodeId: string; count: number; records: string[] }[]) {
    this.syncGaps = gaps;
    this.changed();
  }

  /** Calls the other Node gets errors from, e.g. an older version (ADR 0007). */
  setProblems(nodeId: string, problems: string[]) {
    this.node(nodeId).problems = problems;
    this.changed();
  }

  setReachable(nodeId: string, reachable: boolean) {
    const n = this.node(nodeId);
    n.reachable = reachable;
    if (reachable) n.lastSeenUnixMs = this.now;
    this.changed();
  }

  /** One second of the Fleet's life. */
  tick(nowMs = Date.now()) {
    this.now = nowMs;
    this.tickCount++;
    tickProtection(this);
    for (const n of this.nodes) {
      if (n.rebootAt && this.now >= n.rebootAt) {
        n.rebootAt = undefined;
        n.reachable = true;
        n.bootedUnixMs = this.now;
        this.endUpdate(n, UpdateRun_Outcome.UPDATED);
        for (const s of this.services) if (s.spec.nodeId === n.nodeId && s.state === ServiceStatus_State.RUNNING) s.startedUnixMs = this.now;
      }
      if (!n.reachable) continue;
      n.lastSeenUnixMs = this.now;
      const m = n.metrics;
      const drift = (v: number, lo: number, hi: number, step: number) => Math.min(hi, Math.max(lo, v + (Math.random() - 0.5) * step));
      m.cpuPercent = drift(m.cpuPercent, 2, 98, 8);
      m.load1m = drift(m.load1m, 0.05, 8, 0.3);
      m.temperatureC = drift(m.temperatureC, 35, 80, 1);
      m.netRxBytesPerSec = drift(m.netRxBytesPerSec, 0, 50e6, 0.6e6);
      m.netTxBytesPerSec = drift(m.netTxBytesPerSec, 0, 50e6, 0.6e6);
      n.metricsUnixMs = this.now;
      const u = n.update;
      if (u.state === UpdateStatus_State.UPDATING) {
        u.progress = Math.min(1, u.progress + 0.04);
        u.message = u.progress < 1 ? `downloading ${Math.round(u.progress * 100)}%` : "staged; reboot to apply";
        if (u.progress >= 1) {
          u.state = UpdateStatus_State.IDLE;
          // Staged with no restart asked for: the update ends here.
          if (!n.rebootAt) this.endUpdate(n, UpdateRun_Outcome.STAGED);
          u.staged = { image: u.target, digest: "sha256:" + "4b".repeat(32), version: "0.9.4", timestamp: "2026-10-26T03:00:00Z" } as UpdateStatus["staged"];
          if (u.available === u.staged!.digest) u.available = "";
        }
      }
    }
    for (const s of this.services) {
      const n = this.nodes.find((x) => x.nodeId === s.spec.nodeId);
      if (!n?.reachable) continue;
      if (s.readyAt !== undefined && this.tickCount >= s.readyAt) {
        s.readyAt = undefined;
        s.state = ServiceStatus_State.RUNNING;
        s.healthy = true;
        s.message = "";
        s.startedUnixMs = this.now;
        s.statusUnixMs = this.now;
      }
      if (s.looping && this.tickCount % 15 === 0) {
        s.restarts++;
        s.statusUnixMs = this.now;
      }
    }
    for (const j of this.jobs) {
      if (j.state !== "running") continue;
      if (j.phases.length) {
        if (tickPhases(j)) {
          j.state = "done";
          j.finishedUnixMs = BigInt(this.now);
          j.message = "";
          this.applyMove(j);
        }
        continue;
      }
      j.bytesDone = j.bytesDone + BigInt(Math.min(Number(j.bytesTotal - j.bytesDone), 180_000_000));
      if (j.bytesDone >= j.bytesTotal) {
        j.state = "done";
        j.finishedUnixMs = BigInt(this.now);
        j.message = j.kind ? "" : "verified";
        if (j.onDone) j.onDone();
        else this.applyMove(j);
      } else j.message = j.kind ? "" : "copying";
    }
    if (this.installer.provisioning && this.installer.progress < 1) {
      this.installer.progress = Math.min(1, this.installer.progress + 0.02);
      const steps = ["partitioning", "writing image", "sealing keys", "first boot"];
      const step = steps[Math.min(steps.length - 1, Math.floor(this.installer.progress * steps.length))];
      if (this.installer.log.at(-1) !== step) this.installer.log.push(step);
    }
    this.changed();
  }

  // --- controls -----------------------------------------------------------

  control(name: string, action: "start" | "stop" | "restart" | "remove" | "update" | "rollback"): ServiceStatus {
    const s = this.services.find((x) => x.spec.name === name);
    if (!s) throw new Error(`no Service ${name}`);
    s.statusUnixMs = this.now;
    switch (action) {
      case "start":
      case "restart":
        s.state = ServiceStatus_State.STARTING;
        s.healthy = false;
        s.message = "";
        s.looping = false;
        s.readyAt = this.tickCount + 6;
        break;
      case "stop":
        s.state = ServiceStatus_State.STOPPED;
        s.healthy = false;
        s.looping = false;
        s.readyAt = undefined;
        s.message = "stopped by you";
        break;
      case "remove":
        this.services = this.services.filter((x) => x !== s);
        this.records = this.records.map((r) => (r.kind === "service" && r.id === name ? { ...r, deleted: true, version: r.version + 1n } : r));
        s.state = ServiceStatus_State.REMOVING;
        break;
      case "update":
        for (const c of s.spec.components) {
          c.previousImage = c.image;
          c.image = c.image.replace(/@sha256:.*/, "@sha256:" + "5c".repeat(32));
        }
        s.spec.previousImage = s.spec.image;
        s.spec.image = s.spec.image.replace(/@sha256:.*/, "@sha256:" + "5c".repeat(32));
        s.state = ServiceStatus_State.STARTING;
        s.readyAt = this.tickCount + 10;
        s.message = "pulling image";
        break;
      case "rollback":
        if (s.spec.previousImage) [s.spec.image, s.spec.previousImage] = [s.spec.previousImage, ""];
        for (const c of s.spec.components) if (c.previousImage) [c.image, c.previousImage] = [c.previousImage, ""];
        s.state = ServiceStatus_State.STARTING;
        s.readyAt = this.tickCount + 6;
        break;
    }
    this.changed();
    return this.status(s);
  }

  install(spec: ServiceSpec, nodeId: string): ServiceStatus {
    if (this.services.some((s) => s.spec.name === spec.name)) throw new Error(`a Service named ${spec.name} already exists`);
    const def = this.spaces.find((s) => s.defaultForNew);
    if (!def) throw new Error("no Storage Space is marked as the default for new Services");
    const base = 20010 + this.services.length * 10;
    const pages = (spec.pages.length ? spec.pages : spec.webPort ? [{ name: "web", port: spec.webPort, path: spec.webPath, healthHttp: spec.healthHttp, component: spec.webComponent }] : []).map((p, i) => ({ ...p, hostPort: base + i }));
    const used = new Set(this.services.map((s) => s.spec.address));
    let n = 10;
    while (used.has(`10.90.0.${n}`)) n++;
    const full = create(ServiceSpecSchema, { ...spec, $typeName: undefined, nodeId, createdUnixMs: BigInt(this.now), pages, webHostPort: pages[0]?.hostPort ?? 0, address: spec.address || `10.90.0.${n}` } as unknown as SpecInit);
    // Decision 335: scratch volumes go to the Scratch Space when there is one.
    const scratch = scratchSpace(this.spaces);
    for (const v of full.volumes) if (!full.volumeSpaces[v.name]) full.volumeSpaces[v.name] = (isScratch(v) && scratch?.spaceId) || def.spaceId;
    const s = this.service(full, ServiceStatus_State.STARTING, { readyAt: this.tickCount + 8, message: "pulling image" });
    this.services.push(s);
    this.rebuildRecords();
    return this.status(s);
  }

  logs(name: string, lines: number, component = ""): string[] {
    const s = this.services.find((x) => x.spec.name === name);
    if (!s) return [];
    if (s.spec.components.length) {
      // As journalctl interleaves them, each line named by its container.
      const names = component ? [component] : s.spec.components.map((c) => c.name);
      const base = this.now - lines * 1000;
      return Array.from({ length: lines }, (_, i) => {
        const c = names[i % names.length];
        const msg = c === "database" ? "checkpoint complete: wrote 12 buffers" : c === "redis" ? "DB saved on disk" : c === "machine-learning" ? `model loaded in ${200 + (i % 9) * 10}ms` : `GET /api/assets 200 ${(i * 7) % 90}ms`;
        return `${new Date(base + i * 1000).toISOString()} ${name}-${c}[${300 + names.indexOf(c)}]: ${msg}`;
      });
    }
    const out: string[] = [];
    const base = this.now - lines * 1000;
    for (let i = 0; i < lines; i++) {
      const ts = new Date(base + i * 1000).toISOString();
      if (s.looping && i % 5 === 4) out.push(`${ts} [FATAL] you must accept the EULA (setting EULA=true)`);
      else if (i % 7 === 0) out.push(`${ts} [INFO] ${s.spec.name}: listening on :${s.spec.webPort || s.spec.hostPorts[0] || "0"}`);
      else out.push(`${ts} [INFO] ${s.spec.name}: request handled in ${Math.round(Math.random() * 90)}ms`);
    }
    return out;
  }

  /** Decision 214: the Node closes its update in its own record. */
  endUpdate(n: DemoNode, outcome: UpdateRun_Outcome) {
    if (!n.updatingSince) return;
    n.runs = [...n.runs, { startedUnixMs: BigInt(n.updatingSince), endedUnixMs: BigInt(this.now), target: n.update.target, outcome }].slice(-20);
    n.updatingSince = undefined;
  }

  startUpdate(nodeId: string, image: string) {
    const n = this.node(nodeId);
    n.updatingSince = this.now;
    n.update.state = UpdateStatus_State.UPDATING;
    n.update.target = image;
    n.update.progress = 0;
    n.update.message = "downloading";
    this.changed();
  }

  reboot(nodeId: string) {
    const n = this.node(nodeId);
    n.reachable = false;
    n.rebootAt = this.now + 20_000;
    if (n.update.staged) {
      n.update.booted = n.update.staged;
      n.update.staged = undefined;
      n.imageDigest = n.update.booted!.digest;
    }
    this.changed();
  }

  rename(nodeId: string, name: string) {
    this.node(nodeId).name = name;
    this.rebuildRecords();
  }

  // --- files --------------------------------------------------------------

  private seedFiles() {
    const t = this.now;
    const f = (name: string, size: number, drives: string[], nodeId: string, daysAgo = 10): FileNode => ({ name, dir: false, size, modified: t - daysAgo * 86400_000, drives, nodeId });
    const d = (name: string, children: FileNode[], drives: string[], nodeId: string): FileNode => ({ name, dir: true, size: 0, modified: t - 3 * 86400_000, drives, nodeId, children });
    this.files.set("space:media", [
      { name: "Movies", dir: true, size: 0, modified: t - 3 * 86400_000, drives: ["sda", "sdb"], nodeId: NODE_A, children: [f("Arrival (2016).mkv", 8.2 * GiB, ["sda"], NODE_A), f("Dune (2021).mkv", 14.1 * GiB, ["sdb"], NODE_A), f("Paddington 2 (2017).mkv", 6.4 * GiB, ["sda"], NODE_B)], also: [{ nodeId: NODE_B, drives: ["sda"] }] },
      { name: "Photos", dir: true, size: 0, modified: t - 9 * 86400_000, drives: ["sda", "sdb", "sdc", "sdd", "sde", "sdf", "sdg", "sdh", "sdi", "sdj", "sdk", "sdl"], nodeId: NODE_A, children: [f("2019.zip", 2.2 * GiB, ["sda"], NODE_A, 400)], also: [{ nodeId: NODE_B, drives: ["sda", "sdb", "sdc", "sdd", "sde", "sdf", "sdg", "sdh"] }] },
      d("Shows", [d("Severance", [f("S01E01.mkv", 2.1 * GiB, ["sda"], NODE_B), f("S01E02.mkv", 2.0 * GiB, ["sda"], NODE_B)], ["sda"], NODE_B)], ["sda"], NODE_B),
      d("Music", [f("library.db", 42e6, ["sdb"], NODE_A)], ["sdb"], NODE_A),
      // One file of each kind the preview shows (decision 178).
      d("Documents", [f("README.md", 1.2e3, ["sdb"], NODE_A, 2), f("notes.txt", 820, ["sdb"], NODE_A, 5), f("jellyfin.yaml", 610, ["sdb"], NODE_A, 8), f("running-costs.xlsx", 18e3, ["sdb"], NODE_A, 3), f("letter.docx", 24e3, ["sdb"], NODE_A, 12), f("manual.pdf", 1.1e3, ["sdb"], NODE_A, 30), f("lake.jpg", 2.4e6, ["sda"], NODE_B, 60), f("chime.wav", 88e3, ["sda"], NODE_B, 1), f("trailer.mp4", 48e6, ["sda"], NODE_B, 14), f("photos-2023.zip", 1.4 * GiB, ["sda"], NODE_B, 200)], ["sda", "sdb"], NODE_A),
    ]);
    // Services' own folders under .Services (decision 205).
    this.files.set("space:general", [
      d(
        ".Services",
        [
          d("jellyfin", [d("config", [f("system.xml", 12e3, ["nvme0n1"], NODE_A)], ["nvme0n1"], NODE_A)], ["nvme0n1"], NODE_A),
          d("paperless", [d("data", [f("index.db", 220e6, ["nvme0n1"], NODE_A)], ["nvme0n1"], NODE_A)], ["nvme0n1"], NODE_A),
          d("uptime", [f("kuma.db", 9e6, ["nvme0n1"], NODE_B)], ["nvme0n1"], NODE_B),
        ],
        ["nvme0n1"],
        NODE_A,
      ),
      d("Scans", [f("2026-10-02.pdf", 310e3, ["nvme0n1"], NODE_A, 26), f(".DS_Store", 6e3, ["nvme0n1"], NODE_A, 26)], ["nvme0n1"], NODE_A),
    ]);
    this.files.set("drive:sda@" + NODE_B, [
      d("media", [], ["sda"], NODE_B),
      d("Downloads", [f("ubuntu-24.04.iso", 5.9 * GiB, ["sda"], NODE_B, 200), f("family-reunion.mp4", 3.2 * GiB, ["sda"], NODE_B, 90), d("photos-phone", [f("IMG_2041.jpg", 4.1e6, ["sda"], NODE_B, 60), f("IMG_2042.jpg", 3.9e6, ["sda"], NODE_B, 60)], ["sda"], NODE_B)], ["sda"], NODE_B),
      d("old-backups", [f("2021-laptop.tar", 120 * GiB, ["sda"], NODE_B, 700)], ["sda"], NODE_B),
    ]);
    this.files.set("drive:sdb@" + NODE_A, [d("media", [], ["sdb"], NODE_A), d("photos-2019", [f("holiday.zip", 2.2 * GiB, ["sdb"], NODE_A, 400)], ["sdb"], NODE_A)]);
  }

  private tree(scope: { spaceId?: string; driveId?: string }, nodeId: string): FileNode[] {
    if (scope.spaceId) return this.files.get("space:" + scope.spaceId) ?? [];
    return this.files.get(`drive:${scope.driveId}@${nodeId}`) ?? [];
  }

  /** The folder at parts under root, made where missing (a move's destination parents). */
  private mkdirs(root: FileNode[], parts: string[], nodeId: string): FileNode[] {
    let cur = root;
    for (const part of parts) {
      let next = cur.find((n) => n.name === part && n.dir);
      if (!next) {
        next = { name: part, dir: true, size: 0, modified: this.now, drives: [], nodeId, children: [] } as FileNode;
        cur.push(next);
      }
      next.children ??= [];
      cur = next.children;
    }
    return cur;
  }

  private walk(root: FileNode[], path: string): FileNode[] | undefined {
    let cur = root;
    for (const part of path.split("/").filter(Boolean)) {
      const next = cur.find((n) => n.name === part && n.dir);
      if (!next) return undefined;
      cur = next.children ?? [];
    }
    return cur;
  }

  listDir(scope: { spaceId?: string; driveId?: string }, nodeId: string, path: string): Entry[] {
    const dir = this.walk(this.tree(scope, nodeId), path);
    if (!dir) throw new Error(`no such folder: ${path || "/"}`);
    return dir.map((n) => ({ name: n.name, dir: n.dir, sizeBytes: BigInt(Math.round(n.size)), modifiedUnixMs: BigInt(n.modified), locations: [...n.drives.map((d) => ({ nodeId: n.nodeId, driveId: d })), ...(n.also ?? []).flatMap((a) => a.drives.map((d) => ({ nodeId: a.nodeId, driveId: d })))] })) as Entry[];
  }

  makeDir(scope: { spaceId?: string; driveId?: string }, nodeId: string, path: string) {
    const parts = path.split("/").filter(Boolean);
    const name = parts.pop();
    if (!name) throw new Error("name the new folder");
    // As the Node (206): only Maître's own names are refused.
    if (name.startsWith(".maitre") || name === ".mergerfs") throw new Error(`"${name}" is a name Maître keeps for itself`);
    const key = scope.spaceId ? "space:" + scope.spaceId : `drive:${scope.driveId}@${nodeId}`;
    if (!this.files.has(key)) this.files.set(key, []);
    const parent = this.walk(this.files.get(key)!, parts.join("/"));
    if (!parent) throw new Error(`${path}: the folder it goes in does not exist`);
    if (parent.some((n) => n.name === name)) throw Object.assign(new Error(`${path} already exists`), { exists: true });
    const drive = scope.driveId ?? this.drives.find((d) => d.nodeId === nodeId)?.driveId ?? "";
    parent.push({ name, dir: true, size: 0, modified: this.now, drives: drive ? [drive] : [], nodeId, children: [] });
  }

  /** An upload from the browser: the entry, and its contents for previews. */
  upload(scope: { spaceId?: string; driveId?: string }, nodeId: string, path: string, blob: Blob) {
    const parts = path.split("/").filter(Boolean);
    const name = parts.pop()!;
    const key = scope.spaceId ? "space:" + scope.spaceId : `drive:${scope.driveId}@${nodeId}`;
    if (!this.files.has(key)) this.files.set(key, []);
    let dir = this.files.get(key)!;
    const drive = scope.driveId ?? this.drives.find((d) => d.nodeId === nodeId)?.driveId ?? "";
    for (const part of parts) {
      let next = dir.find((n) => n.name === part && n.dir);
      if (!next) dir.push((next = { name: part, dir: true, size: 0, modified: this.now, drives: drive ? [drive] : [], nodeId, children: [] }));
      dir = next.children ??= [];
    }
    if (dir.some((n) => n.name === name)) return false;
    dir.push({ name, dir: false, size: blob.size, modified: this.now, drives: drive ? [drive] : [], nodeId });
    this.blobs.set(scope.spaceId ? `space:${scope.spaceId}:${path}` : `drive:${scope.driveId}@${nodeId}:${path}`, blob);
    this.changed();
    return true;
  }

  /** Zip and Unzip as quick jobs: the archive or folder appears when done. */
  archiveJob(kind: "zip" | "unzip", scope: { spaceId?: string; driveId?: string }, nodeId: string, folder: string, names: string[], archive: string): string {
    const job: DemoJob = { jobId: `job-${this.nextJob++}`, state: "running", message: "", bytesDone: 0n, bytesTotal: 1000n, current: archive, startedUnixMs: BigInt(this.now), finishedUnixMs: 0n, kind, summary: kind === "zip" ? `Zip ${names.length === 1 ? names[0] : `${names.length} items`} into ${archive}` : `Unzip ${names[0]} into ${archive}`, request: { from: scope, path: folder } as MoveRequest, nodeId, phases: [] };
    job.onDone = () => {
      const dir = this.walk(this.tree(scope, nodeId), folder);
      if (!dir) return;
      const drive = scope.driveId ?? this.drives.find((d) => d.nodeId === nodeId)?.driveId ?? "";
      if (kind === "zip") dir.push({ name: archive, dir: false, size: 1000, modified: this.now, drives: [drive], nodeId });
      else dir.push({ name: archive, dir: true, size: 0, modified: this.now, drives: [drive], nodeId, children: [{ name: "unpacked.txt", dir: false, size: 120, modified: this.now, drives: [drive], nodeId }] });
    };
    this.jobs.push(job);
    this.changed();
    return job.jobId;
  }

  /** Delete as a quick job: the entries go when it is done. */
  deleteJob(scope: { spaceId?: string; driveId?: string }, nodeId: string, folder: string, names: string[]): string {
    const job: DemoJob = { jobId: `job-${this.nextJob++}`, state: "running", message: "", bytesDone: 0n, bytesTotal: 1000n, current: folder, startedUnixMs: BigInt(this.now), finishedUnixMs: 0n, kind: "delete", summary: `Delete ${names.length === 1 ? names[0] : `${names.length} items`}`, request: { from: scope, path: folder } as MoveRequest, nodeId, phases: [] };
    job.onDone = () => {
      const dir = this.walk(this.tree(scope, nodeId), folder);
      if (!dir) return;
      for (const n of names) {
        const i = dir.findIndex((e) => e.name === n);
        if (i >= 0) dir.splice(i, 1);
      }
    };
    this.jobs.push(job);
    this.changed();
    return job.jobId;
  }

  freeName(scope: { spaceId?: string; driveId?: string }, nodeId: string, folder: string, stem: string, ext: string) {
    const dir = this.walk(this.tree(scope, nodeId), folder) ?? [];
    let name = stem + ext;
    for (let i = 2; dir.some((n) => n.name === name); i++) name = `${stem} ${i}${ext}`;
    return name;
  }

  usage(scope: { spaceId?: string; driveId?: string }, nodeId: string, path: string): { bytes: bigint; files: bigint } {
    const dir = this.walk(this.tree(scope, nodeId), path) ?? [];
    // A Space that does not span Nodes is one Pool per Node: count this Node's files only.
    const local = !!scope.spaceId && !this.spaces.find((s) => s.spaceId === scope.spaceId)?.spanNodes;
    let bytes = 0;
    let files = 0;
    const rec = (ns: FileNode[]) => {
      for (const n of ns) {
        if (n.dir) rec(n.children ?? []);
        else if (!local || n.nodeId === nodeId) {
          bytes += n.size;
          files++;
        }
      }
    };
    rec(dir);
    return { bytes: BigInt(Math.round(bytes)), files: BigInt(files) };
  }

  move(req: MoveRequest, nodeId: string): string {
    const u = this.usage({ spaceId: req.from?.spaceId, driveId: req.from?.driveId }, nodeId, req.path);
    const parent = this.walk(this.tree({ spaceId: req.from?.spaceId, driveId: req.from?.driveId }, nodeId), req.path.split("/").slice(0, -1).join("/"));
    const item = parent?.find((n) => n.name === req.path.split("/").at(-1));
    const total = item && !item.dir ? BigInt(Math.round(item.size)) : u.bytes;
    const job: DemoJob = { jobId: `job-${this.nextJob++}`, state: "running", message: "", bytesDone: 0n, bytesTotal: total || 1n, current: req.path, startedUnixMs: BigInt(this.now), finishedUnixMs: 0n, kind: "", summary: "", request: req, nodeId, ...demoPhases(item && !item.dir ? 1n : u.files, total || 1n) };
    this.jobs.push(job);
    this.changed();
    return job.jobId;
  }

  private applyMove(j: DemoJob) {
    const req = j.request;
    const from = this.tree({ spaceId: req.from?.spaceId, driveId: req.from?.driveId }, j.nodeId);
    const parts = req.path.split("/").filter(Boolean);
    const parent = this.walk(from, parts.slice(0, -1).join("/"));
    const idx = parent?.findIndex((n) => n.name === parts.at(-1)) ?? -1;
    if (!parent || idx < 0) return;
    const [item] = parent.splice(idx, 1);
    const toNode = req.toNodeId || j.nodeId;
    // to_path names the item itself: walk to its parent, take its name.
    const toParts = (req.toPath || req.path).split("/").filter(Boolean);
    item.name = toParts.pop() ?? item.name;
    const dest = this.mkdirs(this.tree({ spaceId: req.toSpace }, toNode), toParts, toNode);
    const retarget = (n: FileNode) => {
      n.nodeId = toNode;
      n.drives = req.toDriveId ? [req.toDriveId] : [this.drives.find((d) => d.nodeId === toNode && d.spaces.includes(req.toSpace))?.driveId ?? "nvme0n1"];
      n.children?.forEach(retarget);
    };
    retarget(item);
    (dest ?? this.files.get("space:" + req.toSpace) ?? []).push(item);
    this.changed();
  }

  /** MoveVolume: stop, queue the folder move, follow the spec when done, restart. */
  moveVolume(name: string, volume: string, toSpace: string, nodeId: string): string {
    const s = this.services.find((x) => x.spec.name === name);
    if (!s) throw new Error(`no Service ${name}`);
    if (!s.spec.volumes.some((v) => v.name === volume)) throw new Error(`${name} has no volume ${volume}`);
    const from = s.spec.volumeSpaces[volume];
    if (from === toSpace) throw new Error(`volume ${volume} is already in Space ${toSpace}`);
    if (!this.spaces.some((sp) => sp.spaceId === toSpace)) throw new Error(`no Space ${toSpace}`);
    const wasRunning = s.state === ServiceStatus_State.RUNNING || s.state === ServiceStatus_State.STARTING;
    s.state = ServiceStatus_State.STOPPED;
    s.healthy = false;
    s.readyAt = undefined;
    s.message = `stopped while ${volume} moves to ${toSpace}`;
    s.statusUnixMs = this.now;
    const path = `.Services/${name}/${volume}`;
    const req = { from: { spaceId: from, driveId: "" }, path, toSpace, toPath: path, toNodeId: "", toDriveId: "", fromNodeId: "" } as MoveRequest;
    const job: DemoJob = { jobId: `job-${this.nextJob++}`, state: "running", message: "copying", bytesDone: 0n, bytesTotal: BigInt(Math.round(1.5 * GiB)), current: path, startedUnixMs: BigInt(this.now), finishedUnixMs: 0n, kind: "", summary: "", request: req, nodeId, phases: [], onDone: () => {
      s.spec.volumeSpaces[volume] = toSpace;
      this.rebuildRecords();
      if (wasRunning) {
        s.state = ServiceStatus_State.STARTING;
        s.readyAt = this.tickCount + 4;
      }
      s.message = "";
      s.statusUnixMs = this.now;
    } };
    this.jobs.push(job);
    this.changed();
    return job.jobId;
  }

  cancelJob(id: string) {
    const j = this.jobs.find((x) => x.jobId === id);
    if (j && j.state === "running") {
      j.state = "cancelled";
      j.finishedUnixMs = BigInt(this.now);
      j.message = "cancelled; source untouched";
    }
    this.changed();
  }

  // --- subscriptions ------------------------------------------------------

  subscribe(fn: () => void): () => void {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  }

  private changed() {
    for (const fn of this.listeners) fn();
  }
}

let shared: DemoFleet | undefined;
let timer: ReturnType<typeof setInterval> | undefined;

/** The one demo Fleet of this Console, ticking once a second. */
export function demoFleet(): DemoFleet {
  if (!shared) {
    shared = new DemoFleet();
    // `?empty=spaces` starts the demo with no Storage Space (empty-state fixture).
    if (typeof window !== "undefined" && new URLSearchParams(window.location.search).get("empty") === "spaces") {
      shared.spaces = [];
      for (const d of shared.drives) d.spaces = [];
      shared.rebuildRecords();
    }
    if (typeof window !== "undefined") {
      timer = setInterval(() => shared!.tick(), 1000);
      (window as unknown as { demo: DemoFleet }).demo = shared;
    }
  }
  return shared;
}

/** For tests: a fresh Fleet, no clock. */
export function resetDemoFleet() {
  if (timer) clearInterval(timer);
  timer = undefined;
  shared = undefined;
}
