// turnFiles — which files THIS turn edited (docs/log/68 P1).
//
// The head's changed-files strip (「変更ファイル」) answers "what did this session change"; this
// answers "what did this reply change", which is the question a reader has while scrolling.
// Until now the only route to that was to expand a collapsed ToolRun and read tool
// traces, and edits to one file spread over several calls looked like several things.
//
// Folded per file so a turn that rewrites one file five times shows one chip.
import type { Group, Part, TurnChange } from "./types.ts";

export interface TurnFile {
  file: string; // the path as the agent wrote it (display + the diff pane's title)
  name: string; // basename
  tool: string; // the first tool that touched it, for the diff pane's header
  verb: string; // "" | "edit" | "add" | "delete"
  edits: NonNullable<Part["edits"]>;
}

const baseName = (p: string) => p.split("/").filter(Boolean).pop() || p;

/**
 * Collect the turn's edit-family parts, in the order the files were first touched.
 *
 * A part with a `file` but no `edits` still counts: that is how a delete arrives (codex's
 * patch header, cursor's Delete) and how kinds that carry no diff bodies report an edit.
 * The chip is then a coordinate without a diff — which is still more than the reader had.
 */
export function turnFiles(parts: Part[] | undefined): TurnFile[] {
  const order: string[] = [];
  const byFile = new Map<string, TurnFile>();
  for (const p of parts || []) {
    if (p.kind !== "tool" || !p.file) continue;
    let f = byFile.get(p.file);
    if (!f) {
      f = { file: p.file, name: baseName(p.file), tool: p.tool || "", verb: p.verb || "", edits: [] };
      byFile.set(p.file, f);
      order.push(p.file);
    }
    if (p.edits?.length) f.edits = [...f.edits, ...p.edits];
    // The last call is what the file IS now — a file written and then deleted is deleted.
    if (p.verb) f.verb = p.verb;
  }
  return order.map((k) => byFile.get(k)!);
}

/** The synthetic part a chip hands to the diff pane: one file's edits across the turn. */
export const chipPart = (f: TurnFile): Part => ({
  kind: "tool",
  tool: f.tool,
  file: f.file,
  edits: f.edits,
});

/** A file a turn changed that no edit call of it names (TurnChange). */
export interface ComparedFile {
  path: string; // browse-root relative, what the file view opens
  name: string;
  verb: string;
}

/**
 * For each block, the turns whose TurnChange it shows: the last answer block holding a row of
 * that turn. A prompt sent into a running turn splits it over several blocks, and the comparison
 * is of the whole turn. Joined into one string, so that a memoized block sees it unchanged.
 */
export function changedTurnsByBlock(groups: Group[], changes: ReadonlyMap<string, TurnChange> | undefined): Map<number, string> {
  const out = new Map<number, string>();
  if (!changes?.size) return out;
  const placed = new Set<string>();
  for (let i = groups.length - 1; i >= 0; i--) {
    if (groups[i].role === "user" || groups[i].compact) continue;
    const mine = (groups[i].anchors || []).filter((a) => changes.has(a) && !placed.has(a));
    for (const a of mine) placed.add(a);
    if (mine.length) out.set(i, mine.join(" "));
  }
  return out;
}

/**
 * The files to show for those turns, each once. The Agent leaves out what the SAME turn's edits
 * name; a block can hold two turns, so what its own chips already show is left out here too.
 */
export function comparedFiles(changes: TurnChange[], edited: TurnFile[], cwd: string): ComparedFile[] {
  const named = edited.map((f) => (f.file.startsWith("/") ? f.file : cwd + "/" + f.file));
  const byPath = new Map<string, ComparedFile>();
  for (const c of changes)
    for (const f of c.files || []) {
      if (named.some((n) => n === f.path || n.endsWith("/" + f.path))) continue;
      byPath.set(f.path, { path: f.path, name: baseName(f.path), verb: f.verb });
    }
  return [...byPath.values()];
}

/**
 * The well-formed entries of a `turnChanges` payload, or `prev` itself when they say the same:
 * every block reads them through caps, so a new array repaints the whole transcript.
 */
export function nextTurnChanges(prev: TurnChange[], v: unknown): TurnChange[] {
  const next = (Array.isArray(v) ? v : []).filter(
    (c): c is TurnChange => !!c && typeof c === "object" && typeof (c as TurnChange).turn === "string",
  );
  return JSON.stringify(prev) === JSON.stringify(next) ? prev : next;
}
