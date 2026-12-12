// @vitest-environment jsdom
import "@/test/dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import { MotionConfig } from "motion/react";
import { FlyoutContent, placeFlyout } from "./FlyoutContent";

describe("placeFlyout (issue 45)", () => {
  it("lines up with its row where there is room", () => {
    expect(placeFlyout(100, 300, 800)).toEqual({ at: 100 });
  });
  it("slides back from the window's edge until it fits", () => {
    expect(placeFlyout(700, 300, 800)).toEqual({ at: 500 });
  });
  it("fills the panel and scrolls when taller than it", () => {
    expect(placeFlyout(700, 900, 800)).toEqual({ at: 0, maxHeight: 800 });
  });
  it("never sits past the near edge", () => {
    expect(placeFlyout(-20, 300, 800)).toEqual({ at: 0 });
  });
  it("stays where asked before the panel is measured", () => {
    expect(placeFlyout(700, 0, 0)).toEqual({ at: 700 });
  });
});

describe("FlyoutContent (issue 45)", () => {
  afterEach(() => vi.restoreAllMocks());

  // jsdom lays nothing out: the panel is 800 tall, the content 300.
  function sizes() {
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(function (this: HTMLElement) {
      return this.dataset.testid === "panel" ? 800 : 0;
    });
    vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(function (this: HTMLElement) {
      return this.dataset.testid === "panel" || this.dataset.testid === "flyout-content" ? 0 : 300;
    });
  }
  const place = (edge: "top" | "bottom", offset: number) =>
    render(
      <MotionConfig skipAnimations>
        <div data-testid="panel">
          <FlyoutContent edge={edge} offset={offset}>
            <p>menu</p>
          </FlyoutContent>
        </div>
      </MotionConfig>,
    );

  it("a menu opened from a row near the bottom ends at the bottom of the window", async () => {
    sizes();
    place("top", 700);
    await waitFor(() => expect(screen.getByTestId("flyout-content").style.top).toBe("500px"));
  });

  it("a Node's status opened from a row near the top starts at the top of the window", async () => {
    sizes();
    place("bottom", 650);
    await waitFor(() => expect(screen.getByTestId("flyout-content").style.bottom).toBe("500px"));
  });
});
