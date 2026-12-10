import { beforeEach, describe, expect, it } from "vitest";
import { Code, ConnectError, createClient } from "@connectrpc/connect";
import { create, fromBinary, toBinary } from "@bufbuild/protobuf";
import { NodeService } from "@/gen/maitre/v1/node_pb";
import { ServiceService, ServiceStatus_State, ControlServiceRequest_Action } from "@/gen/maitre/v1/service_pb";
import { FilesService } from "@/gen/maitre/v1/files_pb";
import { GrantSchema, GrantsNeededSchema, NodeSchema } from "@/gen/maitre/v1/fleet_pb";
import { InstallerService, Provisioning_Phase } from "@/gen/maitre/v1/installer_pb";
import { gapLine, nodeDown, nodeWord, provisioningLine, readFleet, syncGaps } from "@/fleet/useFleet";
import { createReach, wayLine } from "@/fleet/reach";
import { notices } from "@/app/notices";
import { DemoFleet, INSTALLER_ID, NODE_A, NODE_B } from "./fleet";
import { createDemoTransport } from "./transport";

let fleet: DemoFleet;
const at = (addr: string) => ({
  node: createClient(NodeService, createDemoTransport(addr, fleet)),
  services: createClient(ServiceService, createDemoTransport(addr, fleet)),
  files: createClient(FilesService, createDemoTransport(addr, fleet)),
});
const A = "10.0.0.5:7443";
const B = "10.0.0.6:7443";

beforeEach(() => {
  fleet = new DemoFleet();
});

describe("demo Fleet", () => {
  it("answers GetFleetStatus for every Node from either Node, itself first", async () => {
    const fromA = await at(A).node.getFleetStatus({});
    expect(fromA.nodeId).toBe(NODE_A);
    expect(fromA.nodes.map((n) => n.nodeId)).toEqual([NODE_A, NODE_B]);
    expect(fromA.nodes.every((n) => n.reachable && n.metrics)).toBe(true);
    expect(fromA.nodes[1].services.map((s) => s.spec?.name).sort()).toEqual(["minecraft", "qbittorrent", "uptime", "vpn"]);
    const fromB = await at(B).node.getFleetStatus({});
    expect(fromB.nodes[0].nodeId).toBe(NODE_B);
  });

  it("serves the synced records, decodable, from any Node", async () => {
    const recs = (await at(B).node.listRecords({ kind: "node" })).records;
    expect(recs.map((r) => fromBinary(NodeSchema, r.body).name).sort()).toEqual(["Alder", "Basalt"]);
    const all = (await at(A).node.listRecords({})).records;
    expect(new Set(all.map((r) => r.kind))).toEqual(new Set(["catalogs", "fleet", "grant", "node", "trusted_device", "space", "drive", "service", "update_policy", "tailscale", "public_settings", "fleet_settings"]));
  });

  it("makes a switched-off Node unreachable directly and in the anchor's view", async () => {
    fleet.setReachable(NODE_B, false);
    await expect(at(B).node.getNodeInfo({})).rejects.toThrow(/no route to host/);
    fleet.tick(fleet.now + 61_000);
    const fromA = await at(A).node.getFleetStatus({});
    expect(fromA.nodes.find((n) => n.nodeId === NODE_B)?.reachable).toBe(false);
    expect(fromA.nodes.find((n) => n.nodeId === NODE_A)?.reachable).toBe(true);
    fleet.setReachable(NODE_B, true);
    expect((await at(B).node.getNodeInfo({})).node?.name).toBe("Basalt");
  });

  it("runs the script: a Starting Service comes up, a stopped one starts on request", async () => {
    const before = await at(B).services.listServices({});
    expect(before.services.find((s) => s.spec?.name === "uptime")?.state).toBe(ServiceStatus_State.STARTING);
    for (let i = 0; i < 30; i++) fleet.tick(fleet.now + 1000);
    const after = await at(B).services.listServices({});
    const uptime = after.services.find((s) => s.spec?.name === "uptime");
    expect(uptime?.state).toBe(ServiceStatus_State.RUNNING);
    expect(uptime?.healthy).toBe(true);

    const r = await at(A).services.controlService({ name: "paperless", action: ControlServiceRequest_Action.START });
    expect(r.service?.state).toBe(ServiceStatus_State.STARTING);
    for (let i = 0; i < 8; i++) fleet.tick(fleet.now + 1000);
    expect((await at(A).services.listServices({})).services.find((s) => s.spec?.name === "paperless")?.state).toBe(ServiceStatus_State.RUNNING);
  });

  it("installs from the Catalog on the asked Node and lists it Fleet-wide", async () => {
    const r = await at(B).services.installService({ spec: { name: "status", catalogId: "uptime-kuma", image: "x", webPort: 3001, volumes: [{ name: "data", path: "/app/data" }] } });
    expect(r.service?.spec?.nodeId).toBe(NODE_B);
    expect(r.service?.spec?.volumeSpaces).toEqual({ data: "general" });
    const recs = (await at(A).node.listRecords({ kind: "service" })).records;
    expect(recs.some((x) => x.id === "status")).toBe(true);
  });

  it("moves files with a job that finishes and relocates the entry", async () => {
    const before = await at(B).files.listDir({ scope: { driveId: "sda" }, path: "Downloads" });
    expect(before.entries.map((e) => e.name)).toContain("family-reunion.mp4");
    const { jobId } = await at(B).files.move({ from: { driveId: "sda" }, path: "Downloads/family-reunion.mp4", toSpace: "media", toPath: "Movies/family-reunion.mp4" });
    for (let i = 0; i < 40; i++) fleet.tick(fleet.now + 1000);
    const jobs = (await at(B).files.listJobs({})).jobs;
    expect(jobs.find((j) => j.jobId === jobId)?.state).toBe("done");
    const movies = await at(A).files.listDir({ scope: { spaceId: "media" }, path: "Movies" });
    expect(movies.entries.map((e) => e.name)).toContain("family-reunion.mp4");
    const after = await at(B).files.listDir({ scope: { driveId: "sda" }, path: "Downloads" });
    expect(after.entries.map((e) => e.name)).not.toContain("family-reunion.mp4");
  });

  it("reads a Node's logs from listed sources only", async () => {
    const r = await at(B).node.getNodeLogs({});
    expect(r.sources[0].id).toBe("agent");
    expect(r.sources.map((x) => x.id)).toContain("service:minecraft");
    expect(r.lines.length).toBeGreaterThan(0);
    await expect(at(B).node.getNodeLogs({ source: "sshd.service" })).rejects.toThrow(/no log source/);
  });

  it("deletes as a job, but never a folder a Service uses", async () => {
    await expect(at(A).files.delete({ scope: { spaceId: "general" }, names: [".Services"] })).rejects.toThrow(/jellyfin uses general\/\.Services\/jellyfin\/config/);
    await expect(at(A).files.delete({ scope: { spaceId: "general" }, folder: ".Services", names: ["jellyfin"] })).rejects.toThrow(/jellyfin uses/);
    const { jobId } = await at(A).files.delete({ scope: { spaceId: "media" }, folder: "Documents", names: ["notes.txt"] });
    for (let i = 0; i < 5; i++) fleet.tick(fleet.now + 1000);
    expect((await at(A).files.listJobs({})).jobs.find((j) => j.jobId === jobId)?.kind).toBe("delete");
    const docs = await at(A).files.listDir({ scope: { spaceId: "media" }, path: "Documents" });
    expect(docs.entries.map((e) => e.name)).not.toContain("notes.txt");
  });

  it("refuses what the agent would refuse", async () => {
    await expect(at(A).node.renameNode({ name: "basalt" })).rejects.toThrow(/already exists/);
    await expect(at(A).services.controlService({ name: "nope", action: ControlServiceRequest_Action.STOP })).rejects.toThrow(/no Service/);
    await expect(at("10.0.0.99:7443").node.getNodeInfo({})).rejects.toThrow(/nothing answers/);
  });
});

describe("ADR 0007", () => {
  it("a Node with problems is reachable and needs attention, not Unreachable", async () => {
    fleet.setProblems(NODE_B, ["runs Maître Server 95c3d8a, which cannot answer PushStatus; update it"]);
    const st = (await at(A).node.getFleetStatus({})).nodes.find((n) => n.nodeId === NODE_B);
    expect(st?.reachable).toBe(true);
    expect(nodeWord(st, fleet.now)).toBe("Attention");
    expect(nodeDown(nodeWord(st, fleet.now))).toBe(false);
  });
});

describe("ADR 0012", () => {
  /** One round of the Console: read the Fleet through Alder, then see how each Node is reached. */
  async function round(reach: ReturnType<typeof createReach>) {
    const anchor = { nodeId: NODE_A, addr: A };
    const snap = { ...(await readFleet(anchor, [], (t) => createDemoTransport(t.addr, fleet))), anchor, at: fleet.now };
    return { ...snap, status: await reach(anchor, snap.status, [{ fingerprint: NODE_B, addr: B }], fleet.now) };
  }
  const demoReach = () => createReach({ wayOf: async (id) => fleet.wayOf(id), probe: async (t) => void (await at(t.addr).node.getNodeInfo({})) });

  it("reaches Basalt through Alder's Relay, and Basalt is Healthy", async () => {
    const snap = await round(demoReach());
    expect(wayLine(snap, NODE_A, fleet.now)).toBe("at home");
    expect(wayLine(snap, NODE_B, fleet.now)).toBe("through Alder");
    expect(nodeWord(snap.status.get(NODE_B), fleet.now)).toBe("Healthy");
  });

  it("calls Basalt unreachable once neither this device nor Alder reaches it", async () => {
    const reach = demoReach();
    fleet.setReachable(NODE_B, false);
    fleet.tick(fleet.now + 61_000);
    await round(reach);
    await new Promise((r) => setTimeout(r, 0));
    const snap = await round(reach);
    expect(nodeWord(snap.status.get(NODE_B), fleet.now)).toBe("Unreachable");
    expect(wayLine(snap, NODE_B, fleet.now)).toBe("unreachable");
  });
});

describe("decision 168", () => {
  it("reports an out-of-sync Node once, from whichever side saw it", async () => {
    const g = { nodeId: NODE_B, aheadNodeId: NODE_A, count: 2, records: ["service jellyfin", "service uptime-kuma"] };
    fleet.setSyncGaps([g]);
    const res = await at(A).node.getFleetStatus({});
    const snap = { anchor: { nodeId: NODE_A, addr: A }, nodes: [{ nodeId: NODE_A, name: "Alder" }, { nodeId: NODE_B, name: "Basalt" }], status: new Map(res.nodes.map((n) => [n.nodeId, n])), spaces: [{ defaultForNew: true }] } as never;
    const gaps = syncGaps(snap);
    expect(gaps).toHaveLength(1);
    expect(gapLine(gaps[0])).toBe("2 records (service jellyfin, service uptime-kuma)");
    const n = notices(snap, [], null).find((x) => x.id.startsWith("out-of-sync"));
    expect(n?.title).toBe("Basalt is out of sync");
    expect(n?.detail).toContain("behind Alder on 2 records");
  });
});

describe("a Node being installed", () => {
  it("is Provisioning in every Console, from the anchor, until it talks", async () => {
    const ins = fleet.installer;
    await createClient(InstallerService, createDemoTransport(ins.addr, fleet)).provision({ nodeName: "Cedar", targetDisk: "/dev/nvme0n1" });
    // The Console that started it puts the record through a sponsor.
    const body = toBinary(NodeSchema, create(NodeSchema, { nodeId: INSTALLER_ID, name: "Cedar", addresses: [ins.addr], provisionedUnixMs: BigInt(fleet.now) }));
    await at(A).node.putRecord({ record: { kind: "node", id: INSTALLER_ID, body } });
    for (let i = 0; i < 10; i++) fleet.tick(fleet.now + 1000);

    // Another Console reads Basalt as its anchor.
    const st = (await at(B).node.getFleetStatus({})).nodes.find((n) => n.nodeId === INSTALLER_ID);
    expect(st?.provisioning?.phase).toBe(Provisioning_Phase.INSTALLING);
    expect(nodeWord(st, fleet.now)).toBe("Provisioning");
    expect(nodeDown("Provisioning")).toBe(true);
    expect(provisioningLine(st)).toMatch(/^20% · /);
  });

  it("raises a notice when the install failed, not an unreachable one", () => {
    const st = { nodeId: "c", reachable: false, provisioning: { phase: Provisioning_Phase.FAILED, message: "disk too small" } } as never;
    const snap = { nodes: [{ nodeId: "c", name: "Cedar" }], status: new Map([["c", st]]), spaces: [{ defaultForNew: true }] } as never;
    expect(notices(snap, [], null).map((n) => n.title)).toEqual(["Cedar's install failed"]);
    expect(notices(snap, [], null)[0].detail).toBe("install failed: disk too small");
  });
});

describe("MoveVolume", () => {
  it("stops the Service, moves the folder as a job, follows the spec and restarts", async () => {
    const svc = createClient(ServiceService, createDemoTransport("10.0.0.5:7443", fleet));
    const { jobId } = await svc.moveVolume({ name: "jellyfin", volume: "media", toSpace: "general" });
    expect(jobId).toMatch(/^job-/);
    let st = (await svc.listServices({})).services.find((s) => s.spec?.name === "jellyfin")!;
    expect(st.state).toBe(ServiceStatus_State.STOPPED);
    for (let i = 0; i < 20; i++) fleet.tick(fleet.now + 1000);
    st = (await svc.listServices({})).services.find((s) => s.spec?.name === "jellyfin")!;
    expect(st.spec?.volumeSpaces.media).toBe("general");
    expect(st.state).toBe(ServiceStatus_State.RUNNING);
    await expect(svc.moveVolume({ name: "jellyfin", volume: "media", toSpace: "general" })).rejects.toThrow(/already in/);
  });
});

describe("grants (decision 189)", () => {
  it("lets jellyfin restart with its granted GPU, and asks again once the grant is revoked", async () => {
    const grant = fleet.records.find((r) => r.kind === "grant" && !r.deleted)!;
    expect(fromBinary(GrantSchema, grant.body).option).toBe("AddDevice=/dev/dri");
    await at(A).services.controlService({ name: "jellyfin", action: ControlServiceRequest_Action.RESTART });
    // A replay of an older signature is refused.
    await expect(at(A).node.putRecord({ record: { kind: "grant", id: grant.id, deleted: true, signedUnixMs: grant.signedUnixMs } })).rejects.toThrow(/signed before/);
    await at(A).node.putRecord({ record: { kind: "grant", id: grant.id, deleted: true, signedUnixMs: grant.signedUnixMs + 1n } });
    fleet.rebuildRecords();
    expect(fleet.records.find((r) => r.id === grant.id)?.deleted).toBe(true);
    const err = await at(A)
      .services.controlService({ name: "jellyfin", action: ControlServiceRequest_Action.RESTART })
      .then(() => undefined, (e) => ConnectError.from(e));
    expect(err?.code).toBe(Code.FailedPrecondition);
    const need = err!.findDetails(GrantsNeededSchema)[0];
    expect(need.options).toEqual(["AddDevice=/dev/dri"]);
    expect(need.grantIds).toEqual([grant.id]);
    expect(need.imageRepository).not.toMatch(/[:@]/);
    // Stopping needs no grant.
    await at(A).services.controlService({ name: "jellyfin", action: ControlServiceRequest_Action.STOP });
  });
});

describe("SetSettings (decision 193)", () => {
  it("saves settings and auto update, restarts a running Service, and refuses what the Node would", async () => {
    const svc = at(B).services;
    const mc = () => fleet.services.find((s) => s.spec.name === "minecraft")!;
    const all = { ...mc().spec.settings, EULA: "true", VERSION: "LATEST", MEMORY: "2G", MOTD: "hi", TZ: "UTC" };
    await expect(svc.setSettings({ name: "minecraft", settings: { ...all, MOTD: "a\nb" } })).rejects.toThrow(/line break/);
    await expect(svc.setSettings({ name: "minecraft", settings: { EULA: "true" } })).rejects.toThrow(/VERSION/);
    const before = mc().spec.autoUpdate;
    await svc.setSettings({ name: "minecraft", settings: all });
    expect(mc().spec.settings.EULA).toBe("true");
    expect(mc().spec.autoUpdate).toBe(before);
    await svc.setSettings({ name: "minecraft", settings: all, autoUpdate: !before });
    expect(mc().spec.autoUpdate).toBe(!before);
  });

  it("tells the user an older Node needs updating", async () => {
    const { tooOld } = await import("@/fleet/actions");
    const old = tooOld(new ConnectError("not registered", Code.Unimplemented), "needs a newer Maître Server");
    expect(String((old as Error).message)).toBe("needs a newer Maître Server");
    const other = new ConnectError("nope", Code.InvalidArgument);
    expect(tooOld(other, "x")).toBe(other);
  });
});

describe("SetImage (decision 195)", () => {
  it("pins the new image, keeps the old for Roll back, and refuses what could break the unit", async () => {
    const svc = at(B).services;
    const mc = () => fleet.services.find((s) => s.spec.name === "minecraft")!;
    const old = mc().spec.image;
    await expect(svc.setImage({ name: "minecraft", image: "itzg/minecraft-server:java21\nExecStartPre=/bin/sh" })).rejects.toThrow(/not an image reference/);
    await svc.setImage({ name: "minecraft", image: "docker.io/itzg/minecraft-server:java21" });
    expect(mc().spec.image).toMatch(/^docker\.io\/itzg\/minecraft-server:java21@sha256:[0-9a-f]{64}$/);
    expect(mc().spec.previousImage).toBe(old);
  });
});

describe("Setup on the demo Fleet (ADR 0010)", () => {
  it("shows what the Node would write, with the Tunnel's ports and the lines' sources", async () => {
    const now = await at(B).services.previewSetup({ name: "qbittorrent" });
    const unit = now.units.find((u) => u.name === "qbittorrent.container")!;
    expect(unit.body).toContain("Network=container:vpn");
    expect(unit.body).toContain("BindsTo=vpn.service");
    // The override set in the demo is marked as the person's own.
    const i = unit.body.split("\n").indexOf("Environment=WEBUI_PORT=8080");
    expect(unit.sources[i]).toBe("override");
    // The Tunnel publishes the Service's page and wants its unit.
    const vpn = (await at(B).services.previewSetup({ name: "vpn" })).units.find((u) => u.name === "vpn.container")!;
    expect(vpn.body).toContain("Wants=qbittorrent.service");
    expect(vpn.body).toMatch(/PublishPort=127\.0\.0\.1:\d+:8080/);
  });

  it("previews a change as a change, naming what restarts, and applies it", async () => {
    const before = await at(B).services.previewSetup({ name: "qbittorrent" });
    const setup = {
      networkKind: "",
      networkTarget: "",
      fleetReach: true,
      ports: ["6881/tcp"],
      address: "10.90.0.42",
      pages: before.units.length ? [{ name: "web", port: 8080, path: "/" }] : [],
      overrides: [],
    };
    const preview = await at(B).services.previewSetup({ name: "qbittorrent", setup });
    expect(preview.restarts).toEqual(["qbittorrent", "vpn"]);
    const unit = preview.units.find((u) => u.name === "qbittorrent.container")!;
    expect(unit.body).not.toContain("Network=container:vpn");
    expect(unit.body).toContain("Network=maitre.network");
    const after = await at(B).services.setSetup({ name: "qbittorrent", setup });
    expect(after.service?.spec?.networkKind).toBe("");
    expect(after.service?.spec?.address).toBe("10.90.0.42");
    expect(after.service?.spec?.fleetReach).toBe(true);
    // The Tunnel no longer publishes for it.
    const vpn = (await at(B).services.previewSetup({ name: "vpn" })).units.find((u) => u.name === "vpn.container")!;
    expect(vpn.body).not.toContain("Wants=qbittorrent.service");
  });

  it("refuses an address another Service holds and a Tunnel that is not one", async () => {
    const page = [{ name: "web", port: 8080, path: "/" }];
    await expect(at(B).services.setSetup({ name: "qbittorrent", setup: { address: "10.90.0.10", pages: page } })).rejects.toThrow(/already has the address 10\.90\.0\.10/);
    await expect(at(B).services.setSetup({ name: "qbittorrent", setup: { networkKind: "tunnel", networkTarget: "uptime", pages: page } })).rejects.toThrow(/uptime is not a Tunnel/);
    await expect(at(B).services.setSetup({ name: "vpn", setup: { networkKind: "tunnel", networkTarget: "qbittorrent" } })).rejects.toThrow(/vpn is a Tunnel/);
    await expect(at(B).services.setSetup({ name: "qbittorrent", setup: { pages: [{ name: "Web", port: 8080 }] } })).rejects.toThrow(/page name "Web"/);
  });

  it("changes one Page's access without touching the Service's", async () => {
    const r = await at(A).services.setExposure({ name: "immich", page: "admin", exposure: "private" });
    expect(r.service?.spec?.exposure).toBe("remote");
    expect(r.service?.spec?.pages.find((p) => p.name === "admin")?.exposure).toBe("private");
    expect(r.service?.pages.find((p) => p.name === "admin")?.remoteUrl).toBe("");
    expect(r.service?.pages.find((p) => p.name === "web")?.remoteUrl).toBe("https://immich.home-fleet.ts.net");
    await expect(at(A).services.setExposure({ name: "immich", page: "nope", exposure: "private" })).rejects.toThrow(/no Page "nope"/);
  });

  it("publishes a Service at several addresses, and says where each stands (332)", async () => {
    const r = await at(A).services.setExposure({ name: "immich", exposure: "direct", publicHost: "photos.example.com", morePublicHosts: ["www.photos.example.com", "photos.example.org"] });
    expect(r.service?.spec?.publicHost).toBe("photos.example.com");
    expect(r.service?.spec?.morePublicHosts).toEqual(["www.photos.example.com", "photos.example.org"]);
    const hosts = r.service?.pages[0]?.hosts ?? [];
    expect(hosts.map((h) => h.host)).toEqual(["photos.example.com", "www.photos.example.com", "photos.example.org"]);
    // The main address is the one the Page's link opens.
    expect(hosts[0].state).toBe("up");
    expect(r.service?.pages[0]?.remoteUrl).toBe("https://photos.example.com");
    expect(hosts[1].state).toMatch(/^waiting for DNS: point www\.photos\.example\.com at /);
    const back = await at(A).services.setExposure({ name: "immich", exposure: "private" });
    expect(back.service?.spec?.morePublicHosts).toEqual([]);
    expect(back.service?.pages[0]?.hosts).toEqual([]);
  });
});
