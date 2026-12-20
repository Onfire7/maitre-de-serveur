// @vitest-environment jsdom
import "@/test/dom";
import { describe, expect, it } from "vitest";
import { useState } from "react";
import { render, screen, fireEvent, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { create } from "@bufbuild/protobuf";
import { SpaceSchema } from "@/gen/maitre/v1/storage_pb";
import { FoldersEditor, defaultFolders, type Folders } from "./FoldersEditor";
import type { FolderSource } from "./FolderBrowser";

const spaces = [create(SpaceSchema, { spaceId: "general", name: "General", defaultForNew: true }), create(SpaceSchema, { spaceId: "media", name: "Media", spanNodes: true })];
const volumes = [
  { name: "config", path: "/config" },
  { name: "media", path: "/media", shared: true },
];

function Harness({ onValue }: { onValue: (f: Folders) => void }) {
  const tree: Record<string, string[]> = { "media:": ["Movies", "Shows"], "media:Shows": [] };
  const source = (spaceId: string): FolderSource => ({
    key: spaceId,
    list: async (p) => tree[`${spaceId}:${p}`] ?? [],
    make: async (p) => {
      const parent = p.split("/").slice(0, -1).join("/");
      tree[`${spaceId}:${parent}`] = [...(tree[`${spaceId}:${parent}`] ?? []), p.split("/").pop()!];
    },
  });
  const [v, setV] = useState(() => defaultFolders(volumes, spaces, "general"));
  return (
    <FoldersEditor
      volumes={volumes}
      spaces={spaces}
      value={v}
      onChange={(f) => {
        setV(f);
        onValue(f);
      }}
      source={source}
      serviceName="jellyfin"
    />
  );
}

describe("FoldersEditor", () => {
  it("suggests the shared volume's Space, picks folders, makes one, and adds an extra folder", async () => {
    let last: Folders | undefined;
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <Harness onValue={(f) => (last = f)} />
      </QueryClientProvider>,
    );
    // Decision 175: media points at the top of Media; config has its own folder.
    expect(screen.getByRole("button", { name: /^Media/ })).toBeTruthy();
    expect(screen.getByRole("radio", { name: "Service's folder", checked: true })).toBeTruthy();

    // Point media at Media/Movies.
    fireEvent.click(screen.getByRole("button", { name: /^Media/ }));
    let dialog = await screen.findByRole("dialog");
    fireEvent.click(await within(dialog).findByRole("button", { name: "Movies" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Use this folder" }));
    expect(last?.volumeFolders).toEqual({ media: "Movies" });

    // An extra folder: Shows/2026, made in the browser, read only.
    fireEvent.click(screen.getByRole("button", { name: /Add a folder/ }));
    dialog = await screen.findByRole("dialog");
    fireEvent.click(await within(dialog).findByRole("button", { name: "Shows" }));
    fireEvent.click(within(dialog).getByRole("button", { name: /New folder/ }));
    fireEvent.change(within(dialog).getByLabelText("New folder name"), { target: { value: "2026" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Make" }));
    await within(dialog).findByText((_, el) => el?.tagName === "P" && el.textContent === "Uses Media / Shows / 2026");
    expect((within(dialog).getByLabelText("Inside the container at") as HTMLInputElement).value).toBe("/mnt/2026");
    fireEvent.change(within(dialog).getByLabelText("Inside the container at"), { target: { value: "/media" } });
    expect(within(dialog).getByText("Already used inside the container")).toBeTruthy();
    fireEvent.change(within(dialog).getByLabelText("Inside the container at"), { target: { value: "/media/new" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Use this folder" }));
    expect(last?.mounts).toEqual([{ spaceId: "media", folder: "Shows/2026", path: "/media/new", readOnly: false }]);
  });
});

// Decision 335: a scratch volume starts in the Scratch Space, and any other
// Space warns: what its protection does with files that change all the
// time, or that protection can be turned on for it later.
describe("FoldersEditor with scratch volumes", () => {
  const services = create(SpaceSchema, { spaceId: "services", name: "Services", defaultForNew: true, copies: 2 });
  const archive = create(SpaceSchema, { spaceId: "archive", name: "Archive", parityLevel: 1 });
  const scratch = create(SpaceSchema, { spaceId: "scratch", name: "Scratch", scratchForNew: true });
  const plain = create(SpaceSchema, { spaceId: "plain", name: "Plain" });
  const all = [services, archive, scratch, plain];
  const vols = [
    { name: "home", path: "/home/dev" },
    { name: "nix", path: "/nix", scratch: "cache" },
    { name: "tmp", path: "/tmp", scratch: "temporary" },
  ];
  const source = (spaceId: string): FolderSource => ({ key: spaceId, list: async () => [], make: async () => {} });
  const show = (value: Folders, extra: Partial<Parameters<typeof FoldersEditor>[0]> = {}) =>
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <FoldersEditor volumes={vols} spaces={all} value={value} onChange={() => {}} source={source} serviceName="t3-code" scratch={scratch} {...extra} />
      </QueryClientProvider>,
    );

  it("starts scratch volumes in the Scratch Space and the rest in the default Space", () => {
    expect(defaultFolders(vols, all, "services", "scratch").volumeSpaces).toEqual({ home: "services", nix: "scratch", tmp: "scratch" });
    // A Node with no Scratch Space: everything in the default Space.
    expect(defaultFolders(vols, all, "services").volumeSpaces).toEqual({ home: "services", nix: "services", tmp: "services" });
  });

  it("says which volumes are scratch and warns what a Space's protection does to them", () => {
    const { unmount } = show(defaultFolders(vols, all, "services", "scratch"));
    expect(screen.getByText("scratch, kept between starts")).toBeTruthy();
    expect(screen.getByText("scratch, emptied at every start")).toBeTruthy();
    // home is in a Space with copies, but it is no scratch volume.
    expect(screen.queryByRole("alert")).toBeNull();
    unmount();

    show({ volumeSpaces: { home: "services", nix: "archive", tmp: "services" }, volumeFolders: {}, mounts: [] });
    const alerts = screen.getAllByRole("alert").map((a) => a.textContent ?? "");
    expect(alerts).toHaveLength(2);
    expect(alerts[0]).toContain("Archive has a Parity Level");
    expect(alerts[0]).toContain("each change weakens recovery for this Node's other Drives until the next parity update");
    expect(alerts[0]).toContain("Scratch, the Scratch Space, has no protection.");
    expect(alerts[1]).toContain("Services keeps 2 copies, so every file tmp writes is copied to a second Drive");
  });

  it("warns in a Space with no protection that is not the Scratch Space", () => {
    const moved: string[] = [];
    show({ volumeSpaces: { home: "plain", nix: "plain", tmp: "scratch" }, volumeFolders: {}, mounts: [] }, { lockOwnSpace: true, onMoveToScratch: (v) => moved.push(v) });
    // home is in Plain too, but it is no scratch volume.
    const alerts = screen.getAllByRole("alert").map((a) => a.textContent ?? "");
    expect(alerts).toHaveLength(1);
    expect(alerts[0]).toContain("Plain has no protection now, but it is not the Scratch Space: protection can be turned on for it later, with no warning that nix holds files that change constantly.");
    expect(alerts[0]).toContain("Scratch, the Scratch Space, cannot be given any.");
    fireEvent.click(screen.getByRole("button", { name: "Move nix to Scratch" }));
    expect(moved).toEqual(["nix"]);
  });

  it("offers to move an installed Service's scratch volume to the Scratch Space", () => {
    const moved: string[] = [];
    show({ volumeSpaces: { home: "services", nix: "services", tmp: "scratch" }, volumeFolders: {}, mounts: [] }, { lockOwnSpace: true, onMoveToScratch: (v) => moved.push(v) });
    fireEvent.click(screen.getByRole("button", { name: "Move nix to Scratch" }));
    expect(moved).toEqual(["nix"]);
    // tmp is already there, and home is not scratch.
    expect(screen.getAllByRole("button", { name: /^Move .* to Scratch$/ })).toHaveLength(1);
  });

  it("says a picked folder is never emptied", () => {
    show({ volumeSpaces: { home: "services", nix: "scratch", tmp: "scratch" }, volumeFolders: { tmp: "Downloads" }, mounts: [] });
    expect(screen.getByText(/Maître never empties a folder you picked/)).toBeTruthy();
  });
});
