import { TimedBar, type TimedSection } from "@/components/timed-bar";
import { servicesFill, type Job } from "@/fleet/updateQueue";

/**
 * An update's progress, while it stages ("working"), restarts ("down") and
 * its Services start ("services"): one TimedBar in Downloading, Restarting,
 * Starting services and Overtime, sized from the Node's figures kept on the
 * job (staging is the typical total minus the typical downtime). Downloading
 * fills by the staging percentage the Node reports, Restarting by the time
 * since the restart began, until the Console reaches the Node again, and
 * Starting services as its Services settle, each filling its own share
 * (servicesFill: equal, or by each Service's typical time), running into
 * Overtime by its time (issue #86). Staged without a restart:
 * Downloading only. Without figures: the staging percentage, then the
 * pulsing bar labelled with the elapsed time. Without a Services figure,
 * no such section, only "n of m Services running".
 */
export function UpdateProgress({ job }: { job: Job }) {
  const { m, phase, typical, services } = job;
  const reboot = m.kind === "update" && m.reboot;
  const stagingMs = typical.updateMs - typical.downtimeMs;
  // A restarting update needs both figures; a staged one only the total.
  const figures = stagingMs > 0 && (!reboot || typical.downtimeMs > 0);
  // Staging is over once the Node restarts.
  const progress = phase === "down" || phase === "services" ? 1 : job.progress;
  const restarting = phase === "down" || phase === "services";

  let bar;
  if (figures) {
    const sections: TimedSection[] = [{ label: "Downloading", typicalMs: stagingMs, progress }];
    if (reboot) sections.push({ label: "Restarting", typicalMs: typical.downtimeMs, since: job.restarted, until: job.back });
    if (reboot && typical.servicesMs > 0)
      sections.push({ label: "Starting services", typicalMs: typical.servicesMs, since: job.back, progress: services ? servicesFill(services.list, typical.serviceMs) : 0 });
    bar = <TimedBar since={job.started} sections={sections} />;
  } else if (restarting) bar = <TimedBar since={job.started} sections={[{ label: "Restarting", typicalMs: 0, since: job.restarted }]} />;
  else {
    const pct = Math.round(Math.min(1, Math.max(0, progress)) * 100);
    bar = (
      <div role="progressbar" aria-label="Progress" aria-valuemin={0} aria-valuemax={100} aria-valuenow={pct} className="h-1.5 overflow-hidden rounded bg-muted">
        <div className="h-full rounded bg-status-starting transition-[width]" style={{ width: `${pct}%` }} />
      </div>
    );
  }

  let line;
  if (phase === "down") line = "The Node is restarting. Its monitor shows the Maître banner when it is back.";
  else if (phase === "services") line = services ? `The Node is back. ${services.running} of ${services.total} ${services.total === 1 ? "Service" : "Services"} running.` : "The Node is back. Starting its Services.";
  else line = job.message || "starting";

  return (
    <>
      {bar}
      <p className="text-sm text-muted-foreground">{line}</p>
    </>
  );
}
