import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { SpaceSchema, type Space } from "@/gen/maitre/v1/storage_pb";
import { isScratch, notScratchBecause, protectionOf, scratchKind, scratchSpace, scratchWarning, unprotected } from "./scratch";

const space = (over: MessageInitShape<typeof SpaceSchema>): Space => create(SpaceSchema, { spaceId: "services", name: "Services", placement: "most_free", ...over });
const nix = { name: "nix", scratch: "cache" };

describe("scratch volumes", () => {
  it("knows the two kinds and nothing else", () => {
    expect(isScratch({ scratch: "cache" })).toBe(true);
    expect(isScratch({ scratch: "temporary" })).toBe(true);
    expect(isScratch({ scratch: "" })).toBe(false);
    expect(isScratch({})).toBe(false);
    expect(isScratch({ scratch: "true" })).toBe(false);
    expect(scratchKind({ scratch: "cache" })).toBe("kept between starts");
    expect(scratchKind({ scratch: "temporary" })).toBe("emptied at every start");
  });
});

describe("the Scratch Space", () => {
  it("is the newest marked Space with no protection", () => {
    const old = space({ spaceId: "old", scratchForNew: true, createdUnixMs: 1n });
    const fresh = space({ spaceId: "fresh", scratchForNew: true, createdUnixMs: 2n });
    expect(scratchSpace([space({ defaultForNew: true })])).toBeUndefined();
    expect(scratchSpace([old, fresh])?.spaceId).toBe("fresh");
    // A marked Space that gained protection is not used, as on the Node.
    expect(scratchSpace([old, space({ spaceId: "fresh", scratchForNew: true, createdUnixMs: 2n, copies: 2 })])?.spaceId).toBe("old");
  });

  it("can only be a Space with no protection that stays on its Node", () => {
    expect(unprotected(space({}))).toBe(true);
    expect(unprotected(space({ copies: 1 }))).toBe(true);
    for (const over of [{ parityLevel: 1 }, { copies: 2 }, { mirrored: true }, { spanNodes: true }]) expect(unprotected(space(over))).toBe(false);
    expect(notScratchBecause(space({}))).toBeUndefined();
    expect(notScratchBecause(space({ parityLevel: 1, copies: 2 }))).toMatch(/^Services has a Parity Level and keeps 2 copies\./);
    expect(notScratchBecause(space({ spanNodes: true }))).toMatch(/^Services spans Nodes\./);
  });

  it("names a Space's protection", () => {
    expect(protectionOf(space({}))).toBe("no protection");
    expect(protectionOf(space({ parityLevel: 2, copies: 2 }))).toBe("Parity Level 2, 2 copies");
    expect(protectionOf(space({ mirrored: true }))).toBe("Mirrored");
  });
});

describe("a scratch volume outside the Scratch Space", () => {
  const scratch = space({ spaceId: "scratch", name: "Scratch", scratchForNew: true });

  it("says nothing for an ordinary volume or in the Scratch Space", () => {
    expect(scratchWarning({ name: "home" }, space({ parityLevel: 1 }), scratch)).toBeUndefined();
    expect(scratchWarning({ name: "home" }, space({}), scratch)).toBeUndefined();
    expect(scratchWarning(nix, scratch, scratch)).toBeUndefined();
    expect(scratchWarning(nix, undefined, scratch)).toBeUndefined();
  });

  it("warns that a Space with no protection can gain it later, unless it is the Scratch Space", () => {
    const w = scratchWarning(nix, space({ name: "Plain" }), scratch)!;
    expect(w).toContain("Plain has no protection now, but it is not the Scratch Space");
    expect(w).toContain("protection can be turned on for it later, with no warning that nix holds files that change constantly");
    expect(w).toContain("Scratch, the Scratch Space, cannot be given any.");
    // Spanning is no protection, and a spanning Space cannot be the Scratch Space.
    expect(scratchWarning(nix, space({ spanNodes: true }), scratch)).toContain("has no protection now");
    // A Node with no Scratch Space is told where to make one.
    expect(scratchWarning(nix, space({}), undefined)).toContain("This Node has no Scratch Space: mark a Space with no protection as one on the Storage tab.");
  });

  it("warns what constant changes do to parity", () => {
    const w = scratchWarning(nix, space({ name: "Media", parityLevel: 1 }), scratch)!;
    expect(w).toContain("Media has a Parity Level");
    expect(w).toContain("nix holds files that change constantly");
    expect(w).toContain("each change weakens recovery for this Node's other Drives until the next parity update");
    expect(w).toContain("Scratch, the Scratch Space, has no protection.");
    expect(scratchWarning(nix, space({ parityLevel: 1, copies: 3 }), scratch)).toContain("Each file is also copied to two more Drives.");
  });

  it("warns what copies and mirroring cost", () => {
    expect(scratchWarning(nix, space({ copies: 2 }), scratch)).toContain("Services keeps 2 copies, so every file nix writes is copied to a second Drive");
    expect(scratchWarning(nix, space({ mirrored: true }), scratch)).toContain("Services is Mirrored, so everything nix writes goes to two disks");
  });

  it("says where to make a Scratch Space when the Node has none", () => {
    expect(scratchWarning(nix, space({ copies: 2 }), undefined)).toContain("This Node has no Scratch Space: mark a Space with no protection as one on the Storage tab.");
  });
});
