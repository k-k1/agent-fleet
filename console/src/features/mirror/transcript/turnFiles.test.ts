// How the file chips at the end of a turn (docs/log/68 P1) are folded.
import { describe, it, expect } from "vitest";
import { changedTurnsByBlock, chipPart, comparedFiles, nextTurnChanges, turnFiles } from "./turnFiles.ts";
import { groupTurns } from "./model.ts";
import type { Part, Turn, TurnChange } from "./types.ts";

const tool = (over: Partial<Part>): Part => ({ kind: "tool", tool: "Edit", ...over });

describe("turnFiles", () => {
  it("ignores parts that edited nothing", () => {
    expect(
      turnFiles([
        { kind: "text", text: "やります" },
        tool({ tool: "Bash", info: "ls" }),
        tool({ tool: "Read", file: "" }),
      ]),
    ).toEqual([]);
  });

  it("folds repeated edits of one file into one chip, concatenating the diffs", () => {
    const got = turnFiles([
      tool({ file: "/r/a.ts", edits: [{ old: "1", new: "2" }] }),
      tool({ file: "/r/b.ts", edits: [{ old: "x", new: "y" }] }),
      tool({ file: "/r/a.ts", edits: [{ old: "3", new: "4" }] }),
    ]);
    expect(got.map((f) => f.name)).toEqual(["a.ts", "b.ts"]); // order of first touch
    expect(got[0].edits).toHaveLength(2);
  });

  it("still records a file with no diff body (a delete, or a kind that carries no diffs)", () => {
    const got = turnFiles([tool({ tool: "apply_patch", file: "/r/gone.ts", verb: "delete" })]);
    expect(got).toHaveLength(1);
    expect(got[0].verb).toBe("delete");
    expect(got[0].edits).toEqual([]);
  });

  it("takes the last call as what the file is now (written then deleted = deleted)", () => {
    const got = turnFiles([
      tool({ file: "/r/a.ts", verb: "add", edits: [{ old: "", new: "x" }] }),
      tool({ file: "/r/a.ts", verb: "delete" }),
    ]);
    expect(got[0].verb).toBe("delete");
  });

  it("shapes what a chip hands to the diff pane", () => {
    const [f] = turnFiles([tool({ tool: "Write", file: "/r/a.ts", edits: [{ old: "", new: "x" }] })]);
    expect(chipPart(f)).toEqual({ kind: "tool", tool: "Write", file: "/r/a.ts", edits: [{ old: "", new: "x" }] });
  });
});

const say = (role: string, idx: number, anchorId: string): Turn => ({ role, idx, anchorId, text: role + idx, parts: [{ kind: "text", text: role + idx }] });
const byId = (...changes: TurnChange[]) => new Map(changes.map((c) => [c.turn, c]));

describe("changedTurnsByBlock", () => {
  const t1: TurnChange = { turn: "t1", files: [{ path: "repos/r/gen.txt", verb: "add" }] };

  it("puts a turn split by a prompt sent into it on its last answer only", () => {
    const groups = groupTurns([say("user", 0, "t1"), say("assistant", 1, "t1"), say("user", 2, "t1"), say("assistant", 3, "t1"), say("user", 4, "t2")]);
    expect([...changedTurnsByBlock(groups, byId(t1))]).toEqual([[3, "t1"]]);
  });

  it("keeps every turn a block folded, not only the one it is named after", () => {
    const groups = groupTurns([say("user", 0, "t1"), say("assistant", 1, "t1"), say("assistant", 2, "t2")]);
    expect([...changedTurnsByBlock(groups, byId(t1, { turn: "t2" }))]).toEqual([[1, "t1 t2"]]);
  });

  it("shows nothing for a turn with no comparison or no answer in the window", () => {
    expect(changedTurnsByBlock(groupTurns([say("user", 0, "t1"), say("assistant", 1, "t0")]), byId(t1)).size).toBe(0);
  });
});

describe("comparedFiles", () => {
  const files = (...paths: string[]) => paths.map((path) => ({ path, verb: "edit" }));

  it("lists a file once across the turns of a block, as the newest left it", () => {
    const got = comparedFiles([{ turn: "t1", files: files("repos/r/a.ts") }, { turn: "t2", files: [{ path: "repos/r/a.ts", verb: "delete" }] }], [], "/h/repos/r");
    expect(got).toEqual([{ path: "repos/r/a.ts", name: "a.ts", verb: "delete" }]);
  });

  it("leaves out a file the block already has a chip for, written either way", () => {
    const edited = turnFiles([tool({ file: "/h/repos/r/a.ts" }), tool({ file: "b.ts" })]);
    const got = comparedFiles([{ turn: "t1", files: files("repos/r/a.ts", "repos/r/b.ts", "repos/r/sub/b.ts") }], edited, "/h/repos/r");
    expect(got.map((f) => f.path)).toEqual(["repos/r/sub/b.ts"]);
  });
});

describe("nextTurnChanges", () => {
  it("reads an older Agent's silence and a malformed row as none", () => {
    expect(nextTurnChanges([], undefined)).toEqual([]);
    expect(nextTurnChanges([], [null, {}, { turn: "t1", partial: true }])).toEqual([{ turn: "t1", partial: true }]);
  });

  it("keeps the held array when a poll repeats it, and drops it when the payload has none", () => {
    const held: TurnChange[] = [{ turn: "t1", files: [{ path: "repos/r/a.ts", verb: "edit" }] }];
    expect(nextTurnChanges(held, structuredClone(held))).toBe(held);
    expect(nextTurnChanges(held, [{ ...held[0], partial: true }])).not.toBe(held);
    expect(nextTurnChanges(held, undefined)).toEqual([]);
  });
});
