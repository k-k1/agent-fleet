// A stored doc pane may name a file to fetch (docUrl). The layout blob is untrusted, so only a bare
// file name at the Console's root may survive validation.
import { describe, expect, it } from "vitest";
import { validateStoredContent } from "./migrate.ts";

const doc = (docUrl: unknown) => validateStoredContent({ kind: "doc", docTitle: "t", docContent: "", docUrl });

describe("doc pane docUrl", () => {
  it("keeps a plain file name", () => {
    expect(doc("third-party-licenses.md")).toEqual({
      kind: "doc",
      docTitle: "t",
      docContent: "",
      docUrl: "third-party-licenses.md",
    });
  });

  it.each([
    "https://evil.example/x.md",
    "//evil.example/x.md",
    "/api/secrets",
    "../x.md",
    "a/b.md",
    "..",
    "x..md",
    "javascript:alert(1)",
    "x.md?q=1",
    "",
    42,
  ])("drops %j", (v) => {
    expect(doc(v)).toEqual({ kind: "doc", docTitle: "t", docContent: "" });
  });
});
