import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { UpdateStatus_State, type UpdateStatus } from "@/gen/maitre/v1/node_pb";
import { ServiceStatus_State } from "@/gen/maitre/v1/service_pb";
import type { FleetSnapshot } from "./useFleet";
import { enqueue, servicesFill, pump, queued, remove, resetQueue, timing } from "./updateQueue";

const idle = { state: UpdateStatus_State.IDLE, progress: 0, message: "" } as UpdateStatus;
const wait = (ms = 30) => new Promise((r) => setTimeout(r, ms));

function snapWith(updating: string[]): FleetSnapshot {
  const status = new Map(["a", "b", "c"].map((id) => [id, { nodeId: id, reachable: true, lastSeenUnixMs: BigInt(Date.now()), updateState: updating.includes(id) ? 2 : 0, problems: [] }]));
  return { status, nodes: [] } as unknown as FleetSnapshot;
}

/** A Node that stages an update without restarting: idle again when its update is done. */
function node(log: string[], id: string, ok = true) {
  let done = false;
  return {
    start: async () => {
      log.push(`start ${id}`);
      if (!ok) throw new Error("no space left");
      setTimeout(() => (done = true), 20);
    },
    status: async () => (done ? idle : ({ state: UpdateStatus_State.UPDATING, progress: 0.5, message: "downloading" } as UpdateStatus)),
  };
}

const update = { kind: "update" as const, target: "img", reboot: false };

beforeEach(() => {
  timing.tick = 5;
  timing.settle = 5;
  // A Fleet that never says the Services are up: the wait gives up soon.
  timing.servicesCap = 5;
  resetQueue();
});
afterEach(() => resetQueue());

describe("the update queue", () => {
  it("runs one Node at a time, in the order asked", async () => {
    const log: string[] = [];
    pump(snapWith([]));
    enqueue("a", "A", update, node(log, "a"));
    enqueue("b", "B", update, node(log, "b"));
    expect(log).toEqual(["start a"]);
    expect(queued().map((j) => j.phase)).toEqual(["working", "waiting"]);
    await wait(80);
    expect(log).toEqual(["start a", "start b"]);
    await wait(80);
    expect(queued()).toEqual([]);
  });

  it("waits while the Fleet reports a Node updating", async () => {
    const log: string[] = [];
    pump(snapWith(["c"]));
    enqueue("a", "A", update, node(log, "a"));
    expect(log).toEqual([]);
    pump(snapWith([]));
    expect(log).toEqual(["start a"]);
  });

  it("holds the rest after a failure until it is dismissed", async () => {
    const log: string[] = [];
    pump(snapWith([]));
    enqueue("a", "A", update, node(log, "a", false));
    enqueue("b", "B", update, node(log, "b"));
    await wait();
    expect(queued().map((j) => j.phase)).toEqual(["failed", "waiting"]);
    expect(queued()[0].message).toBe("no space left");
    pump(snapWith([]));
    expect(log).toEqual(["start a"]);
    remove(queued()[0].id);
    expect(log).toEqual(["start a", "start b"]);
  });

  it("keeps the Node's typical times, asked before it goes down, on its job", () => {
    pump(snapWith(["c"]));
    enqueue("a", "A", { kind: "reboot" }, node([], "a"), { updateMs: 262_000, downtimeMs: 95_000, servicesMs: 40_000 });
    enqueue("b", "B", update, node([], "b"));
    expect(queued().map((j) => j.typical)).toEqual([
      { updateMs: 262_000, downtimeMs: 95_000, servicesMs: 40_000 },
      { updateMs: 0, downtimeMs: 0, servicesMs: 0 },
    ]);
  });

  it("cancels a waiting job and asks a Node only once", async () => {
    const log: string[] = [];
    pump(snapWith(["c"]));
    enqueue("a", "A", update, node(log, "a"));
    enqueue("a", "A", update, node(log, "a"));
    expect(queued()).toHaveLength(1);
    remove(queued()[0].id);
    pump(snapWith([]));
    expect(log).toEqual([]);
  });
});

describe("a Node back from its restart", () => {
  it("is done only once it is no longer updating", async () => {
    const log: string[] = [];
    let calls = 0;
    // Down for two polls, then back but still downloading for a while, then idle.
    const steps = ["down", "down", ...Array(8).fill("updating"), "idle"];
    pump(snapWith([]));
    enqueue("a", "A", { kind: "update", target: "img", reboot: true }, {
      start: async () => void log.push("start a"),
      status: async () => {
        const s = steps[Math.min(calls++, steps.length - 1)];
        if (s === "down") throw new Error("connection refused");
        return s === "idle" ? idle : ({ state: UpdateStatus_State.UPDATING, progress: 0.4, message: "downloading" } as UpdateStatus);
      },
    });
    enqueue("b", "B", update, node(log, "b"));
    while (calls < 4) await wait(2);
    expect(queued()[0].phase).toBe("working");
    expect(log).toEqual(["start a"]);
    await wait(150);
    expect(log).toEqual(["start a", "start b"]);
  });
});

describe("the restart's start", () => {
  it("is stamped on the job when the Node first says it is restarting, and kept while it is down", async () => {
    let calls = 0;
    // Staging for two polls, then restarting, then unreachable for a few polls, then idle.
    const steps = ["updating", "updating", "rebooting", "down", "down", "down", "idle"];
    pump(snapWith([]));
    enqueue("a", "A", { kind: "update", target: "img", reboot: true }, {
      start: async () => {},
      status: async () => {
        const s = steps[Math.min(calls++, steps.length - 1)];
        if (s === "down") throw new Error("connection refused");
        if (s === "rebooting") return { state: UpdateStatus_State.REBOOTING, progress: 1, message: "" } as UpdateStatus;
        return s === "idle" ? idle : ({ state: UpdateStatus_State.UPDATING, progress: 0.4, message: "downloading" } as UpdateStatus);
      },
    });
    expect(queued()[0].restarted).toBeNull();
    while (calls < 2) await wait(2);
    expect(queued()[0].restarted).toBeNull();
    const before = Date.now();
    while (calls < 4) await wait(2);
    const stamp = queued()[0].restarted!;
    expect(stamp).toBeGreaterThanOrEqual(before - 50);
    expect(stamp).toBeLessThanOrEqual(Date.now());
    while (calls < 6) await wait(2);
    expect(queued()[0].restarted).toBe(stamp);
  });

  it("is stamped when the Node stops answering without saying so first", async () => {
    let calls = 0;
    pump(snapWith([]));
    enqueue("a", "A", { kind: "update", target: "img", reboot: true }, {
      start: async () => {},
      status: async () => {
        if (calls++ < 3) throw new Error("connection refused");
        return idle;
      },
    });
    while (calls < 1) await wait(2);
    await wait(2);
    expect(queued()[0].restarted).toEqual(expect.any(Number));
  });
});

/** A Node that restarts for its update: down for two polls, then idle. */
function restarting() {
  let calls = 0;
  return {
    start: async () => {},
    status: async () => {
      if (calls++ < 2) throw new Error("connection refused");
      return idle;
    },
  };
}

const run = { kind: "update" as const, target: "img", reboot: true };
const svc = (state: ServiceStatus_State) => ({ state });

/** A snapshot of Node a: its record's runs (ended, Services up; its own clock) and its Services as of servicesAt. */
function snapOf(runs: { ended: number; up?: number }[], services: ServiceStatus_State[] = [], servicesAt = 0): FleetSnapshot {
  const status = new Map([["a", { nodeId: "a", reachable: true, lastSeenUnixMs: BigInt(Date.now()), updateState: 0, problems: [], services: services.map(svc), servicesUnixMs: BigInt(servicesAt) }]]);
  const nodes = [{ nodeId: "a", updates: runs.map((r) => ({ endedUnixMs: BigInt(r.ended), servicesUpUnixMs: BigInt(r.up ?? 0) })) }];
  return { status, nodes } as unknown as FleetSnapshot;
}

describe("an update back from its restart (issue #86)", () => {
  beforeEach(() => {
    timing.servicesCap = 60_000;
  });

  async function backFromRestart() {
    pump(snapOf([{ ended: 100 }], [ServiceStatus_State.RUNNING], 50));
    const before = Date.now();
    enqueue("a", "A", run, restarting(), undefined, 100);
    while (queued()[0].phase !== "services") await wait(2);
    return before;
  }

  it("ends Restarting when the Node answers again, then waits for its Services", async () => {
    const before = await backFromRestart();
    const j = queued()[0];
    expect(j.back).toBeGreaterThanOrEqual(before);
    expect(j.back).toBeGreaterThanOrEqual(j.restarted!);
    // Only the run from before this one, and Services from before the restart: nothing to go by.
    pump(snapOf([{ ended: 100 }], [ServiceStatus_State.RUNNING], 50));
    expect(queued()[0]).toMatchObject({ phase: "services", services: null });
  });

  it("counts the Services running from a status newer than its run, and is done once each is running or failed", async () => {
    await backFromRestart();
    // The new run is in the record, but the Services status is older than it.
    pump(snapOf([{ ended: 100 }, { ended: 500 }], [ServiceStatus_State.RUNNING, ServiceStatus_State.RUNNING], 400));
    expect(queued()[0].services).toBeNull();
    pump(snapOf([{ ended: 100 }, { ended: 500 }], [ServiceStatus_State.RUNNING, ServiceStatus_State.STOPPED, ServiceStatus_State.STARTING], 600));
    expect(queued()[0]).toMatchObject({ phase: "services", services: { running: 1, total: 3 } });
    pump(snapOf([{ ended: 100 }, { ended: 500 }], [ServiceStatus_State.RUNNING, ServiceStatus_State.RUNNING, ServiceStatus_State.FAILED], 700));
    expect(queued()[0]).toMatchObject({ phase: "back", services: { running: 2, total: 3 } });
    await wait(20);
    expect(queued()).toEqual([]);
  });

  it("is done once its run in the Node's record says its Services were up", async () => {
    await backFromRestart();
    pump(snapOf([{ ended: 100 }, { ended: 500, up: 560 }]));
    expect(queued()[0].phase).toBe("back");
  });

  it("holds the queue while it waits, and gives up after the cap", async () => {
    timing.servicesCap = 40;
    await backFromRestart();
    const log: string[] = [];
    enqueue("b", "B", update, node(log, "b"));
    pump(snapOf([{ ended: 100 }]));
    expect(log).toEqual([]);
    await wait(60);
    expect(log).toEqual(["start b"]);
  });

  it("is not waited for by a Restart, or an update staged without one", async () => {
    pump(snapOf([{ ended: 100 }]));
    enqueue("a", "A", { kind: "reboot" }, restarting());
    while (queued()[0]?.phase !== "back") await wait(2);
    expect(queued()[0].back).toBeNull();
  });
});

describe("Starting services' fill", () => {
  const start = (name: string, settled: boolean) => ({ name, settled });

  it("is an equal share per Service without figures", () => {
    const list = Array.from({ length: 12 }, (_, i) => start(`s${i}`, i < 3));
    expect(servicesFill(list)).toBeCloseTo(3 / 12);
    expect(servicesFill([])).toBe(0);
  });

  it("weighs each Service by its typical time: ten quick ones fill less than two slow ones", () => {
    const serviceMs: Record<string, number> = { slow0: 60_000, slow1: 60_000 };
    for (let i = 0; i < 10; i++) serviceMs[`quick${i}`] = 3_000;
    const quick = Array.from({ length: 10 }, (_, i) => start(`quick${i}`, true));
    // 30 s of 150 s.
    expect(servicesFill([...quick, start("slow0", false), start("slow1", false)], serviceMs)).toBeCloseTo(0.2);
    expect(servicesFill([...quick, start("slow0", true), start("slow1", false)], serviceMs)).toBeCloseTo(0.6);
  });

  it("gives a Service without a figure the median of those with one", () => {
    const serviceMs = { a: 10_000, b: 20_000, c: 90_000 };
    // new weighs 20 s of 140 s.
    expect(servicesFill([start("a", false), start("b", false), start("c", false), start("new", true)], serviceMs)).toBeCloseTo(20 / 140);
  });
});
