// Scratch volumes and the Scratch Space (decision 335): data a Service can
// make again needs no protection, so it goes to the one Space the Fleet
// marks for it, on a Node that has a Drive there.

// This file imports nothing that reaches a Node: the demo Fleet uses it too.

import type { Space } from "@/gen/maitre/v1/storage_pb";

/** Kept between starts: a Nix store, a package cache. */
export const SCRATCH_CACHE = "cache";
/** Emptied by the Node every time the Service starts. */
export const SCRATCH_TEMPORARY = "temporary";

/** Whether a volume holds data its Service can make again. */
export function isScratch(v: { scratch?: string }): boolean {
  return v.scratch === SCRATCH_CACHE || v.scratch === SCRATCH_TEMPORARY;
}

/** What the Node does with a scratch volume's files, for a label. */
export function scratchKind(v: { scratch?: string }): string {
  return v.scratch === SCRATCH_TEMPORARY ? "emptied at every start" : "kept between starts";
}

/** Whether a Space can be the Scratch Space: nothing copies, scans or
 * mirrors its files, and they stay on the Node that wrote them. */
export function unprotected(s: Space): boolean {
  return s.parityLevel === 0 && s.copies <= 1 && !s.mirrored && !s.spanNodes;
}

/** Why a Space cannot be the Scratch Space as it stands, or nothing. */
export function notScratchBecause(s: Space): string | undefined {
  const why: string[] = [];
  if (s.mirrored) why.push("is Mirrored");
  if (s.parityLevel > 0) why.push("has a Parity Level");
  if (s.copies > 1) why.push(`keeps ${s.copies} copies`);
  if (s.spanNodes) why.push("spans Nodes");
  if (!why.length) return undefined;
  return `${s.name} ${why.join(", ").replace(/, ([^,]*)$/, " and $1")}. The Scratch Space holds files a Service can make again, so it has no protection and stays on each Node's own Drives.`;
}

/** The Fleet's Scratch Space, if one is marked: the newest, as a Node picks it. */
export function scratchSpace(spaces: Space[]): Space | undefined {
  return spaces.filter((s) => s.scratchForNew && unprotected(s)).sort((a, b) => Number(b.createdUnixMs - a.createdUnixMs))[0];
}

/** The Scratch Space when a Node has a Drive in it: a Service's own folders
 * stay on its Node's Drives (decision 208). `own` is the Spaces that Node
 * has a Drive in (ownSpacesOn). */
export function scratchSpaceOn(spaces: Space[], own: Space[]): Space | undefined {
  const s = scratchSpace(spaces);
  return s && own.some((o) => o.spaceId === s.spaceId) ? s : undefined;
}

/** A Space's protection in a few words, for a list of Spaces to choose from. */
export function protectionOf(s: Space): string {
  const parts: string[] = [];
  if (s.mirrored) parts.push("Mirrored");
  if (s.parityLevel > 0) parts.push(`Parity Level ${s.parityLevel}`);
  if (s.copies > 1) parts.push(`${s.copies} copies`);
  return parts.length ? parts.join(", ") : "no protection";
}

/**
 * What it costs to keep a scratch volume in this Space, or nothing when the
 * Space is the Scratch Space. Parity is the one that does harm beyond the
 * waste: the words follow the Space editor's (decision 224). A Space with no
 * protection that is not the Scratch Space gets a warning too: only the
 * Scratch Space refuses protection, so any other Space can gain it later
 * with nothing said about the scratch volumes already in it.
 */
export function scratchWarning(volume: { name: string; scratch?: string }, space: Space | undefined, scratch: Space | undefined): string | undefined {
  if (!isScratch(volume) || !space || scratch?.spaceId === space.spaceId) return undefined;
  const more = space.copies - 1;
  const parts: string[] = [];
  const bare = space.parityLevel === 0 && space.copies <= 1 && !space.mirrored;
  if (bare) {
    parts.push(`${space.name} has no protection now, but it is not the Scratch Space: protection can be turned on for it later, with no warning that ${volume.name} holds files that change constantly.`);
  } else if (space.parityLevel > 0) {
    parts.push(`${space.name} has a Parity Level, which suits files that rarely change. ${volume.name} holds files that change constantly: parity rarely covers them, and each change weakens recovery for this Node's other Drives until the next parity update.`);
    if (more > 0) parts.push(`Each file is also copied to ${more === 1 ? "a second Drive" : "two more Drives"}.`);
  } else if (space.mirrored) {
    parts.push(`${space.name} is Mirrored, so everything ${volume.name} writes goes to two disks${more > 0 ? `, and is copied to ${more === 1 ? "a second Mirrored Drive" : "two more Mirrored Drives"}` : ""}, though the Service can make these files again.`);
  } else {
    parts.push(`${space.name} keeps ${space.copies} copies, so every file ${volume.name} writes is copied to ${more === 1 ? "a second Drive" : "two more Drives"}, though the Service can make these files again.`);
  }
  if (scratch) parts.push(bare ? `${scratch.name}, the Scratch Space, cannot be given any.` : `${scratch.name}, the Scratch Space, has no protection.`);
  else parts.push("This Node has no Scratch Space: mark a Space with no protection as one on the Storage tab.");
  return parts.join(" ");
}
