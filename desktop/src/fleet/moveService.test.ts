import { describe, expect, it } from "vitest";
import { Code, ConnectError, type Transport } from "@connectrpc/connect";
import { DemoFleet, NODE_A, NODE_B } from "@/demo/fleet";
import { createDemoTransport } from "@/demo/transport";
import { create } from "@bufbuild/protobuf";
import { SpaceSchema } from "@/gen/maitre/v1/storage_pb";
import { carryMetrics, planMove, specFor, stepsFor } from "./moveService";
import { readFleet, type FleetService, type FleetSnapshot } from "./useFleet";

async function setup() {
  const fleet = new DemoFleet();
  const snap = { ...(await readFleet({ nodeId: NODE_A, addr: "10.0.0.5:7443" }, [], (t) => createDemoTransport(t.addr, fleet))), anchor: { nodeId: NODE_A, addr: "10.0.0.5:7443" }, at: Date.now() } as FleetSnapshot;
  const svc = (name: string) => ({ spec: snap.specs.find((s) => s.name === name)!, word: "Online", nodeUnreachable: false }) as FleetService;
  return { snap, svc };
}

describe("planMove (decision 191)", () => {
  it("copies folders in a Space each Node pools on its own, and keeps those in a spanning Space", async () => {
    const { snap, svc } = await setup();
    const jellyfin = svc("jellyfin");
    const plan = planMove(snap, jellyfin, NODE_B);
    expect(plan.blockers).toEqual([]);
    const byName = Object.fromEntries(plan.volumes.map((v) => [v.volume, v]));
    // General is not spanning: Basalt's General Pool is a different one.
    for (const v of plan.volumes.filter((v) => v.fromSpace === "general")) expect(v.copy).toBe(true);
    // Media spans both Nodes: Basalt reaches the same folder.
    for (const v of plan.volumes.filter((v) => v.fromSpace === "media")) expect(byName[v.volume].copy).toBe(false);
  });

  it("lets a volume go to another Space, and the new spec carries it with the Node's own parts cleared", async () => {
    const { snap, svc } = await setup();
    const uptime = svc("uptime");
    const vol = uptime.spec.volumes[0].name;
    const plan = planMove(snap, uptime, NODE_A, { [vol]: "media" });
    expect(plan.volumes[0]).toMatchObject({ fromSpace: "general", toSpace: "media", copy: true });
    const spec = specFor(uptime.spec, plan);
    expect(spec.volumeSpaces[vol]).toBe("media");
    expect(spec.nodeId).toBe("");
    expect(spec.webHostPort).toBe(0);
    expect(uptime.spec.volumeSpaces[vol]).toBe("general");
  });

  it("refuses when a picked folder's Space is out of the new Node's reach, and warns for infrastructure", async () => {
    const { snap, svc } = await setup();
    const jellyfin = svc("jellyfin");
    const lonely = { ...snap, spaces: snap.spaces.map((sp) => (sp.spaceId === "media" ? { ...sp, spanNodes: false } : sp)), drives: snap.drives.filter((d) => !(d.nodeId === NODE_B)) } as FleetSnapshot;
    expect(Object.keys(jellyfin.spec.volumeFolders)).not.toHaveLength(0);
    expect(planMove(lonely, jellyfin, NODE_B).blockers.join(" ")).toMatch(/cannot reach/);
    const adguard = svc("adguard");
    const infra = { ...adguard, spec: { ...adguard.spec, infrastructure: true } } as FleetService;
    expect(planMove(snap, infra, NODE_B).warnings.join(" ")).toMatch(/network infrastructure/);
  });
});

describe("planMove with scratch volumes (decision 335)", () => {
  // uptime's one volume marked as a cache, and a Scratch Space on SSDs.
  async function scratchSetup(scratchOn: string[]) {
    const { snap, svc } = await setup();
    const uptime = svc("uptime");
    const vol = uptime.spec.volumes[0].name;
    const service = { ...uptime, spec: { ...uptime.spec, volumes: [{ ...uptime.spec.volumes[0], scratch: "cache" }] } } as FleetService;
    const scratch = create(SpaceSchema, { spaceId: "scratch", name: "Scratch", placement: "local_first", nodeIds: scratchOn, scratchForNew: true, createdUnixMs: 5n });
    return { snap: { ...snap, spaces: [...snap.spaces, scratch] } as FleetSnapshot, service, vol };
  }

  it("leaves a scratch volume behind: nothing is copied and it starts empty in the new Node's Scratch Space", async () => {
    const { snap, service, vol } = await scratchSetup([NODE_A, NODE_B]);
    const plan = planMove(snap, service, NODE_B);
    expect(plan.blockers).toEqual([]);
    expect(plan.volumes[0]).toMatchObject({ volume: vol, toSpace: "scratch", copy: false, leftBehind: true, picked: false });
    expect(specFor(service.spec, plan).volumeSpaces[vol]).toBe("scratch");
    const steps = stepsFor(service, plan, "Avalon", "Basalt", true);
    expect(steps.find((s) => s.id === "copy")).toMatchObject({ label: "No data to move", state: "skipped" });
    expect(steps.find((s) => s.id === "remove")!.label).toBe(`Remove it from Avalon, keeping its data except ${vol}, which starts empty on Basalt`);
  });

  it("uses the default Space on a Node with no Drive in the Scratch Space, and a Space the person picks", async () => {
    const { snap, service, vol } = await scratchSetup([NODE_A]);
    expect(planMove(snap, service, NODE_B).volumes[0]).toMatchObject({ toSpace: "general", copy: false, leftBehind: true });
    expect(planMove(snap, service, NODE_B, { [vol]: "appdata" }).volumes[0]).toMatchObject({ toSpace: "appdata", copy: false, leftBehind: true });
  });
});

describe("carryMetrics (decision 210)", () => {
  // The demo Nodes, recording what each is asked and refusing the history calls when `old`.
  function nodes(old: Set<string>) {
    const fleet = new DemoFleet();
    const calls: { addr: string; method: string; files?: string[] }[] = [];
    const tf = (t: { addr: string }): Transport => {
      const tr = createDemoTransport(t.addr, fleet);
      return {
        ...tr,
        unary: (method, signal, timeout, header, input, ...rest) => {
          if (method.name === "ExportMetrics" || method.name === "ImportMetrics") {
            calls.push({ addr: t.addr, method: method.name, files: method.name === "ImportMetrics" ? Object.keys((input as { files: Record<string, unknown> }).files).sort() : undefined });
            if (old.has(t.addr)) return Promise.reject(new ConnectError(`procedure "/maitre.v1.NodeService/${method.name}" not registered`, Code.Unimplemented));
          }
          return tr.unary(method, signal, timeout, header, input, ...rest);
        },
      } as Transport;
    };
    return { calls, tf };
  }
  const A = { addr: "10.0.0.5:7443", fingerprint: NODE_A };
  const B = { addr: "10.0.0.6:7443", fingerprint: NODE_B };

  it("hands a moved Service's history from its old Node to its new one", async () => {
    const { calls, tf } = nodes(new Set());
    expect(await carryMetrics(A, B, "jellyfin", tf)).toBe(true);
    expect(calls).toEqual([
      { addr: A.addr, method: "ExportMetrics", files: undefined },
      { addr: B.addr, method: "ImportMetrics", files: ["cpu", "disk_read", "disk_write", "memory"] },
    ]);
  });

  it("leaves it behind without failing when either Node is from before", async () => {
    const oldFrom = nodes(new Set([A.addr]));
    expect(await carryMetrics(A, B, "jellyfin", oldFrom.tf)).toBe(false);
    expect(oldFrom.calls.map((c) => c.method)).toEqual(["ExportMetrics"]);
    const oldTo = nodes(new Set([B.addr]));
    await expect(carryMetrics(A, B, "jellyfin", oldTo.tf)).resolves.toBe(false);
  });
});
