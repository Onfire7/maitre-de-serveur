// App preferences (decisions 132, 140, 141): theme, the demo Fleet, and the
// developer shortcuts that used to sit on the home page; and which branch of
// the Maître Catalog the Fleet follows (issue #87), a Fleet record.
import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";
import { cn } from "@/lib/utils";
import { isDemo } from "@/demo/flag";
import type { DeviceInfo, KnownNode } from "@/state";
import { useTheme, type ThemePref } from "./theme";
import { credits } from "@/services";
import type { FleetSnapshot } from "@/fleet/useFleet";
import { catalogBranch, saveCatalogBranch, type CatalogBranch } from "@/fleet/maitreCatalog";
import { useLoadedMaitre } from "./catalogContext";

export function PreferencesDialog({ open, onClose, device, snap, onAddDev }: { open: boolean; onClose: () => void; device: DeviceInfo; snap?: FleetSnapshot; onAddDev: (n: KnownNode) => void }) {
  const { pref, setPref } = useTheme();
  const maitre = useLoadedMaitre();
  const [devAddr, setDevAddr] = useState("127.0.0.1:7443");
  const [devFp, setDevFp] = useState("");
  const demo = isDemo();
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Preferences</DialogTitle>
          <DialogDescription>How this app looks and behaves on this computer.</DialogDescription>
        </DialogHeader>
        <div className="space-y-5">
          <div className="space-y-2">
            <Label>Theme</Label>
            <div className="flex gap-1">
              {(["system", "light", "dark"] as ThemePref[]).map((p) => (
                <button key={p} onClick={() => setPref(p)} className={cn("rounded-md border px-3 py-1 text-sm capitalize", pref === p ? "border-primary bg-primary text-primary-foreground" : "hover:bg-accent")}>
                  {p}
                </button>
              ))}
            </div>
          </div>
          <div className="flex items-center justify-between">
            <div>
              <Label>Demo Fleet</Label>
              <p className="text-xs text-muted-foreground">A scripted Fleet instead of real Nodes. Reloads the app.</p>
            </div>
            <Switch
              checked={demo}
              onCheckedChange={(on) => {
                localStorage.setItem("maitre.demo", on ? "1" : "0");
                location.reload();
              }}
            />
          </div>
          <CatalogBranchSetting snap={snap} />
          <details className="text-sm">
            <summary className="cursor-pointer text-muted-foreground">Developer</summary>
            <div className="mt-2 space-y-2 text-xs text-muted-foreground">
              <p>
                Device fingerprint <code className="break-all">{device.fingerprint}</code>
              </p>
              <p>
                Public key file <code>{device.public_key_path}</code>
              </p>
              <p>
                Add a <code>maitre dev</code> Node by hand (its trust dir must already contain this device's public key):
              </p>
              <div className="flex gap-1">
                <Input value={devAddr} onChange={(e) => setDevAddr(e.target.value)} className="h-8" />
                <Input value={devFp} onChange={(e) => setDevFp(e.target.value)} placeholder="node fingerprint" className="h-8 font-mono" />
                <Button size="sm" disabled={!devAddr || devFp.length !== 64} onClick={() => onAddDev({ node_id: devFp.trim().toLowerCase(), name: "dev node", addresses: [devAddr] })}>
                  Add
                </Button>
              </div>
            </div>
          </details>
          <details className="text-sm">
            <summary className="cursor-pointer text-muted-foreground">Credits</summary>
            <div className="mt-2 space-y-2 text-xs text-muted-foreground">
              <p>The Catalog uses work of these projects, under their licences; its NOTICE file lists every file.</p>
              {!maitre && <p>Listed once this Console has fetched the Catalog.</p>}
              <ul className="space-y-1.5">
                {credits({ format: 1, entries: maitre?.entries ?? [] }).map((c) => (
                  <li key={c.name}>
                    <span className="text-foreground">{c.name}</span> ({c.licence}), <span className="break-all">{c.url}</span>
                    <span className="block">{c.what}.</span>
                  </li>
                ))}
              </ul>
            </div>
          </details>
        </div>
      </DialogContent>
    </Dialog>
  );
}

/**
 * Which branch of the Maître Catalog every Console of the Fleet reads:
 * stable, which moves only once main has been tried, or main itself. A
 * signed Fleet record, so it needs a Fleet to sign it to.
 */
function CatalogBranchSetting({ snap }: { snap?: FleetSnapshot }) {
  const qc = useQueryClient();
  const [busy, setBusy] = useState(false);
  const branch = catalogBranch(snap?.records);
  async function pick(b: CatalogBranch) {
    if (!snap || b === branch) return;
    setBusy(true);
    try {
      await saveCatalogBranch({ addr: snap.anchor.addr, fingerprint: snap.anchor.nodeId }, snap.records, b);
      toast.success(b === "main" ? "The Fleet follows the Catalog's main branch" : "The Fleet follows the Catalog's stable branch");
      await qc.invalidateQueries({ queryKey: ["fleet"] });
    } catch (e) {
      toast.error(String((e as Error).message ?? e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="space-y-2">
      <Label>Maître Catalog</Label>
      <div className="flex gap-1" role="group" aria-label="Catalog branch">
        {(
          [
            ["stable", "Stable"],
            ["main", "Main"],
          ] as const
        ).map(([b, label]) => (
          <button key={b} disabled={!snap || busy} aria-pressed={branch === b} onClick={() => pick(b)} className={cn("rounded-md border px-3 py-1 text-sm disabled:opacity-50", branch === b ? "border-primary bg-primary text-primary-foreground" : "hover:bg-accent")}>
            {label}
          </button>
        ))}
      </div>
      <p className="text-xs text-muted-foreground">
        {snap ? "For every Console of the Fleet. Stable has entries once they have been tried on main; main has them as soon as they are merged." : "Chosen for the whole Fleet, once this Console has one."}
      </p>
    </div>
  );
}
