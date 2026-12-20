// @vitest-environment jsdom
import "@/test/dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { MotionConfig } from "motion/react";
import { create } from "@bufbuild/protobuf";
import { ComponentStatusSchema, ServiceComponentSchema, ServiceSpecSchema, ServiceStatusSchema } from "@/gen/maitre/v1/service_pb";
import type { FleetService } from "@/fleet/useFleet";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ServiceFlyout, flyoutItems, terminalContainers } from "./ServiceFlyout";
import { reportFrame, resetFrames, setFrameHost, showFrame } from "./frames";

const service: FleetService = {
  spec: create(ServiceSpecSchema, { name: "jellyfin", catalogId: "jellyfin", nodeId: "a", pages: [{ name: "web", port: 8096, path: "/", hostPort: 20001 }] }),
  status: create(ServiceStatusSchema, { url: "http://jellyfin.local/", state: 3, pages: [{ name: "web", url: "http://jellyfin.local/" }] }),
  word: "Online",
  nodeUnreachable: false,
};
const HOME = "http://127.0.0.1:4100/";

function renderFlyout(onItem = vi.fn()) {
  render(
    <MotionConfig skipAnimations>
      <TooltipProvider>
        <ServiceFlyout service={service} top={0} collapsed={false} onItem={onItem} onEnter={() => {}} onLeave={() => {}} />
      </TooltipProvider>
    </MotionConfig>,
  );
  return onItem;
}

describe("ServiceFlyout", () => {
  beforeEach(() => resetFrames());

  it("copies the page's address, said in the Service's own address, without opening it (286)", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    showFrame("jellyfin", HOME);
    const onItem = renderFlyout();
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Copy address" }));
    });
    expect(writeText).toHaveBeenCalledWith("http://jellyfin.local/");
    act(() => reportFrame("jellyfin", "load", `${HOME}web/movies?sort=name`));
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Copy address" }));
    });
    expect(writeText).toHaveBeenLastCalledWith("http://jellyfin.local/web/movies?sort=name");
    expect(onItem).not.toHaveBeenCalled();
  });

  it("the browser controls follow the frame: Back once there is history, Stop while loading, Home always (286)", async () => {
    const host = { navigate: vi.fn(), reload: vi.fn(), stop: vi.fn() };
    setFrameHost(host);
    showFrame("jellyfin", HOME);
    renderFlyout();
    const btn = (name: string) => screen.getByRole("button", { name }) as HTMLButtonElement;
    // Open and loading: the view can be stopped, but there is no history yet.
    expect(btn("Back").disabled).toBe(true);
    expect(btn("Stop").disabled).toBe(false);
    expect(btn("Home").disabled).toBe(false);
    act(() => reportFrame("jellyfin", "load", HOME));
    act(() => reportFrame("jellyfin", "push", `${HOME}web/movies`));
    expect(btn("Back").disabled).toBe(false);
    expect(btn("Forward").disabled).toBe(true);
    expect(btn("Refresh").disabled).toBe(false);
    fireEvent.click(btn("Back"));
    expect(host.navigate).toHaveBeenLastCalledWith("jellyfin", HOME);
    expect(btn("Stop").disabled).toBe(false);
    fireEvent.click(btn("Stop"));
    expect(host.stop).toHaveBeenLastCalledWith("jellyfin");
    expect(screen.getByRole("button", { name: "Refresh" })).toBeTruthy();
  });
});

describe("the Terminal item (ADR 0011)", () => {
  const stopped: FleetService = { ...service, status: create(ServiceStatusSchema, { state: 1 }), word: "Stopped" };
  const terminal = (s: FleetService, features: string[]) => flyoutItems(s, features).find((i) => i.id === "terminal");
  beforeEach(() => window.localStorage.removeItem("maitre.demo"));

  it("opens a Terminal into a running Service on a Node that offers them", () => {
    const it = terminal(service, ["components", "terminal"]);
    expect(it).toMatchObject({ label: "Terminal", disabled: false });
    expect(it?.reason).toBeUndefined();
  });

  it("is disabled, saying why, while the Service is not running", () => {
    expect(terminal(stopped, ["terminal"])).toMatchObject({ disabled: true, reason: "The Service is stopped" });
    const away = { ...service, nodeUnreachable: true };
    expect(terminal(away, ["terminal"])).toMatchObject({ disabled: true });
    expect(terminal(away, ["terminal"])?.reason).toMatch(/unreachable/);
  });

  it("opens into a Service whose container runs but is not healthy yet (#68)", () => {
    // A unit waiting on Notify=healthy stays starting with its container up.
    const waiting: FleetService = { ...service, status: create(ServiceStatusSchema, { state: 2, healthy: false }), word: "Starting" };
    expect(terminal(waiting, ["terminal"])).toMatchObject({ disabled: false });
    const unhealthy: FleetService = { ...service, status: create(ServiceStatusSchema, { state: 3, healthy: false, restarts: 5 }), word: "Attention" };
    expect(terminal(unhealthy, ["terminal"])).toMatchObject({ disabled: false });
    const failed: FleetService = { ...service, status: create(ServiceStatusSchema, { state: 4 }), word: "Attention" };
    expect(terminal(failed, ["terminal"])).toMatchObject({ disabled: true, reason: "The Service has failed" });
  });

  it("offers the containers that are up in a Service of several, even when one has failed (#68)", () => {
    const spec = create(ServiceSpecSchema, { name: "immich", components: ["server", "ml", "db"].map((name) => create(ServiceComponentSchema, { name })) });
    const comp = (name: string, state: number) => create(ComponentStatusSchema, { name, state });
    const several: FleetService = { ...service, spec, status: create(ServiceStatusSchema, { state: 4, components: [comp("server", 2), comp("ml", 4), comp("db", 3)] }), word: "Attention" };
    expect(terminalContainers(several)).toEqual(["server", "db"]);
    expect(terminal(several, ["terminal"])).toMatchObject({ disabled: false });
    const down: FleetService = { ...several, status: create(ServiceStatusSchema, { state: 4, components: [comp("server", 4), comp("ml", 1), comp("db", 1)] }) };
    expect(terminalContainers(down)).toEqual([]);
    expect(terminal(down, ["terminal"])).toMatchObject({ disabled: true });
    // A Node that does not report components one by one: every container.
    expect(terminalContainers({ ...several, status: create(ServiceStatusSchema, { state: 3 }) })).toEqual(["server", "ml", "db"]);
  });

  it("is absent on a Node without Terminals, and in the demo Fleet", () => {
    expect(terminal(service, ["components"])).toBeUndefined();
    window.localStorage.setItem("maitre.demo", "1");
    expect(terminal(service, ["terminal"])).toBeUndefined();
  });

  it("shows the reason under a disabled item", () => {
    render(
      <MotionConfig skipAnimations>
        <TooltipProvider>
          <ServiceFlyout service={stopped} features={["terminal"]} top={0} collapsed={false} onItem={() => {}} onEnter={() => {}} onLeave={() => {}} />
        </TooltipProvider>
      </MotionConfig>,
    );
    const item = screen.getByRole("menuitem", { name: /Terminal/ }) as HTMLButtonElement;
    expect(item.disabled).toBe(true);
    expect(item.textContent).toContain("The Service is stopped");
  });
});
