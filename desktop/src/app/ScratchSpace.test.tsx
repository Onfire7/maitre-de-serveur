// @vitest-environment jsdom
// Decision 335: the Storage tab marks one Space as the Scratch Space. Only a
// Space with no protection that stays on its Node can be marked, and while
// it is marked its protection cannot be turned on.
import "@/test/dom";
import { WHOLE_APP_TIMEOUT } from "@/test/app";
import { beforeAll, describe, expect, it } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";

beforeAll(() => {
  localStorage.setItem("maitre.demo", "1");
  window.history.replaceState({}, "", "/?route=fleet:storage");
});

describe("the Scratch Space on the Storage tab (335)", { timeout: WHOLE_APP_TIMEOUT }, () => {
  it("can be a Space with no protection, and then takes none", async () => {
    const { installTauriShim } = await import("@/demo/shim");
    installTauriShim();
    const { demoFleet } = await import("@/demo/fleet");
    const { default: App } = await import("@/App");
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <App />
      </QueryClientProvider>,
    );
    const main = await screen.findByRole("main", {}, { timeout: 5000 });
    const general = await within(main).findByRole("switch", { name: "General is the Scratch Space" }, { timeout: 5000 });
    // The demo's Media has a Parity Level and spans Nodes; App data is Mirrored.
    expect((within(main).getByRole("switch", { name: "Media is the Scratch Space" }) as HTMLButtonElement).disabled).toBe(true);
    expect((within(main).getByRole("switch", { name: "App data is the Scratch Space" }) as HTMLButtonElement).disabled).toBe(true);
    expect((general as HTMLButtonElement).disabled).toBe(false);
    expect(demoFleet().spaces.some((s) => s.scratchForNew)).toBe(false);

    fireEvent.click(general);
    await waitFor(() => expect(demoFleet().spaces.find((s) => s.spaceId === "general")?.scratchForNew).toBe(true), { timeout: 5000 });
    // Its Parity Level and Copies stay off, with the reason on each choice.
    await waitFor(() => {
      const one = within(within(main).getByRole("radiogroup", { name: "Parity Level of General" })).getByRole("radio", { name: "1" }) as HTMLButtonElement;
      expect(one.disabled).toBe(true);
      expect(one.title).toContain("General is the Scratch Space");
    });
    expect((within(within(main).getByRole("radiogroup", { name: "Copies of General" })).getByRole("radio", { name: "2" }) as HTMLButtonElement).disabled).toBe(true);

    // And it can be turned off again.
    fireEvent.click(within(main).getByRole("switch", { name: "General is the Scratch Space" }));
    await waitFor(() => expect(demoFleet().spaces.some((s) => s.scratchForNew)).toBe(false), { timeout: 5000 });
  });
});
