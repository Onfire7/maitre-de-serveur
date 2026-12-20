// @vitest-environment jsdom
// Decision 336: a Service of several Pages has an Access choice for each,
// so one Page can answer at an address the person owns while the Service
// itself stays where it was.
import "@/test/dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { PageStatusSchema, PublicHostStatusSchema, ServicePageSchema, ServiceSpecSchema, ServiceStatusSchema, type ServicePage } from "@/gen/maitre/v1/service_pb";
import type { FleetService, FleetSnapshot } from "@/fleet/useFleet";
import type { Target } from "@/transport";

const setExposure = vi.fn(async (_req: unknown) => ({}));
vi.mock("@/fleet/actions", async (orig) => ({ ...(await orig<typeof import("@/fleet/actions")>()), services: () => ({ setExposure }) }));
// No Node to ask for its public address.
vi.mock("@/transport", () => ({
  transportFor: () => ({
    unary: async () => {
      throw new Error("offline");
    },
    stream: async () => {
      throw new Error("offline");
    },
  }),
}));

import { AccessEditor } from "./ServiceSheets";

const target = { addr: "192.168.4.74:7443", fingerprint: "ff" } as unknown as Target;
const snap = { records: [] } as unknown as FleetSnapshot;
const page = (init: MessageInitShape<typeof ServicePageSchema>) => create(ServicePageSchema, init);
const service = (pages: ServicePage[], status?: FleetService["status"]): FleetService => ({
  spec: create(ServiceSpecSchema, { name: "t3-code", exposure: "remote", pages }),
  status,
  word: "Online",
  nodeUnreachable: false,
});
const show = (s: FleetService) =>
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <AccessEditor service={s} target={target} snap={snap} />
    </QueryClientProvider>,
  );
const radio = (group: HTMLElement, title: string) => within(group).getAllByRole("radio").find((r) => r.closest("label")?.textContent?.startsWith(title))!;
const sent = async () => {
  await waitFor(() => expect(setExposure).toHaveBeenCalled());
  const { name, page, exposure, publicHost, morePublicHosts } = setExposure.mock.calls[setExposure.mock.calls.length - 1][0] as Record<string, unknown>;
  return { name, page, exposure, publicHost, morePublicHosts };
};

beforeEach(() => setExposure.mockClear());

describe("a Page's own access (336)", () => {
  it("gives one Page an address of its own and leaves the Service alone", async () => {
    show(service([page({ name: "web", port: 3773 }), page({ name: "app", port: 8080, label: "App" })]));
    const rows = within(screen.getByRole("group", { name: "Access for" })).getAllByRole("button");
    expect(rows.map((r) => r.textContent)).toEqual(["t3-codeFrom anywhere, for you", "Page webAs the Service", "Page AppAs the Service"]);
    expect(rows[0].getAttribute("aria-pressed")).toBe("true");

    fireEvent.click(rows[2]);
    // A Page is named as it is at home, and starts as following the Service.
    const group = screen.getByRole("radiogroup", { name: "Who can reach t3-code-app" });
    expect(radio(group, "As the Service").getAttribute("aria-checked")).toBe("true");
    expect(within(group).getByText(/Whatever t3-code has\. Now: from anywhere, for you\./)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Apply" })).toBeNull();

    fireEvent.click(radio(group, "Public, at your own address"));
    const apply = () => screen.getByRole("button", { name: "Apply" }) as HTMLButtonElement;
    // A bare domain is an address like any other.
    fireEvent.change(screen.getByLabelText("Host name"), { target: { value: "PartyTable.app" } });
    expect(apply().disabled).toBe(true);
    fireEvent.click(screen.getByRole("checkbox"));
    fireEvent.click(screen.getByRole("button", { name: "Add another address" }));
    fireEvent.change(screen.getByLabelText("Address 2"), { target: { value: "www.partytable.app" } });
    expect(apply().disabled).toBe(false);
    fireEvent.click(apply());
    expect(await sent()).toEqual({ name: "t3-code", page: "app", exposure: "direct", publicHost: "partytable.app", morePublicHosts: ["www.partytable.app"] });
  });

  it("shows where a Page's addresses stand and puts it back to following the Service", async () => {
    const status = create(ServiceStatusSchema, {
      pages: [
        create(PageStatusSchema, { name: "web" }),
        create(PageStatusSchema, {
          name: "app",
          hosts: [create(PublicHostStatusSchema, { host: "partytable.app", state: "up", homeState: "up" }), create(PublicHostStatusSchema, { host: "www.partytable.app", state: "waiting for DNS" })],
        }),
      ],
    });
    show(service([page({ name: "web", port: 3773 }), page({ name: "app", port: 8080, exposure: "direct", publicHost: "partytable.app", morePublicHosts: ["www.partytable.app"] })], status));
    const rows = within(screen.getByRole("group", { name: "Access for" })).getAllByRole("button");
    expect(rows[2].textContent).toBe("Page apppartytable.app and 1 more");
    // The Service's own level has no addresses to list.
    expect(screen.queryByRole("list", { name: /addresses now/ })).toBeNull();

    fireEvent.click(rows[2]);
    const list = screen.getByRole("list", { name: "t3-code-app's addresses now" });
    expect(within(list).getAllByRole("listitem").map((li) => li.textContent)).toEqual(["partytable.appup", "www.partytable.appwaiting for DNS"]);
    expect((screen.getByLabelText("Host name") as HTMLInputElement).value).toBe("partytable.app");

    fireEvent.click(radio(screen.getByRole("radiogroup", { name: "Who can reach t3-code-app" }), "As the Service"));
    fireEvent.click(screen.getByRole("button", { name: "Apply" }));
    expect(await sent()).toEqual({ name: "t3-code", page: "app", exposure: "", publicHost: "", morePublicHosts: [] });
  });

  it("asks nothing about Pages of a Service with one", async () => {
    show(service([page({ name: "web", port: 3773 })]));
    expect(screen.queryByRole("group", { name: "Access for" })).toBeNull();
    const group = screen.getByRole("radiogroup", { name: "Who can reach t3-code" });
    expect(within(group).getAllByRole("radio")).toHaveLength(4);
    fireEvent.click(radio(group, "At home only"));
    fireEvent.click(screen.getByRole("button", { name: "Apply" }));
    expect(await sent()).toEqual({ name: "t3-code", page: "", exposure: "private", publicHost: "", morePublicHosts: [] });
  });
});
