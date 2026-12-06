// pathRefCandidate is the filter that decides which inline-code token is worth a
// directory listing. These cases pin the two failure modes that matter: a shell snippet
// that must NOT cost a request, and a real path (Japanese names, a worktree "@" directory,
// a line suffix, a trailing slash) that must survive to the existence check.
import { describe, it, expect } from "vitest";
import { fileUrlRef, pathRefCandidate, sessionWorkDir } from "./pathref.ts";

describe("pathRefCandidate", () => {
  it("accepts paths an agent actually cites", () => {
    expect(pathRefCandidate("docs/log/65-drawio-viewer.md")).toEqual({ ref: "docs/log/65-drawio-viewer.md" });
    expect(pathRefCandidate("94-freeze/辛口編集者レビュー/00_講評.md")).toEqual({
      ref: "94-freeze/辛口編集者レビュー/00_講評.md",
    });
    expect(pathRefCandidate("~/repos/agent-fleet@wip-sighxwi/AGENTS.md")).toEqual({
      ref: "~/repos/agent-fleet@wip-sighxwi/AGENTS.md",
    });
    expect(pathRefCandidate("/home/dev/repos/x/README.md")).toEqual({ ref: "/home/dev/repos/x/README.md" });
    expect(pathRefCandidate(".gitignore")).toEqual({ ref: ".gitignore" });
  });

  it("splits off the line:column an agent cites a source line with", () => {
    expect(pathRefCandidate("console/src/lib/filemeta.ts:73")).toEqual({
      ref: "console/src/lib/filemeta.ts",
      line: 73,
    });
    expect(pathRefCandidate("src/a.ts:12:5")).toEqual({ ref: "src/a.ts", line: 12, column: 5 });
    // Not a coordinate — a name that merely ends in digits keeps them.
    expect(pathRefCandidate("docs/log/65")).toEqual({ ref: "docs/log/65" });
  });

  it("keeps an escaped colon in the name and ignores absurd coordinates", () => {
    expect(fileUrlRef("file:///a/report%3A12")).toEqual({ ref: "/a/report:12" });
    expect(fileUrlRef("file:///a/b.ts#L" + "9".repeat(400))).toEqual({ ref: "/a/b.ts" });
  });
  it("hands over the whole name next to the line reading of an unescaped ':12'", () => {
    expect(fileUrlRef("file:///a/report:12")).toEqual({ ref: "/a/report", line: 12, whole: "/a/report:12" });
  });
  it("checks trailing whitespace after the slash is dropped, Unicode White_Space included", () => {
    expect(fileUrlRef("file:///a/dir%20/")).toBeNull();
    expect(fileUrlRef("file:///a/report%C2%85")).toBeNull();
  });
  it("falls back to the whole name when only the file-and-line reading is unusable", () => {
    expect(fileUrlRef("file:///home/dev/report%20:12")).toEqual({ ref: "/home/dev/report :12" });
  });
  it("drops a trailing slash so a directory resolves like any other path", () => {
    expect(pathRefCandidate("_act-parts/")).toEqual({ ref: "_act-parts" });
    expect(pathRefCandidate("docs/build/")).toEqual({ ref: "docs/build" });
  });

  it("trims surrounding whitespace but rejects a token with any inside", () => {
    expect(pathRefCandidate("  docs/README.md \n")).toEqual({ ref: "docs/README.md" });
    expect(pathRefCandidate("npm run build")).toBeNull();
    expect(pathRefCandidate("git -C ~/repos/x status")).toBeNull();
  });

  it("rejects commands and expressions that merely look path-ish", () => {
    expect(pathRefCandidate("rm -rf *.log")).toBeNull();
    expect(pathRefCandidate("src/**/*.ts")).toBeNull();
    expect(pathRefCandidate("--path=docs/a.md")).toBeNull();
    expect(pathRefCandidate("af_report(session=…)")).toBeNull();
    expect(pathRefCandidate("$HOME/.config")).toBeNull();
  });

  it("rejects bare words and version-shaped tokens (no slash, no real extension)", () => {
    expect(pathRefCandidate("develop")).toBeNull();
    expect(pathRefCandidate("MarkdownView")).toBeNull();
    expect(pathRefCandidate("1.2.3")).toBeNull();
    expect(pathRefCandidate("v0.14.2")).toBeNull();
  });

  it("rejects URLs, empties and tokens that name no file", () => {
    expect(pathRefCandidate("https://example.com/a.md")).toBeNull();
    expect(pathRefCandidate("//host/share/a.md")).toBeNull();
    expect(pathRefCandidate("")).toBeNull();
    expect(pathRefCandidate(null)).toBeNull();
    expect(pathRefCandidate("/")).toBeNull();
    expect(pathRefCandidate("../")).toBeNull();
    expect(pathRefCandidate("~")).toBeNull();
    expect(pathRefCandidate("~/")).toBeNull();
  });

  it("rejects an absurdly long token instead of resolving it", () => {
    expect(pathRefCandidate("a/".repeat(400) + "b.md")).toBeNull();
  });
});

describe("$AF_WORK_DIR", () => {
  const wd = sessionWorkDir("sukbq4s");

  it("expands the exact variable as the first segment, with a line suffix kept", () => {
    expect(wd).toBe("~/.af-work/sukbq4s");
    expect(pathRefCandidate("$AF_WORK_DIR/shots/x.png", wd)).toEqual({ ref: "~/.af-work/sukbq4s/shots/x.png" });
    expect(pathRefCandidate("$AF_WORK_DIR", wd)).toEqual({ ref: "~/.af-work/sukbq4s" });
    expect(pathRefCandidate("$AF_WORK_DIR/", wd)).toEqual({ ref: "~/.af-work/sukbq4s" });
    expect(pathRefCandidate("$AF_WORK_DIR/a.ts:7", wd)).toEqual({ ref: "~/.af-work/sukbq4s/a.ts", line: 7 });
  });

  it("stays plain without a session", () => {
    expect(pathRefCandidate("$AF_WORK_DIR/shots/x.png")).toBeNull();
    expect(pathRefCandidate("$AF_WORK_DIR", sessionWorkDir(""))).toBeNull();
  });

  it("is not general shell expansion", () => {
    expect(pathRefCandidate("$AF_WORK_DIRS/x.png", wd)).toBeNull();
    expect(pathRefCandidate("${AF_WORK_DIR}/x.png", wd)).toBeNull();
    expect(pathRefCandidate("a/$AF_WORK_DIR/x.png", wd)).toBeNull();
    expect(pathRefCandidate("$HOME/x.png", wd)).toBeNull();
    expect(pathRefCandidate("$AF_WORK_DIR/$X/y.png", wd)).toBeNull();
  });

  it("refuses a session name that is not one path segment", () => {
    expect(sessionWorkDir("a/b")).toBe("");
    expect(sessionWorkDir("..")).toBe("");
    expect(sessionWorkDir(undefined)).toBe("");
  });
});

describe("fileUrlRef", () => {
  it("reads the absolute path out of a file:// URL, decoding percent-escapes", () => {
    expect(fileUrlRef("file:///home/dev/repos/x/a.md")).toEqual({ ref: "/home/dev/repos/x/a.md" });
    expect(fileUrlRef("file:///home/dev/%E8%A8%98%E4%BA%8B/%E4%B8%8B.md")).toEqual({ ref: "/home/dev/記事/下.md" });
    expect(fileUrlRef("file://localhost/home/dev/a.md")).toEqual({ ref: "/home/dev/a.md" });
  });
  it("takes a line from #L12 / #L12C3 or a :12 suffix", () => {
    expect(fileUrlRef("file:///a/b.ts#L12")).toEqual({ ref: "/a/b.ts", line: 12 });
    expect(fileUrlRef("file:///a/b.ts#L12C3")).toEqual({ ref: "/a/b.ts", line: 12, column: 3 });
    expect(fileUrlRef("file:///a/b.ts:7:2")).toEqual({ ref: "/a/b.ts", line: 7, column: 2, whole: "/a/b.ts:7:2" });
  });
  it("keeps an escaped colon in the name and ignores absurd coordinates", () => {
    expect(fileUrlRef("file:///a/report%3A12")).toEqual({ ref: "/a/report:12" });
    expect(fileUrlRef("file:///a/b.ts#L" + "9".repeat(400))).toEqual({ ref: "/a/b.ts" });
  });
  it("drops a trailing slash (a directory)", () => {
    expect(fileUrlRef("file:///home/dev/repos/x/")).toEqual({ ref: "/home/dev/repos/x" });
  });
  it("rejects another machine's file, other schemes, and bad encoding", () => {
    expect(fileUrlRef("file://other-host/a.md")).toBeNull();
    expect(fileUrlRef("https://example.com/a.md")).toBeNull();
    expect(fileUrlRef("/home/dev/a.md")).toBeNull();
    expect(fileUrlRef("file:///a/%E0%A4%A.md")).toBeNull();
    expect(fileUrlRef("file:///a/b%00c")).toBeNull();
    expect(fileUrlRef("file:///")).toBeNull();
    expect(fileUrlRef("file:///C:/Users/a.md")).toBeNull();
    expect(fileUrlRef("file:////server/share/a.md")).toBeNull();
    expect(fileUrlRef("file:///a/b%20")).toBeNull(); // the resolver would trim the name
    expect(fileUrlRef(null)).toBeNull();
  });
});
