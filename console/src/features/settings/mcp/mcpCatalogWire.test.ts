// The catalog's pure rules: which results the list shows before "show all", the definition name an
// add suggests, the header values it sends, the notices a definition's row shows, and what an
// administrator may distribute and how a confirmation's reason reads.
import { describe, expect, it } from "vitest";
import { NAME_RE } from "./mcpWire.ts";
import type { McpServer } from "./mcpWire.ts";
import { catalogNotes, catalogServers, distributable, headerValues, maskValues, reasonParts, refusalProbe, shownEntries, shownRemotes, statusById, suggestDefName } from "./mcpCatalogWire.ts";
import type { CatalogEntry, CatalogRef, CatalogRefStatus, CatalogRemote, CatalogSearch } from "./mcpCatalogWire.ts";

const remote = (index: number, hidden: boolean): CatalogRemote => ({
  index, url: `https://r${index}.example/mcp`, hasVariables: false, badge: { kind: hidden ? "not-judged" : "official" }, hidden, addable: !hidden,
});
const entry = (name: string, remotes: CatalogRemote[]): CatalogEntry => ({ name, version: "1", status: "active", official: true, remotes });

describe("the list before and after show all", () => {
  const s: CatalogSearch = {
    query: "x", policy: "official", fetchedAt: "", truncated: false, hiddenCount: 3,
    entries: [entry("a", [remote(0, false), remote(1, true)]), entry("b", [remote(0, true), remote(1, true)]), entry("c", [])],
  };
  it("hides an entry whose every remote is hidden, and keeps one that lists none", () => {
    expect(shownEntries(s, false).map((e) => e.name)).toEqual(["a", "c"]);
    expect(shownEntries(s, true).map((e) => e.name)).toEqual(["a", "b", "c"]);
  });
  it("hides the hidden remotes of a shown entry", () => {
    expect(shownRemotes(s.entries[0], false).map((r) => r.index)).toEqual([0]);
    expect(shownRemotes(s.entries[0], true).map((r) => r.index)).toEqual([0, 1]);
  });
});

describe("suggestDefName", () => {
  it.each([
    ["com.notion/mcp", [], "notion-mcp"],
    ["io.github.github/github-mcp-server", [], "github-github-github-mcp-server"],
    ["app.linear/linear", ["linear"], "linear-linear"],
    ["com.notion/mcp", ["notion-mcp", "Notion-MCP-2"], "notion-mcp-3"],
    ["x/y", [], "x-y"],
    ["__/..", [], "mcp"],
  ])("%s with %j taken is %s", (name, taken, want) => {
    const got = suggestDefName(name, taken);
    expect(got).toBe(want);
    expect(NAME_RE.test(got)).toBe(true);
  });
  it("stays within the Agent's 48 characters", () => {
    const got = suggestDefName("com.example/" + "a".repeat(80), []);
    expect(got.length).toBeLessThanOrEqual(48);
    expect(NAME_RE.test(got)).toBe(true);
  });
});

describe("headerValues", () => {
  const declared = [
    { name: "X-Api-Key", isRequired: true, isSecret: true },
    { name: "X-Region", isRequired: false, isSecret: false },
  ];
  it("sends the declared headers only, trimmed, and names a required one left empty", () => {
    const m = (o: Record<string, string>) => new Map(Object.entries(o));
    expect(headerValues(declared, m({ "X-Api-Key": " k ", Other: "v" }))).toEqual({ headers: { "X-Api-Key": "k" }, missing: [] });
    expect(headerValues(declared, m({ "X-Region": "eu", "X-Api-Key": "  " }))).toEqual({ headers: { "X-Region": "eu" }, missing: ["X-Api-Key"] });
  });
  it("treats a declared name as data, even one an object inherits", () => {
    const odd = [
      { name: "constructor", isRequired: true, isSecret: false },
      { name: "toString", isRequired: false, isSecret: false },
      { name: "__proto__", isRequired: false, isSecret: false },
    ];
    expect(headerValues(odd, new Map())).toEqual({ headers: {}, missing: ["constructor"] });
    const got = headerValues(odd, new Map([["constructor", "c"], ["__proto__", "p"]]));
    expect(got.missing).toEqual([]);
    expect(Object.hasOwn(got.headers, "__proto__") && Object.hasOwn(got.headers, "constructor")).toBe(true);
    expect(JSON.parse(JSON.stringify(got.headers))).toEqual(JSON.parse('{"constructor":"c","__proto__":"p"}'));
  });
});

describe("maskValues", () => {
  it("masks every sent value in every string, keys and other values kept", () => {
    const r = { error: { code: "c", message: "got Bearer k-123", probe: { ok: false, toolCount: 2, tools: ["t-k-123"], detail: "k-123 k-123" } } };
    expect(maskValues(r, ["k-123", ""])).toEqual({ error: { code: "c", message: "got Bearer ***", probe: { ok: false, toolCount: 2, tools: ["t-***"], detail: "*** ***" } } });
    expect(maskValues(r, [])).toBe(r);
  });
});

describe("refusalProbe", () => {
  it("is the connection test an Agent refusal carries, and nothing for a refusal without one", () => {
    const probe = { ok: false, toolCount: 0, elapsedMs: 0, error: "x" };
    expect(refusalProbe({ error: { code: "catalog_probe_inconclusive", probe } })).toBe(probe);
    expect(refusalProbe({ error: { code: "mcp_catalog_policy" } })).toBeUndefined();
  });
});

describe("catalogNotes", () => {
  const ref: CatalogRef = { registry: "https://registry.modelcontextprotocol.io", name: "com.notion/mcp", version: "1.0.0", remoteIndex: 0, url: "https://mcp.notion.com/mcp" };
  const st = (over: Partial<CatalogRefStatus>): CatalogRefStatus => ({ id: "mcp-1", name: ref.name, version: ref.version, remoteIndex: 0, state: "checked", ...over });
  it("says nothing for a definition not from the catalog, and only the loss for a lost reference", () => {
    expect(catalogNotes(undefined, st({ status: "deleted" }))).toEqual([]);
    expect(catalogNotes({ ...ref, lost: true }, st({ status: "deleted" }))).toEqual([{ kind: "lost" }]);
  });
  it("puts the deletion and the issuer first, then the stale check and the newer version", () => {
    const got = catalogNotes(
      ref,
      st({ status: "deleted", statusMessage: "gone", issuer: "different-host", stale: true, checkedAt: "2026-12-01T00:00:00Z", newer: { version: "2.0.0", status: "active", change: "host" } }),
    );
    expect(got.map((n) => n.kind)).toEqual(["deleted", "issuer-differs", "stale", "newer"]);
    expect(got[0]).toEqual({ kind: "deleted", message: "gone" });
  });
  it("says why an untracked or other-registry definition is not checked, and nothing more", () => {
    expect(catalogNotes(ref, st({ state: "untracked", status: "deleted" }))).toEqual([{ kind: "untracked" }]);
    expect(catalogNotes(ref, st({ state: "other-registry" }))).toEqual([{ kind: "other-registry" }]);
  });
  it("keeps a status read before the rest of a pending check", () => {
    expect(catalogNotes(ref, st({ state: "pending", status: "missing" })).map((n) => n.kind)).toEqual(["pending", "missing"]);
  });
  it("says nothing of a current, active version", () => {
    expect(catalogNotes(ref, st({ status: "active", issuer: "same-host" }))).toEqual([]);
  });
});

describe("catalogServers", () => {
  it("is the member's own definitions with a reference", () => {
    const base = { transport: "http", enabled: true, targets: { assistant: false, session: true }, editable: true, ready: true } as const;
    const servers: McpServer[] = [
      { ...base, id: "a", name: "a", origin: "user", catalogRef: { registry: "r", name: "n", version: "v", remoteIndex: 0, url: "u" } },
      { ...base, id: "b", name: "b", origin: "user" },
      { ...base, id: "c", name: "c", origin: "tenant", catalogRef: { registry: "r", name: "n", version: "v", remoteIndex: 0, url: "u" } },
    ];
    expect(catalogServers(servers).map((s) => s.id)).toEqual(["a"]);
  });
});

describe("tenant distribution", () => {
  const remote = { hasVariables: false, headers: undefined, notAddable: undefined } as const;

  it("lets an administrator distribute a Warning or a policy refusal, never a deleted version, variables or headers", () => {
    expect(distributable({ status: "active" }, { ...remote, notAddable: "warning" })).toBe(true);
    expect(distributable({ status: "active" }, { ...remote, notAddable: "policy" })).toBe(true);
    expect(distributable({ status: "deprecated" }, remote)).toBe(true);
    expect(distributable({ status: "deleted" }, remote)).toBe(false);
    expect(distributable({ status: "active" }, { ...remote, notAddable: "deleted" })).toBe(false);
    expect(distributable({ status: "active" }, { ...remote, hasVariables: true })).toBe(false);
    expect(distributable({ status: "active" }, { ...remote, headers: [{ name: "X-Key", isRequired: true, isSecret: true }] })).toBe(false);
    expect(distributable({ status: "active" }, { ...remote, notAddable: "headers" })).toBe(false);
  });

  it("reads a confirmation's reason into its parts", () => {
    expect(reasonParts("third-party;issuer-host:auth.example.com,ab12;issuer-moved:a,1>b,2")).toEqual([
      { kind: "badge", badge: "third-party" },
      { kind: "issuer-host" },
      { kind: "issuer-moved" },
    ]);
    expect(reasonParts("warning:issuer,lookalike")).toEqual([{ kind: "warning", facts: ["issuer", "lookalike"] }]);
    expect(reasonParts("")).toEqual([]);
  });

  it("indexes the tenant status by definition id", () => {
    const m = statusById({ refs: [{ id: "a", name: "n", version: "1", remoteIndex: 0, state: "checked" }] });
    expect(m.get("a")?.state).toBe("checked");
    expect(statusById(null).size).toBe(0);
  });
});
