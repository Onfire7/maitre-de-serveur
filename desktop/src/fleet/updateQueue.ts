// The Console's queue of Maître Server updates (decision 215): Update, Roll
// back and Restart now each take a Node down, so they run one at a time.
// The next starts once no Node is updating, ours or an automatic rollout,
// and a failure holds the rest until it is dismissed. The queue lives here,
// not in a card, so it carries on whichever tab is open.
import { UpdateStatus_State, type UpdateStatus } from "@/gen/maitre/v1/node_pb";
import { ServiceStatus_State, type ServiceStatus } from "@/gen/maitre/v1/service_pb";
import type { FleetSnapshot } from "./useFleet";
import { nodeWord } from "./useFleet";

export type Maintenance = { kind: "update"; target: string; reboot: boolean } | { kind: "rollback"; reboot: boolean } | { kind: "reboot" };

/**
 * waiting in the queue, working (downloading, staging), down (restarting),
 * services (an update back from its restart, its Services starting), back,
 * failed.
 */
export type Phase = "waiting" | "working" | "down" | "services" | "back" | "failed";

export interface Job {
  id: number;
  nodeId: string;
  name: string;
  m: Maintenance;
  phase: Phase;
  progress: number;
  message: string;
  started: number;
  /** When the Node began restarting (ms), null until then: the first time it said so or stopped answering. */
  restarted: number | null;
  /** When the Console reached the Node again after its restart (ms), null until then: Restarting ends there. */
  back: number | null;
  /** Its Services after the restart, from a Fleet snapshot newer than its return; null until one is. */
  services: { running: number; total: number; list: ServiceStart[] } | null;
  /** When the Node's last update run before this one ended, on its own clock (ms, 0 for none): its record's newer run is this one. */
  after: number;
  /** The Node's typical update, downtime and Services start (ms, 0 without a figure), from before it went down. */
  typical: Typical;
}

/** How long the Node's updates usually take, how long it is down, and how long its Services then take to start, in ms; 0 is no figure. */
export interface Typical {
  updateMs: number;
  downtimeMs: number;
  servicesMs: number;
  /** Each Service's own time to run once the Node is back, by name; only those with a figure. */
  serviceMs?: Record<string, number>;
}

/** One of the Node's Services coming back: settled once running or failed. */
export interface ServiceStart {
  name: string;
  settled: boolean;
}

/**
 * How much of Starting services is filled: each Service has a share,
 * unmarked, that fills once it has settled. Shares are equal without
 * figures. With them, each is its Service's typical time, so a slow one
 * fills more of the section than a quick one. A Service without a figure
 * among ones with figures (new since) gets their median. 0 with none.
 */
export function servicesFill(list: ServiceStart[], serviceMs: Record<string, number> = {}) {
  if (list.length === 0) return 0;
  const known = list.map((s) => serviceMs[s.name]).filter((ms): ms is number => ms > 0);
  const fallback = known.length ? median(known) : 1;
  const weight = (s: ServiceStart) => (serviceMs[s.name] > 0 ? serviceMs[s.name] : fallback);
  const total = list.reduce((n, s) => n + weight(s), 0);
  return list.reduce((n, s) => n + (s.settled ? weight(s) : 0), 0) / total;
}

function median(xs: number[]) {
  const s = [...xs].sort((a, b) => a - b);
  const m = s.length >> 1;
  return s.length % 2 ? s[m] : (s[m - 1] + s[m]) / 2;
}

const noFigures: Typical = { updateMs: 0, downtimeMs: 0, servicesMs: 0 };

interface Calls {
  /** Asks the Node to update, roll back or restart. */
  start: () => Promise<unknown>;
  /** The Node's update status; throws while it is down. */
  status: () => Promise<UpdateStatus | undefined>;
}

let jobs: Job[] = [];
const calls = new Map<number, Calls>();
const listeners = new Set<() => void>();
let nextId = 1;
let lastSnap: FleetSnapshot | undefined;
/** How often a running job asks its Node; tests make it short. */
export const timing = { tick: 1500, settle: 1500, servicesCap: 15 * 60_000 };

function set(next: Job[]) {
  // A new array each time: cards read it with useSyncExternalStore.
  jobs = next;
  listeners.forEach((f) => f());
}

function patch(id: number, p: Partial<Job>) {
  set(jobs.map((j) => (j.id === id ? { ...j, ...p } : j)));
}

export function queued(): Job[] {
  return jobs;
}

export function onQueue(f: () => void) {
  listeners.add(f);
  return () => void listeners.delete(f);
}

export function describe(m: Maintenance) {
  return m.kind === "update" ? `update to ${m.target}` : m.kind === "rollback" ? "roll back" : "restart";
}

/**
 * Adds a job for a Node at the back of the queue; it starts at once when
 * nothing is updating. after is when the Node's last update run ended, as
 * its status said before this one (Job.after).
 */
export function enqueue(nodeId: string, name: string, m: Maintenance, c: Calls, typical: Typical = noFigures, after = 0) {
  if (jobs.some((j) => j.nodeId === nodeId && j.phase !== "failed")) return;
  const id = nextId++;
  calls.set(id, c);
  set([...jobs, { id, nodeId, name, m, phase: "waiting", progress: 0, message: "", started: 0, restarted: null, back: null, services: null, after, typical }]);
  pump(lastSnap);
}

/** Takes a job off: a waiting one is cancelled, a failed one dismissed. */
export function remove(id: number) {
  const j = jobs.find((x) => x.id === id);
  if (!j || j.phase === "working" || j.phase === "down" || j.phase === "services") return;
  calls.delete(id);
  set(jobs.filter((x) => x.id !== id));
  pump(lastSnap);
}

/** Whether a Node is busy updating: one of ours running or failed, or one the Fleet reports. */
export function busy(snap: FleetSnapshot | undefined, now = Date.now()) {
  if (jobs.some((j) => j.phase !== "waiting")) return true;
  if (!snap) return false;
  for (const st of snap.status.values()) if (nodeWord(st, now) === "Updating") return true;
  return false;
}

/** Starts the next waiting job when no Node is updating. Called on every Fleet snapshot. */
export function pump(snap: FleetSnapshot | undefined) {
  lastSnap = snap;
  for (const j of jobs) if (j.phase === "services") servicesFrom(j, snap);
  if (busy(snap)) return;
  const next = jobs.find((j) => j.phase === "waiting");
  if (next) run(next);
}

async function run(j: Job) {
  const c = calls.get(j.id);
  if (!c) return;
  patch(j.id, { phase: "working", started: Date.now(), message: "starting" });
  try {
    await c.start();
  } catch (e) {
    patch(j.id, { phase: "failed", message: String((e as Error).message ?? e) });
    return;
  }
  watch(j.id, j.m, c);
}

/** The job is over: shown as back for a moment, then off the queue. */
function finish(id: number) {
  const j = jobs.find((x) => x.id === id);
  if (!j || j.phase === "back") return;
  patch(id, { phase: "back" });
  setTimeout(() => {
    calls.delete(id);
    set(jobs.filter((x) => x.id !== id));
    pump(lastSnap);
  }, timing.settle);
}

/** Running or failed: done starting, as the Node counts it (update.Settled). */
const settled = (s: ServiceStatus) => s.state === ServiceStatus_State.RUNNING || s.state === ServiceStatus_State.FAILED;

/**
 * Issue #86: an update back from its restart waits for its Node's Services
 * in the Fleet snapshot. Its run in the Node's record is the one that ended
 * after `after`; the job is over once that run says its Services were up,
 * or once a status of the Node's Services newer than the run's end (the
 * Node's own clock both) has them all running or failed. Older statuses,
 * from before the restart, count for nothing.
 */
function servicesFrom(j: Job, snap: FleetSnapshot | undefined) {
  const runs = snap?.nodes.find((n) => n.nodeId === j.nodeId)?.updates ?? [];
  const run = runs[runs.length - 1];
  if (!run || Number(run.endedUnixMs) <= j.after) return;
  if (run.servicesUpUnixMs) return finish(j.id);
  const st = snap?.status.get(j.nodeId);
  if (!st || Number(st.servicesUnixMs) < Number(run.endedUnixMs)) return;
  const list = st.services.map((s) => ({ name: s.spec?.name ?? "", settled: settled(s) }));
  const services = { running: st.services.filter((s) => s.state === ServiceStatus_State.RUNNING).length, total: st.services.length, list };
  const key = (x: Job["services"]) => x && `${x.running}/${x.total}/${x.list.map((s) => `${s.name}:${s.settled}`).join(",")}`;
  if (key(j.services) !== key(services)) patch(j.id, { services });
  if (st.services.every(settled)) finish(j.id);
}

// Polls the Node, treats connection failures as "restarting", and finishes
// once the Node answers again (or the update failed without a restart). An
// update that restarted then waits for its Services (servicesFrom), for at
// most timing.servicesCap, as long as the Node itself waits.
function watch(id: number, m: Maintenance, c: Calls) {
  const expectReboot = m.kind === "reboot" || m.reboot;
  let wentDown = false;
  // The restart begins the first time the Node says so or stops answering.
  const down = () => patch(id, jobs.find((x) => x.id === id)?.restarted == null ? { phase: "down", restarted: Date.now() } : { phase: "down" });
  const done = () => {
    if (m.kind !== "update" || !wentDown) return finish(id);
    patch(id, { phase: "services", back: Date.now() });
    setTimeout(() => finish(id), timing.servicesCap);
    const j = jobs.find((x) => x.id === id);
    if (j) servicesFrom(j, lastSnap);
  };
  const tick = async () => {
    if (!jobs.some((x) => x.id === id)) return;
    try {
      const st = await c.status();
      if (st) {
        // Done once it is idle: back from its restart, or staged without one.
        // A Node back from a restart may still be busy, e.g. downloading.
        if (st.state === UpdateStatus_State.FAILED) return patch(id, { phase: "failed", message: st.message });
        if (st.state === UpdateStatus_State.REBOOTING) down();
        else if (st.state !== UpdateStatus_State.UPDATING && (wentDown || !expectReboot)) return done();
        else patch(id, { phase: "working", progress: st.progress, message: st.message || "starting" });
      }
    } catch {
      wentDown = true;
      down();
    }
    setTimeout(tick, timing.tick);
  };
  tick();
}

/** For tests: empties the queue. */
export function resetQueue() {
  calls.clear();
  lastSnap = undefined;
  set([]);
}
