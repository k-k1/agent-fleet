// Which open document a new one reuses: a document that names a file (docUrl) is that file,
// whatever its title says; inline documents (plans) are still told apart by title.
import { describe, expect, it } from "vitest";
import * as ops from "./ops.ts";
import type { OpenTarget } from "./types.ts";

const doc = (docTitle: string, docUrl?: string): OpenTarget => ({
  content: { kind: "doc", docTitle, docContent: docUrl ? "" : "# x", ...(docUrl ? { docUrl } : {}) },
});
const docs = (l: ReturnType<typeof ops.freshTabbedLayout>) => ops.allViews(l).filter((v) => v.content.kind === "doc");

describe("doc pane identity", () => {
  it("opens the licences next to a plan that happens to carry the same title", () => {
    let l = ops.openInTab(ops.freshTabbedLayout(), doc("Third-party licences"));
    l = ops.openInTab(l, doc("Third-party licences", "third-party-licenses.md"));
    expect(docs(l)).toHaveLength(2);
  });

  it("does not let the licences pane swallow the plan opened after it", () => {
    let l = ops.openInTab(ops.freshTabbedLayout(), doc("Third-party licences", "third-party-licenses.md"));
    l = ops.openInTab(l, doc("Third-party licences"));
    expect(docs(l)).toHaveLength(2);
  });

  it("reuses the pane for the same file even when the title was translated", () => {
    let l = ops.openInTab(ops.freshTabbedLayout(), doc("Third-party licences", "third-party-licenses.md"));
    l = ops.openInTab(l, doc("サードパーティのライセンス", "third-party-licenses.md"));
    expect(docs(l)).toHaveLength(1);
  });

  it("keeps matching two inline documents by title", () => {
    let l = ops.openInTab(ops.freshTabbedLayout(), doc("plan"));
    l = ops.openInTab(l, doc("plan"));
    expect(docs(l)).toHaveLength(1);
    l = ops.openInTab(l, doc("other plan"));
    expect(docs(l)).toHaveLength(2);
  });
});
