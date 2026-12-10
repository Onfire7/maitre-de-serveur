// @vitest-environment jsdom
// A move's progress bar split by its steps (decision 331).
import "@/test/dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { create } from "@bufbuild/protobuf";
import { JobPhaseSchema, type JobPhase } from "@/gen/maitre/v1/files_pb";
import { PhaseBar } from "./FilesTab";

const GB = 1_000_000_000n;
const phase = (name: string, state: string, estimatedMs: number, fraction = 0, more: Partial<Omit<JobPhase, "$typeName" | "$unknown">> = {}) =>
  create(JobPhaseSchema, { name, state, estimatedMs: BigInt(estimatedMs), fraction, filesTotal: 100n, bytesTotal: 120n * GB, ...more });
const widths = (c: HTMLElement) => [...c.querySelectorAll<HTMLElement>("[data-phase]")].map((e) => e.style.width);

afterEach(() => vi.restoreAllMocks());

describe("PhaseBar", () => {
  it("is the count alone until the count is in", () => {
    const { container } = render(<PhaseBar phases={[phase("counting", "running", 0, 0, { filesDone: 1234n, bytesDone: 3n * GB }), phase("copying", "waiting", 0), phase("verifying", "waiting", 0)]} />);
    expect(widths(container)).toEqual(["100%", "0%", "0%"]);
    expect(screen.getByText(/1,234 files, 3(\.0)? GB so far/)).toBeTruthy();
    expect(screen.queryByText(/left/)).toBeNull();
  });

  it("sizes each step by its estimated time and says what is left", () => {
    const phases = [phase("counting", "done", 0), phase("copying", "done", 50_000), phase("verifying", "running", 50_000, 0.5, { bytesDone: 60n * GB, elapsedMs: 25_000n }), phase("removing", "waiting", 0)];
    const { container } = render(<PhaseBar phases={phases} />);
    expect(widths(container)).toEqual(["0%", "50%", "50%", "0%"]);
    // A copy at 100% is only halfway: the check is still to come.
    expect(screen.getByRole("progressbar").getAttribute("aria-valuenow")).toBe("75");
    expect(screen.getByText("Verifying the copy")).toBeTruthy();
    expect(screen.getByText(/60(\.0)? GB of 120(\.0)? GB/)).toBeTruthy();
    expect(screen.getByText(/75% · under a minute left/)).toBeTruthy();
    expect(screen.getByText("Copy")).toBeTruthy();
    expect(screen.getByText("Verify")).toBeTruthy();
  });

  it("moves its widths at most every 5 seconds, and a step's fill never goes back", () => {
    let now = 1_000_000;
    vi.spyOn(Date, "now").mockImplementation(() => now);
    const at = (copy: number, fraction: number) => [phase("copying", "running", copy, fraction), phase("verifying", "waiting", 10_000)];
    const { container, rerender } = render(<PhaseBar phases={at(10_000, 0.5)} />);
    expect(widths(container)).toEqual(["50%", "50%"]);
    now += 2000;
    rerender(<PhaseBar phases={at(30_000, 0.4)} />);
    expect(widths(container)).toEqual(["50%", "50%"]);
    const fill = () => (container.querySelector("[data-phase=copying] > div") as HTMLElement).style.width;
    expect(fill()).toBe("50%");
    now += 3000;
    rerender(<PhaseBar phases={at(30_000, 0.6)} />);
    expect(widths(container)).toEqual(["75%", "25%"]);
    expect(fill()).toBe("60%");
  });
});
