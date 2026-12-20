// The Remote tab (Milestone 5, decision 148): the Fleet on Tailscale. One
// OAuth client for the whole Fleet; every Node joins the tailnet by itself.
// And the Fleet's own domain (218).
import { useState } from "react";
import { openUrl } from "@tauri-apps/plugin-opener";
import { useQueries, useQueryClient } from "@tanstack/react-query";
import { createClient } from "@connectrpc/connect";
import { create, fromBinary, toBinary } from "@bufbuild/protobuf";
import { toast } from "sonner";
import { Network, Globe, ExternalLink, KeyRound } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { cn } from "@/lib/utils";
import { NodeService } from "@/gen/maitre/v1/node_pb";
import { TailscaleConfigSchema } from "@/gen/maitre/v1/tailscale_pb";
import { transportFor } from "@/transport";
import type { FleetSnapshot } from "@/fleet/useFleet";
import { useFleetServices } from "@/fleet/useFleet";
import type { ServicePage } from "@/gen/maitre/v1/service_pb";
import { pageLabel, pagesOf } from "@/fleet/pages";
import { targetFor } from "@/fleet/actions";
import { currentRecord, putSigned } from "@/fleet/sign";
import type { ConsoleState } from "@/state";
import { ServiceIcon, StatusWord } from "./status";
import { useRoute } from "./routes";
import { DomainSection } from "./DomainSection";

// Tailscale's pages for each step (decisions 196, 197).
const SIGN_UP = "https://login.tailscale.com/start";
const DOWNLOAD = "https://tailscale.com/download";
const ACCESS_CONTROLS = "https://console.tailscale.com/admin/acls";
const TRUST_CREDENTIALS = "https://console.tailscale.com/admin/settings/trust-credentials";

/** The system browser in the app (a plain link does nothing there); a new tab in the demo. */
function browse(url: string) {
  openUrl(url).catch(() => window.open(url, "_blank"));
}

export function RemoteTab({ snap, state }: { snap: FleetSnapshot | undefined; state: ConsoleState }) {
  const { go } = useRoute();
  const [connect, setConnect] = useState(false);
  const rec = snap?.records.find((r) => r.kind === "tailscale" && !r.deleted);
  const config = rec ? fromBinary(TailscaleConfigSchema, rec.body) : undefined;
  const nodes = snap?.nodes ?? [];
  const infos = useQueries({
    queries: nodes.map((n) => {
      const t = targetFor(snap, state.nodes, n.nodeId);
      return { queryKey: ["node-info", n.nodeId, t?.addr], enabled: !!t && !!config, refetchInterval: 5000, retry: false, queryFn: async () => (await createClient(NodeService, transportFor(t!)).getNodeInfo({})).node };
    }),
  });
  // A Service reachable from outside, and each Page with a level of its
  // own that is (decision 336): a row apiece.
  const remote = useFleetServices(snap).flatMap((s) => {
    const away = (x: { exposure: string }) => !!x.exposure && x.exposure !== "private";
    const own = pagesOf(s.spec).filter(away);
    return [
      ...(away(s.spec) ? [{ s, page: undefined as ServicePage | undefined, at: s.spec, url: s.status?.remoteUrl }] : []),
      ...own.map((page) => ({ s, page: page as ServicePage | undefined, at: page, url: s.status?.pages.find((x) => x.name === page.name)?.remoteUrl })),
    ];
  });
  const words: Record<string, string> = { remote: "for you, anywhere", public: "public, Tailscale address", direct: "public, own address" };
  return (
    <div className="max-w-2xl space-y-8">
      <section className="space-y-3">
        <div className="flex items-start justify-between gap-4">
          <div>
            <h2 className="text-base font-semibold">Reach the Fleet from anywhere</h2>
            <p className="text-sm text-muted-foreground">Each Node joins your Tailscale network, so this app and Remote Services work away from home.</p>
          </div>
          <Button size="sm" variant={config ? "outline" : "default"} onClick={() => setConnect(true)}>
            <KeyRound /> {config ? "Replace the credentials…" : "Connect to Tailscale…"}
          </Button>
        </div>
        {config ? (
          <div className="rounded-xl border bg-card">
            <div className="flex items-center gap-2 border-b px-4 py-2.5 text-sm">
              <Network className="size-4 text-muted-foreground" />
              <span className="font-medium">Connected</span>
              <span className="text-xs text-muted-foreground">
                {config.tag} · client {config.oauthClientId.slice(0, 12)}… · since {new Date(Number(config.addedUnixMs)).toLocaleDateString()}
              </span>
            </div>
            <ul className="divide-y">
              {nodes.map((n, i) => {
                const ts = infos[i]?.data?.tailscale;
                const err = infos[i]?.error;
                return (
                  <li key={n.nodeId} className="flex items-center gap-3 px-4 py-2.5 text-sm">
                    <span className={cn("size-2 shrink-0 rounded-full", ts?.state === "Running" ? "bg-status-online" : err ? "bg-status-stopped" : "bg-status-starting")} />
                    <span className="w-28 shrink-0 font-medium">{n.name}</span>
                    <span className="min-w-0 flex-1 truncate text-muted-foreground">
                      {err ? "unreachable" : !infos[i]?.data ? "…" : !ts ? "joining…" : ts.state === "Running" ? <span className="font-mono text-xs text-foreground">{ts.dnsName.replace(/\.$/, "")}</span> : ts.loginUrl ? "needs a login" : `${ts.state || "starting"}${ts.error ? ` · ${ts.error}` : ""}`}
                    </span>
                    {ts?.loginUrl && (
                      <Button size="sm" variant="outline" onClick={() => browse(ts.loginUrl)}>
                        <ExternalLink /> Log in
                      </Button>
                    )}
                    {ts?.addresses[0] && <span className="font-mono text-xs text-muted-foreground">{ts.addresses[0]}</span>}
                  </li>
                );
              })}
            </ul>
          </div>
        ) : (
          <p className="rounded-xl border border-dashed p-4 text-sm text-muted-foreground">Not connected. Services are reachable at home only until the Fleet is on a Tailscale network.</p>
        )}
      </section>

      <DomainSection snap={snap} />

      <section className="space-y-3">
        <h2 className="text-base font-semibold">Services reachable away from home</h2>
        {remote.length === 0 ? (
          <p className="text-sm text-muted-foreground">None yet. A Service's menu has Access…, where you choose who can reach it from outside.</p>
        ) : (
          <ul className="divide-y rounded-xl border bg-card">
            {remote.map(({ s, page, at, url }) => (
              <li key={`${s.spec.name}/${page?.name ?? ""}`} className="flex items-center gap-3 px-4 py-2.5 text-sm">
                <ServiceIcon catalogId={s.spec.catalogId} word={s.word} size={24} />
                <button className="font-medium hover:underline" onClick={() => go({ name: "page", service: s.spec.name, page: page?.name ?? "" })}>
                  {s.spec.name}
                  {page && <span className="font-normal text-muted-foreground">, page {pageLabel(page)}</span>}
                </button>
                <Badge variant="outline">
                  <Globe className="size-3" /> {words[at.exposure] ?? at.exposure}
                </Badge>
                <span className="min-w-0 flex-1 truncate font-mono text-xs text-muted-foreground">{at.exposure === "direct" ? `https://${at.publicHost}${at.morePublicHosts?.length ? ` and ${at.morePublicHosts.length} more` : ""}` : url || ""}</span>
                <StatusWord word={s.word} className="text-xs" />
              </li>
            ))}
          </ul>
        )}
      </section>

      <ConnectDialog open={connect} onClose={() => setConnect(false)} snap={snap} tag={config?.tag} />
    </div>
  );
}

function ConnectDialog({ open, onClose, snap, tag: current }: { open: boolean; onClose: () => void; snap: FleetSnapshot | undefined; tag?: string }) {
  const qc = useQueryClient();
  const [id, setId] = useState("");
  const [secret, setSecret] = useState("");
  const [tag, setTag] = useState(current ?? "tag:maitre");
  const [busy, setBusy] = useState(false);
  async function save() {
    if (!snap) return toast.error("no Node of the Fleet can be reached");
    setBusy(true);
    try {
      const body = toBinary(TailscaleConfigSchema, create(TailscaleConfigSchema, { oauthClientId: id.trim(), oauthClientSecret: secret.trim(), tag: tag.trim(), addedUnixMs: BigInt(Date.now()) }));
      await putSigned({ addr: snap.anchor.addr, fingerprint: snap.anchor.nodeId }, { kind: "tailscale", id: "fleet", body }, currentRecord(snap.records, "tailscale", "fleet"));
      toast.success("Saved. Each Node joins within a minute.");
      qc.invalidateQueries({ queryKey: ["fleet"] });
      setId("");
      setSecret("");
      onClose();
    } catch (e) {
      toast.error(String((e as Error).message ?? e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Connect the Fleet to Tailscale</DialogTitle>
          <DialogDescription>One OAuth client for the whole Fleet. Every Node makes its own key from it and joins by itself.</DialogDescription>
        </DialogHeader>
        <ol className="list-decimal space-y-3 pl-5 text-sm text-muted-foreground">
          <li>
            Make a Tailscale account, or sign in to the one you have. The free Personal plan covers a home Fleet.
            <Button type="button" size="sm" variant="outline" className="mt-1.5 flex" onClick={() => browse(SIGN_UP)}>
              <ExternalLink /> Sign up for Tailscale
            </Button>
          </li>
          <li>
            Install Tailscale on this computer, and on your phone or laptop, signed in to that account: that is how they reach the Fleet away from home. The Nodes need nothing installed; they join by themselves.
            <Button type="button" size="sm" variant="outline" className="mt-1.5 flex" onClick={() => browse(DOWNLOAD)}>
              <ExternalLink /> Download Tailscale
            </Button>
          </li>
          <li>
            Make the tag the Nodes join with. In Tailscale's <b className="text-foreground">Access controls</b>, choose the visual editor's <b className="text-foreground">Tags</b> tab, then <b className="text-foreground">Add a tag</b>: name it <code className="rounded bg-muted px-1 text-xs text-foreground">{(tag || "tag:maitre").replace(/^tag:/, "")}</code> and leave the owners as they are.
            <Button type="button" size="sm" variant="outline" className="mt-1.5 flex" onClick={() => browse(ACCESS_CONTROLS)}>
              <ExternalLink /> Open Access controls
            </Button>
          </li>
          <li>
            Make the credential the Nodes use. In <b className="text-foreground">Trust credentials</b>, choose <b className="text-foreground">Credential</b>, then <b className="text-foreground">OAuth</b>; set <b className="text-foreground">Auth Keys</b> to Write, pick that tag, and generate it. Copy the client ID and secret here before closing that page; the secret is shown only once.
            <Button type="button" size="sm" variant="outline" className="mt-1.5 flex" onClick={() => browse(TRUST_CREDENTIALS)}>
              <ExternalLink /> Open Trust credentials
            </Button>
          </li>
        </ol>
        <p className="text-xs text-muted-foreground">
          Prefer the text file? The tag is <code className="rounded bg-muted px-1">{`"tagOwners": { "${tag || "tag:maitre"}": ["autogroup:admin"] }`}</code> in the policy file.
        </p>
        <div className="space-y-3">
          <div className="space-y-1.5">
            <Label htmlFor="ts-tag">Tag</Label>
            <Input id="ts-tag" value={tag} onChange={(e) => setTag(e.target.value)} />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="ts-id">Client ID</Label>
            <Input id="ts-id" value={id} onChange={(e) => setId(e.target.value)} className="font-mono text-xs" />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="ts-secret">Client secret</Label>
            <Input id="ts-secret" type="password" value={secret} onChange={(e) => setSecret(e.target.value)} className="font-mono text-xs" />
            <p className="text-xs text-muted-foreground">Stored in the Fleet, never shown again.</p>
          </div>
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Cancel
          </Button>
          <Button disabled={busy || !id.trim() || !secret.trim() || !tag.trim()} onClick={save}>
            Save to the Fleet
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
