// The `content` prop echoes the editor's own edits back. An echo that arrives late must not
// be written over newer text (it loses input and sends the cursor to offset 0), while a real
// replacement (discard, take remote) must still land.
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, useEffect, useLayoutEffect, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { EditorView } from "@codemirror/view";

vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  rel: (p: string) => p,
  getUser: () => "",
  getTenant: () => "",
}));

const { CodeEditor, replacementChange } = await import("./CodeEditor.tsx");
const { clearEditorSlotsForTests, useFileEditor } = await import("./useFileEditor.ts");
const { revisionOf } = await import("./buffer.ts");
type FileEditorIO = import("./useFileEditor.ts").FileEditorIO;

const type = (view: EditorView, text: string) => {
  const at = view.state.selection.main.head;
  view.dispatch({
    changes: { from: at, insert: text },
    selection: { anchor: at + text.length },
    userEvent: "input.type",
  });
};

const actEnv = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
let root: Root | null = null;

afterEach(async () => {
  actEnv.IS_REACT_ACT_ENVIRONMENT = true;
  await act(async () => root?.unmount());
  root = null;
  delete actEnv.IS_REACT_ACT_ENVIRONMENT;
  document.body.innerHTML = "";
  clearEditorSlotsForTests();
});

describe("CodeEditor content sync", () => {
  const seen: string[] = [];
  // Contents whose passive effects have run. The editor's own run before the host's.
  const settled: string[] = [];
  let onCommit: ((content: string) => void) | null = null;
  let setContent: (content: string) => void = () => {};

  function Host({ initial }: { initial: string }) {
    const [content, set] = useState(initial);
    setContent = set;
    useLayoutEffect(() => onCommit?.(content), [content]);
    useEffect(() => void settled.push(content), [content]);
    return (
      <CodeEditor
        path="repos/a.txt"
        content={content}
        wrap={false}
        onChange={(next) => {
          seen.push(next);
          set(next);
        }}
        onSave={() => {}}
        onValidationError={() => {}}
      />
    );
  }

  const mount = async (initial: string): Promise<EditorView> => {
    seen.length = 0;
    settled.length = 0;
    onCommit = null;
    actEnv.IS_REACT_ACT_ENVIRONMENT = true;
    const host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    await act(async () => root!.render(<Host initial={initial} />));
    return EditorView.findFromDOM(host.querySelector(".cm-editor") as HTMLElement)!;
  };

  it("keeps text typed between the commit of an earlier edit and that commit's passive effects", async () => {
    const view = await mount("one\ntwo\n");
    view.dispatch({ selection: { anchor: 7 } });
    // act() flushes passive effects together with the commit and hides the gap, so this runs on
    // the real scheduler. Outside any event the update has default priority, as it has for
    // Firefox's `text` event.
    actEnv.IS_REACT_ACT_ENVIRONMENT = false;
    onCommit = (content) => {
      if (content !== "one\ntwoa\n") return;
      onCommit = null;
      // A microtask of the commit: after its layout effects, before the scheduler's next task.
      queueMicrotask(() => type(view, "b"));
    };
    type(view, "a");
    await vi.waitFor(() => expect(settled).toContain("one\ntwoab\n"), { timeout: 4000 });

    expect(view.state.doc.toString()).toBe("one\ntwoab\n");
    expect(view.state.selection.main.head).toBe(9);
    expect(seen).toEqual(["one\ntwoa\n", "one\ntwoab\n"]);
  });

  it("applies a real replacement, back to an earlier text too, and keeps the cursor in place", async () => {
    const view = await mount("one\ntwo\nthree\n");
    view.dispatch({ selection: { anchor: 3 } });
    await act(async () => type(view, "x"));
    view.dispatch({ selection: { anchor: 12 } });

    await act(async () => setContent("one\ntwo\nthree\n"));

    expect(view.state.doc.toString()).toBe("one\ntwo\nthree\n");
    expect(view.state.selection.main.head).toBe(11);
  });
});

const base = "one\ntwo\n";
const remote = "one\nremote\n";
const saves: { content: string; baseRevision: string }[] = [];
let editor: ReturnType<typeof useFileEditor>;
const io: FileEditorIO = {
  load: async (path) => ({ path, content: remote, revision: revisionOf(remote) }) as Awaited<ReturnType<FileEditorIO["load"]>>,
  save: async (path, content, baseRevision) => {
    saves.push({ content, baseRevision });
    return { ok: true, path, revision: revisionOf(content) } as unknown as Awaited<ReturnType<FileEditorIO["save"]>>;
  },
};
const initial = { path: "repos/a.txt", content: base, revision: revisionOf(base) };

function Host() {
  editor = useFileEditor("p1", initial, io);
  return (
    <CodeEditor
      path={editor.model!.path}
      content={editor.model!.content}
      generation={editor.model!.bufferGeneration}
      externalEpoch={editor.model!.followEpoch}
      wrap={false}
      onChange={(next) => editor.edit(next)}
      onSave={() => {}}
      onValidationError={() => {}}
    />
  );
}

const mount = async (): Promise<EditorView> => {
  saves.length = 0;
  actEnv.IS_REACT_ACT_ENVIRONMENT = true;
  const host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () => root!.render(<Host />));
  // act() would commit before the next line of the test; the real scheduler does not.
  actEnv.IS_REACT_ACT_ENVIRONMENT = false;
  return EditorView.findFromDOM(host.querySelector(".cm-editor") as HTMLElement)!;
};

describe("a replaced model and the input right after it", () => {
  it("types into the followed text, so a save keeps the external change", async () => {
    const view = await mount();
    view.dispatch({ selection: { anchor: 7 } });

    await editor.applyProbeResult({ kind: "revision", revision: revisionOf(remote) } as Parameters<typeof editor.applyProbeResult>[0]);
    type(view, "b");
    await editor.save();

    expect(view.state.doc.toString()).toBe("one\nbremote\n");
    expect(saves).toEqual([{ content: "one\nbremote\n", baseRevision: revisionOf(remote) }]);
  });

  it("types into the text a discard went back to", async () => {
    const view = await mount();
    view.dispatch({ selection: { anchor: 3 } });
    type(view, "dropped");
    await vi.waitFor(() => expect(editor.model!.dirty).toBe(true), { timeout: 4000 });

    expect(await editor.discard()).toBe(true);
    type(view, "b");
    await editor.save();

    expect(saves).toEqual([{ content: "oneb\ntwo\n", baseRevision: revisionOf(base) }]);
  });
});

describe("an edit that React has not rendered yet", () => {
  // The test goes on right after typing: the editor holds the edit, the last commit does not.
  it("is dropped by a discard to the text of the last commit", async () => {
    const view = await mount();
    view.dispatch({ selection: { anchor: 3 } });
    type(view, "dropped");
    expect(editor.model!.dirty).toBe(false);

    expect(await editor.discard()).toBe(true);
    expect(view.state.doc.toString()).toBe(base);
    type(view, "b");
    await editor.save();

    expect(saves).toEqual([{ content: "oneb\ntwo\n", baseRevision: revisionOf(base) }]);
  });
});

describe("replacementChange", () => {
  it.each([
    ["insert", "ac", "abc", { from: 1, to: 1, insert: "b" }],
    ["delete", "abc", "ac", { from: 1, to: 2, insert: "" }],
    ["repeated text is not counted twice", "aa", "aaa", { from: 2, to: 2, insert: "a" }],
    ["emoji that share the high half", "x😀y", "x😁y", { from: 1, to: 3, insert: "😁" }],
    ["emoji that share the low half", "x😀y", "x\u{1FA00}y", { from: 1, to: 3, insert: "\u{1FA00}" }],
    ["everything", "abc", "", { from: 0, to: 3, insert: "" }],
  ])("%s", (_name, current, next, expected) => {
    expect(replacementChange(current, next)).toEqual(expected);
    expect(current.slice(0, expected.from) + expected.insert + current.slice(expected.to)).toBe(next);
  });

  it("is null for equal texts", () => {
    expect(replacementChange("same", "same")).toBeNull();
  });
});
