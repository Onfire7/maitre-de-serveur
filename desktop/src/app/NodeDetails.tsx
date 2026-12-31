// A Node's details inside its card on the Nodes tab (decision 148): what it
// is, what it runs, its Maître Server image with update, roll back and the
// wait while it restarts, and its usage over time (210). Every call here
// goes straight to the Node (160).
import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Code, ConnectError, createClient } from "@connectrpc/connect";
import { invoke } from "@tauri-apps/api/core";
import { toast } from "sonner";
import { Copy, ScrollText, ArrowUpCircle, Undo2, Globe, Router, Network, RotateCw, ListOrdered } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { HoldButton } from "@/components/hold-button";
import { TimedBar } from "@/components/timed-bar";
import { AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from "@/components/ui/alert-dialog";
import { cn } from "@/lib/utils";
import { ago, formatUptime } from "@/lib/format";
import { NodeService, UpdateStatus_State, type ImageDeployment, type UpdateStatus } from "@/gen/maitre/v1/node_pb";
import type { Node } from "@/gen/maitre/v1/fleet_pb";
import { transportFor, type Target } from "@/transport";
import type { FleetSnapshot } from "@/fleet/useFleet";
import { useFleetServices } from "@/fleet/useFleet";
import { wayLine } from "@/fleet/reach";
import { busy, describe, enqueue, onQueue, queued, remove, type Job, type Maintenance } from "@/fleet/updateQueue";
import type { Found } from "@/state";
import { ServiceIcon, StatusWord } from "./status";
import { useRoute } from "./routes";
import { useNodeLogs } from "./LogsTab";
import { NodeUsage } from "./Usage";
import { servicesStopFor, updateTimesLine } from "./updateTimes";
import { EndsTerminals } from "@/terminal/warning";
import type { HeldTerminal } from "@/terminal/terminals";
import { UpdateProgress } from "./UpdateProgress";

export function NodeDetails({ node, target, snap, unreachable, askUpdate, onAsked }: { node: Node; target: Target | undefined; snap: FleetSnapshot; unreachable: boolean; askUpdate?: boolean; onAsked?: () => void }) {
  const { go } = useRoute();
  const client = useMemo(() => (target ? createClient(NodeService, transportFor(target)) : undefined), [target?.addr, target?.fingerprint]);
  // The core calls (ADR 0007) go straight to the Node whatever the anchor
  // thinks of it: if this Console can reach it, it can see and update it.
  const info = useQuery({ queryKey: ["node-info", node.nodeId, target?.addr], enabled: !!client, refetchInterval: 5000, retry: false, queryFn: async () => (await client!.getNodeInfo({})).node });
  const services = useFleetServices(snap).filter((s) => s.spec.nodeId === node.nodeId);
  const i = info.data;

  if (!target) return <p className="text-sm text-muted-foreground">This Node has no known address.</p>;

  return (
    <div className="grid gap-6 md:grid-cols-2">
      <section className="space-y-2">
        <h3 className="text-sm font-semibold">About</h3>
        <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
          <dt className="text-muted-foreground">Node ID</dt>
          <dd className="flex items-center gap-1 font-mono text-xs">
            {node.nodeId.slice(0, 16)}…
            <button className="rounded p-0.5 text-muted-foreground hover:text-foreground" title="Copy the full id" onClick={() => navigator.clipboard?.writeText(node.nodeId).then(() => toast("Node id copied"))}>
              <Copy className="size-3" />
            </button>
          </dd>
          <dt className="text-muted-foreground">Version</dt>
          <dd>{i ? `${i.version}${i.devMode ? " (dev mode)" : ""}` : unreachable || info.error ? "unreachable" : "…"}</dd>
          <dt className="text-muted-foreground">Up for</dt>
          <dd>{i ? formatUptime(Number(i.uptimeSeconds)) : "…"}</dd>
          {wayLine(snap, node.nodeId, Date.now()) && (
            <>
              <dt className="text-muted-foreground">Reached</dt>
              <dd>{wayLine(snap, node.nodeId, Date.now())}</dd>
            </>
          )}
          <dt className="text-muted-foreground">Addresses</dt>
          <dd className="font-mono text-xs">{node.addresses.join(", ")}</dd>
          {snap.status.get(node.nodeId)?.timeZone && (
            <>
              <dt className="text-muted-foreground">Time zone</dt>
              <dd>{snap.status.get(node.nodeId)!.timeZone}</dd>
            </>
          )}
          {i?.publicIp && (
            <>
              <dt className="flex items-center gap-1 text-muted-foreground">
                <Globe className="size-3.5" /> Internet
              </dt>
              <dd className="font-mono text-xs">{i.publicIp}</dd>
            </>
          )}
          {i?.portMapping && (
            <>
              <dt className="flex items-center gap-1 text-muted-foreground">
                <Router className="size-3.5" /> Router
              </dt>
              <dd>{i.portMapping.replace(/^router: /, "")}</dd>
            </>
          )}
          <dt className="flex items-center gap-1 text-muted-foreground">
            <Network className="size-3.5" /> Tailscale
          </dt>
          <dd>
            {!i ? "…" : !i.tailscale ? <span className="text-muted-foreground">not connected</span> : i.tailscale.state === "Running" ? <>connected as <span className="font-mono text-xs">{i.tailscale.dnsName.replace(/\.$/, "")}</span></> : i.tailscale.loginUrl ? <a className="underline" href={i.tailscale.loginUrl} target="_blank" rel="noreferrer">needs a login</a> : <span className="text-muted-foreground">{i.tailscale.state || "starting"}{i.tailscale.error && ` · ${i.tailscale.error}`}</span>}
          </dd>
        </dl>
        {i && i.peers.length > 0 && (
          <div className="pt-2">
            <h4 className="text-xs font-semibold text-muted-foreground">Syncs with</h4>
            <ul className="mt-1 space-y-0.5 text-sm">
              {i.peers.map((p) => (
                <li key={p.nodeId} className="flex items-center gap-2">
                  <span className={cn("size-2 rounded-full", p.online ? "bg-status-online" : "bg-status-stopped")} />
                  {p.name}
                  <span className="text-xs text-muted-foreground">
                    {p.online ? "in sync" : "offline"}
                    {p.queued > 0 && ` · ${p.queued} ${p.queued === 1 ? "change" : "changes"} waiting`}
                  </span>
                </li>
              ))}
            </ul>
          </div>
        )}
      </section>

      <section className="space-y-2">
        <h3 className="text-sm font-semibold">Runs</h3>
        {services.length === 0 ? (
          <p className="text-sm text-muted-foreground">Nothing yet. Pick a Service from the Catalog and choose this Node.</p>
        ) : (
          <ul className="space-y-1">
            {services.map((s) => (
              <li key={s.spec.name}>
                <button onClick={() => go({ name: "page", service: s.spec.name, page: "" })} className="flex w-full items-center gap-2 rounded-md px-1.5 py-1 text-left text-sm hover:bg-accent">
                  <ServiceIcon catalogId={s.spec.catalogId} word={s.word} size={24} />
                  <span className="flex-1 truncate">{s.spec.name}</span>
                  <StatusWord word={s.word} className="text-xs" />
                </button>
              </li>
            ))}
          </ul>
        )}
        <p className="text-xs text-muted-foreground">
          Its Drives are on the{" "}
          <button className="underline" onClick={() => go({ name: "fleet", tab: "storage" })}>
            Storage
          </button>{" "}
          tab.
        </p>
      </section>

      <section className="space-y-3 md:col-span-2">
        <h3 className="text-sm font-semibold">Usage</h3>
        <NodeUsage node={node} target={unreachable ? undefined : target} snap={snap} />
      </section>

      <div className="md:col-span-2">
        <ServerImage node={node} target={target} snap={snap} askUpdate={askUpdate} onAsked={onAsked} />
      </div>
    </div>
  );
}

/** The Console's update queue (decision 215), re-read whenever it changes. */
export function useUpdateQueue() {
  return useSyncExternalStore(onQueue, queued);
}

/**
 * A Node's Maître Server image: what it runs, has staged and can go back
 * to, with Logs, Update and Roll back, and the wait while it restarts. On
 * the Node's card and, for every Node, on the Updates tab (decision 197).
 * Update, Roll back and Restart now join the Console's queue (215).
 */
export function ServerImage({ node, target, snap, askUpdate, onAsked, title = "Maître Server" }: { node: Node; target: Target | undefined; snap: FleetSnapshot; askUpdate?: boolean; onAsked?: () => void; title?: React.ReactNode }) {
  const showLogs = useNodeLogs();
  const qc = useQueryClient();
  const client = useMemo(() => (target ? createClient(NodeService, transportFor(target)) : undefined), [target?.addr, target?.fingerprint]);
  const queue = useUpdateQueue();
  const job = queue.find((j) => j.nodeId === node.nodeId);
  const maint = job && job.phase !== "waiting" ? job : null;
  const info = useQuery({ queryKey: ["node-info", node.nodeId, target?.addr], enabled: !!client && !maint, refetchInterval: 5000, retry: false, queryFn: async () => (await client!.getNodeInfo({})).node });
  const upd = useQuery({ queryKey: ["update-status", node.nodeId, target?.addr], enabled: !!client && !maint, refetchInterval: 3000, retry: false, queryFn: async () => (await client!.getUpdateStatus({})).status });
  const i = info.data;
  const st = upd.data;
  const problems = snap.status.get(node.nodeId)?.problems ?? [];
  const [updateOpen, setUpdateOpen] = useState(false);
  const [rollbackOpen, setRollbackOpen] = useState(false);
  // The card's Update button: open the dialog once the Node's status is in.
  useEffect(() => {
    if (!askUpdate || !st) return;
    if (st.supported) setUpdateOpen(true);
    onAsked?.();
  }, [askUpdate, !!st]);

  // Fresh numbers once this Node's job is over.
  const jobId = job?.id;
  const hadJob = useRef(jobId);
  useEffect(() => {
    const had = hadJob.current;
    hadJob.current = jobId;
    if (had === undefined || jobId !== undefined) return;
    qc.invalidateQueries({ queryKey: ["node-info", node.nodeId] });
    qc.invalidateQueries({ queryKey: ["update-status", node.nodeId] });
    qc.invalidateQueries({ queryKey: ["fleet"] });
  }, [jobId]);

  function run(fn: () => Promise<unknown>, m: Maintenance) {
    if (!client) return;
    const wait = busy(snap);
    // The Node's typical times, kept on the job: it cannot be asked while it is down.
    const typical = {
      updateMs: Number(st?.typicalUpdateMs ?? 0n),
      downtimeMs: Number(st?.typicalDowntimeMs ?? 0n),
      servicesMs: Number(st?.typicalServicesMs ?? 0n),
      serviceMs: Object.fromEntries(Object.entries(st?.typicalServiceMs ?? {}).map(([k, v]) => [k, Number(v)])),
    };
    // Its last run so far, so the queue knows the next one in its record as this one's.
    const after = Number(st?.runs[st.runs.length - 1]?.endedUnixMs ?? 0n);
    enqueue(node.nodeId, node.name, m, { start: fn, status: async () => (await client.getUpdateStatus({})).status }, typical, after);
    if (wait) toast(`${node.name}: ${describe(m)} queued`, { description: "It starts once no Node is updating." });
  }

  if (maint) return <MaintenanceCard job={maint} />;

  // Decision 323: a debug image carries the debug console's remote surface
  // — diagnostics over the wire and command execution. The risk is not
  // that such an image exists but that one runs in production unnoticed,
  // so the whole box goes amber on both the Update and the Node screen,
  // which are this one component.
  const debugBuild = !!i?.debugBuild;

  return (
    <>
      <section className={debugBuild ? "space-y-2 rounded-md border border-status-attention/60 bg-status-attention/10 p-2" : "space-y-2"}>
        <div className="flex items-center gap-2">
          <h3 className="text-sm font-semibold">{title}</h3>
          {debugBuild && <Badge className="bg-status-attention text-black">Debug Console</Badge>}
          {st?.state === UpdateStatus_State.UPDATING && <Badge className="bg-status-starting text-white">updating {Math.round(st.progress * 100)}%</Badge>}
          {st?.state === UpdateStatus_State.FAILED && <Badge variant="destructive">last update failed</Badge>}
          <span className="flex-1" />
          <Button size="sm" variant="outline" onClick={() => showLogs(node.nodeId)}>
            <ScrollText /> Logs
          </Button>
          {st?.supported && (
            <>
              <Button size="sm" variant="outline" disabled={!!job || st.state === UpdateStatus_State.UPDATING} onClick={() => setUpdateOpen(true)}>
                <ArrowUpCircle /> Update…
              </Button>
              <Button size="sm" variant="outline" disabled={!!job || !st.rollback || st.state === UpdateStatus_State.UPDATING} onClick={() => setRollbackOpen(true)}>
                <Undo2 /> Roll back…
              </Button>
            </>
          )}
        </div>
        {job && <QueuedLine job={job} queue={queue} />}
        {problems.length > 0 && (
          <ul className="space-y-0.5 rounded-md bg-status-attention/10 px-2 py-1.5 text-xs">
            {problems.map((p) => (
              <li key={p}>
                {node.name} {p}
              </li>
            ))}
          </ul>
        )}
        {upd.error && ConnectError.from(upd.error).code === Code.Unimplemented && <p className="text-xs text-muted-foreground">This Node runs a Maître Server from before updates existed. Reinstall it from current media or over the network to manage its image here.</p>}
        {st && !st.supported && <p className="text-xs text-muted-foreground">Not an image-based Node (dev mode), so it cannot update itself.</p>}
        {st?.supported && (
          <div className="grid gap-2 sm:grid-cols-3">
            <Deployment label="Running" d={st.booted} version={i?.version} />
            {st.staged && <Deployment label="Staged for next restart" d={st.staged} accent />}
            {st.rollback && <Deployment label={st.rollbackQueued ? "Rollback, boots next" : "Previous"} d={st.rollback} />}
          </div>
        )}
        {st?.supported && <p className="text-xs text-muted-foreground">{updateTimesLine(st)}</p>}
        {st?.state === UpdateStatus_State.UPDATING && (
          <div className="space-y-1">
            <div className="h-1.5 overflow-hidden rounded bg-muted">
              <div className="h-full rounded bg-status-starting transition-[width]" style={{ width: `${Math.round(st.progress * 100)}%` }} />
            </div>
            <p className="text-xs text-muted-foreground">
              Updating to {st.target}: {st.message}
            </p>
          </div>
        )}
        {st?.state === UpdateStatus_State.FAILED && <p className="text-xs text-destructive">Update to {st.target} failed: {st.message}</p>}
        {st?.staged && st.state !== UpdateStatus_State.UPDATING && !job && <RestartStaged name={node.name} target={target} status={st} onRestart={() => client && run(() => client.reboot({}), { kind: "reboot" })} />}
        {st?.available && st.state !== UpdateStatus_State.UPDATING && <p className="text-xs text-muted-foreground">The registry has a newer build of {st.booted?.image || "this Node's image"}.</p>}
        {st?.rollout && <p className="text-xs text-muted-foreground">Automatic updates: {st.rollout}.</p>}
        {st?.lastRollback && <p className="text-xs text-status-attention">The last update was rolled back: {st.lastRollback}. The Node runs the image from before it.</p>}
        {debugBuild && (
          <p className="text-xs text-status-attention">
            This image was built with the debug console, so a paired Debug Console can read files and run commands on this Node over the network. Fine while something is being diagnosed; install a normal image when it is not.
          </p>
        )}
      </section>

      {client && st && <UpdateDialog open={updateOpen} onClose={() => setUpdateOpen(false)} status={st} target={target} queue={busy(snap)} onRun={async (image, reboot, insecure) => run(() => client.updateImage({ image, reboot, insecureRegistry: insecure }), { kind: "update", target: image, reboot })} />}
      <AlertDialog open={rollbackOpen} onOpenChange={setRollbackOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Roll {node.name} back?</AlertDialogTitle>
            <AlertDialogDescription>
              It restarts into {st?.rollback?.version ? `version ${st.rollback.version}` : "its previous image"}
              {st?.rollback?.timestamp && `, built ${new Date(st.rollback.timestamp).toLocaleDateString()}`}. Its Services stop for {servicesStopFor(st)}.
            </AlertDialogDescription>
          </AlertDialogHeader>
          {rollbackOpen && <EndsTerminals target={target} downtime={servicesStopFor(st)} />}
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <HoldButton
              onConfirm={() => {
                setRollbackOpen(false);
                if (client) run(() => client.rollback({ reboot: true }), { kind: "rollback", reboot: true });
              }}
            >
              {busy(snap) ? "Hold to queue the roll back" : "Hold to roll back and restart"}
            </HoldButton>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  );
}

/**
 * "Restart now" for a staged update. It restarts the Node, so it asks
 * first, as the Node's Restart does (#9, #22): how long its Services stop
 * and the Terminals the restart ends; holding the button goes ahead.
 */
export function RestartStaged({ name, target, status, onRestart, list }: { name: string; target: Target | undefined; status: Pick<UpdateStatus, "typicalDowntimeMs">; onRestart: () => void; list?: (t: Target, service: string) => Promise<HeldTerminal[]> }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <p className="flex items-center gap-2 text-xs text-muted-foreground">
        An update is staged. Restart the Node to run it.
        <Button size="sm" variant="outline" className="h-7" onClick={() => setOpen(true)}>
          <RotateCw /> Restart now
        </Button>
      </p>
      <AlertDialog open={open} onOpenChange={setOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Restart {name}?</AlertDialogTitle>
            <AlertDialogDescription>It restarts into the staged update. Its Services stop for {servicesStopFor(status)} while it comes back.</AlertDialogDescription>
          </AlertDialogHeader>
          {open && <EndsTerminals target={target} downtime={servicesStopFor(status)} list={list} />}
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <HoldButton
              onConfirm={() => {
                setOpen(false);
                onRestart();
              }}
            >
              Hold to restart
            </HoldButton>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  );
}

function Deployment({ label, d, version, accent }: { label: string; d?: ImageDeployment; version?: string; accent?: boolean }) {
  if (!d) return null;
  const v = version || d.version;
  return (
    <div className={cn("rounded-lg border p-2.5 text-xs", accent && "border-status-starting/60 bg-status-starting/10")}>
      <div className="text-muted-foreground">{label}</div>
      <div className="font-medium">{v ? `version ${v}` : "unknown version"}</div>
      <div className="truncate font-mono text-[11px] text-muted-foreground" title={`${d.image}\n${d.digest}`}>
        {d.image}
      </div>
      {d.timestamp && <div className="text-muted-foreground">built {new Date(d.timestamp).toLocaleString()}</div>}
    </div>
  );
}

interface DepotImage {
  ref: string;
  host: string;
  tag: string;
  version: string;
  created: string;
  digest: string;
}

/** A build's time as the dialog names it, e.g. "Fri, Dec 5, 2:31 PM" (the year only when not this one). */
function buildTime(created: string, now = new Date()) {
  const t = new Date(created);
  return t.toLocaleString(undefined, { weekday: "short", month: "short", day: "numeric", year: t.getFullYear() === now.getFullYear() ? undefined : "numeric", hour: "numeric", minute: "2-digit" });
}

/** Decisions 82, 91, 96: pick an image (Depots on the LAN offer theirs), restart now or later. */
function UpdateDialog({ open, onClose, status, target, queue, onRun }: { open: boolean; onClose: () => void; status: UpdateStatus; target: Target | undefined; queue: boolean; onRun: (image: string, reboot: boolean, insecure: boolean) => Promise<void> }) {
  const [image, setImage] = useState(status.booted?.image ?? "");
  const [reboot, setReboot] = useState(true);
  const [busy, setBusy] = useState(false);
  const depot = useQuery({
    queryKey: ["depot-images"],
    enabled: open,
    refetchInterval: 10_000,
    queryFn: async () => {
      const out: DepotImage[] = [];
      const found = (await invoke<Found[]>("discover").catch(() => [] as Found[])).filter((f) => f.kind === "depot");
      for (const d of found) {
        const addr = d.addresses[0];
        if (!addr) continue;
        try {
          const j = (await (await fetch(`http://${addr}/api/images`, { signal: AbortSignal.timeout(3000) })).json()) as { registry: string; images: Record<string, { tag: string; digest?: string; version?: string; created?: string }[]> };
          for (const [name, tags] of Object.entries(j.images)) for (const tg of tags) out.push({ ref: `${j.registry}/${name}:${tg.tag}`, host: d.name, tag: tg.tag, version: tg.version ?? "", created: tg.created ?? "", digest: tg.digest ?? "" });
        } catch {
          /* not answering */
        }
      }
      return out;
    },
  });
  // What the Node itself reaches (newest first) comes first: a Console away
  // from home sees no Depot of its own, and the Node's list is the one its
  // pull will use. The Console's own scan fills in for an older Node.
  // Builds are named by when they were built, newest first; one with no
  // build time goes last, under its tag.
  const offered = useMemo(() => {
    const out: DepotImage[] = (status.depotImages ?? []).map((d) => ({ ref: d.ref, host: d.depot, tag: d.tag, version: d.version, created: d.created, digest: d.digest }));
    for (const d of depot.data ?? []) if (!out.some((o) => o.ref === d.ref)) out.push(d);
    const when = (d: DepotImage) => (d.created ? Date.parse(d.created) || 0 : 0);
    return out.sort((a, b) => when(b) - when(a));
  }, [status.depotImages, depot.data]);
  const host = image.split("/")[0] ?? "";
  const insecure = /\.local(:\d+)?$/.test(host) || /^\d+\.\d+\.\d+\.\d+(:\d+)?$/.test(host) || /^localhost(:\d+)?$/.test(host);
  useEffect(() => {
    if (open) setImage(status.booted?.image ?? "");
  }, [open]);
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Update Maître Server</DialogTitle>
          <DialogDescription>The Node downloads the image and stages it; restarting switches to it. The image it runs now stays one click away.</DialogDescription>
        </DialogHeader>
        <div className="space-y-4">
          <div className="space-y-1.5">
            <Label htmlFor="upd-image">Image</Label>
            <Input id="upd-image" value={image} onChange={(e) => setImage(e.target.value)} placeholder="registry/maitre-server:tag" className="font-mono text-xs" />
            {status.available && image === status.booted?.image && <p className="text-xs text-muted-foreground">The registry has a newer build of this image.</p>}
            {insecure && <p className="text-xs text-muted-foreground">A registry on the LAN: the Node will allow plain HTTP for it.</p>}
          </div>
          {offered.length > 0 && (
            <div className="space-y-1.5">
              <Label>Builds on your Depot</Label>
              <div className="max-h-56 space-y-1 overflow-y-auto">
                {offered.map((d) => {
                  const running = !!d.digest && d.digest === status.booted?.digest;
                  return (
                    <button key={d.ref} type="button" onClick={() => setImage(d.ref)} className={cn("flex w-full items-center justify-between gap-3 rounded-md border px-2.5 py-1.5 text-left text-sm", image === d.ref ? "border-primary bg-primary/10" : "hover:bg-accent")} title={`${d.ref} on ${d.host}${d.version ? `\nversion ${d.version}` : ""}`}>
                      <span>{d.created ? `Built ${buildTime(d.created)}` : `${d.tag} (build time unknown)`}</span>
                      <span className="shrink-0 text-xs text-muted-foreground">{running ? "running now" : d.created ? ago(Date.parse(d.created)) : ""}</span>
                    </button>
                  );
                })}
              </div>
            </div>
          )}
          <label className="flex items-center justify-between gap-3 text-sm">
            <span>
              Restart as soon as it is staged
              <span className="block text-xs text-muted-foreground">Off: it waits for the next restart.</span>
            </span>
            <Switch checked={reboot} onCheckedChange={setReboot} />
          </label>
          <p className="text-xs text-muted-foreground">{updateTimesLine(status, reboot)}</p>
          {open && reboot && <EndsTerminals target={target} downtime={servicesStopFor(status)} />}
          {queue && <p className="text-xs text-muted-foreground">Another Node is updating. This one joins the queue and starts once none is.</p>}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Cancel
          </Button>
          <Button
            disabled={busy || !image.trim()}
            onClick={async () => {
              setBusy(true);
              await onRun(image.trim(), reboot, insecure);
              setBusy(false);
              onClose();
            }}
          >
            {queue ? "Queue update" : "Update"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** Where this Node's job stands in the Console's queue, with Cancel. */
function QueuedLine({ job, queue }: { job: Job; queue: Job[] }) {
  if (job.phase !== "waiting") return null;
  const ahead = queue.filter((j) => j.id < job.id);
  const running = queue.find((j) => j.phase === "working" || j.phase === "down" || j.phase === "services");
  const failed = queue.find((j) => j.phase === "failed");
  return (
    <p className="flex flex-wrap items-center gap-2 rounded-md bg-muted px-2 py-1.5 text-xs">
      <ListOrdered className="size-3.5 text-muted-foreground" />
      <span className="flex-1">
        Queued: {describe(job.m)}
        {ahead.length > 0 && `, ${ahead.length} ahead`}.{" "}
        <span className="text-muted-foreground">{failed ? `Waits until ${failed.name}'s failed ${describe(failed.m).split(" ")[0]} is dismissed.` : running ? `Starts once ${running.name} is done.` : "Starts once no Node is updating."}</span>
      </span>
      <Button size="sm" variant="outline" className="h-6 px-2 text-xs" onClick={() => remove(job.id)}>
        Cancel
      </Button>
    </p>
  );
}

/**
 * Replaces the details while this Node's update, rollback or restart runs:
 * the Console's queue (215) does the polling and hands back once the Node
 * answers again; a failure stays until dismissed, holding the queue.
 */
function MaintenanceCard({ job }: { job: Job }) {
  const { name, m, phase } = job;
  const waiting = useUpdateQueue().filter((j) => j.phase === "waiting").length;
  const what = m.kind === "update" ? `Updating ${name} to ${m.target}` : m.kind === "rollback" ? `Rolling ${name} back` : `Restarting ${name}`;
  // A Restart, or a Roll back that restarts, is one timed section from the
  // moment it is asked: against the Node's typical downtime. An update is
  // the three-section bar.
  const restarts = m.kind === "reboot" || (m.kind === "rollback" && m.reboot);
  return (
    <div className="space-y-3">
      <h3 className="text-sm font-semibold">{what}</h3>
      {restarts && (phase === "working" || phase === "down") && (
        <>
          <TimedBar since={job.started} sections={[{ label: "Restarting", typicalMs: job.typical.downtimeMs, since: job.started }]} />
          <p className="text-sm text-muted-foreground">{phase === "down" ? "The Node is restarting. Its monitor shows the Maître banner when it is back." : "Asking the Node to restart."}</p>
        </>
      )}
      {m.kind === "update" && (phase === "working" || phase === "down" || phase === "services") && <UpdateProgress job={job} />}
      {m.kind === "rollback" && !m.reboot && phase === "working" && (
        <>
          <div className="h-1.5 overflow-hidden rounded bg-muted">
            <div className="h-full rounded bg-status-starting transition-[width]" style={{ width: `${Math.round(job.progress * 100)}%` }} />
          </div>
          <p className="text-sm text-muted-foreground">{job.message || "starting"}</p>
        </>
      )}
      {m.kind === "rollback" && !m.reboot && phase === "down" && (
        <>
          <TimedBar since={job.started} sections={[{ label: "Restarting", typicalMs: 0, since: null }]} />
          <p className="text-sm">The Node is restarting. Its monitor shows the Maître banner when it is back.</p>
        </>
      )}
      {phase === "back" && <p className="text-sm">{name} is back.</p>}
      {phase === "failed" && (
        <>
          <p className="text-sm text-destructive">It failed: {job.message}</p>
          {waiting > 0 && <p className="text-xs text-muted-foreground">The {waiting === 1 ? "queued update waits" : `${waiting} queued updates wait`} until you dismiss this.</p>}
          <Button size="sm" variant="outline" onClick={() => remove(job.id)}>
            Back to the Node
          </Button>
        </>
      )}
      {phase !== "failed" && waiting > 0 && <p className="text-xs text-muted-foreground">{waiting} more queued after this.</p>}
    </div>
  );
}
