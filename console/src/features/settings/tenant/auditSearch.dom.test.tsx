// The audit search goes to the server. A client-side filter over the loaded page answered
// "no matching logs" for an action older than the newest page, which reads as "never happened"
// (#5256). Pinned here: the typed text reaches the request, the rows are not narrowed locally,
// an empty answer for a term is plain "no match", and a cut-off answer says so.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
vi.mock("../../../core/api/client.ts", async () => {
  const { tMaybe } = await import("../../../lib/i18n/index.ts");
  return {
    api: (...args: unknown[]) => api(...args),
    apiJSON: () => Promise.resolve({}),
    rawJSON: () => Promise.resolve(new Response("")),
    errText: (e: { code?: string; message?: string }) => (e?.code ? tMaybe("err." + e.code) : undefined) ?? e?.message ?? "",
    rel: (p: string) => p,
  };
});

import { AuditView } from "./tenantOps.tsx";
import { setLocale } from "../../../lib/i18n/index.ts";

setLocale("ja"); // importing settings.ts resolves the jsdom browser language to en

let root: Root | null = null;
let host: HTMLDivElement | null = null;

const row = (id: string, action: string) => ({
  id, tenant: "acme", tenant_id: "t1", actor_kind: "system", actor_id: "", actor_email: "",
  action, target: "x", detail: "", http_status: 0, at: "2026-01-01T00:00:00Z",
});

async function mount(tenants: { slug: string; name: string }[] = []) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<AuditView tenants={tenants as never} isSuper />);
  });
}

// Types without waiting out the debounce.
async function typeNoWait(value: string) {
  const input = host!.querySelector<HTMLInputElement>(".as-search input")!;
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  await act(async () => {
    set.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

const NO_MATCH = "監査ログ全体";

async function type(value: string) {
  const input = host!.querySelector<HTMLInputElement>(".as-search input")!;
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  await act(async () => {
    set.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => {
    await vi.advanceTimersByTimeAsync(400);
  });
}

const paths = () => api.mock.calls.map((c) => String(c[0]));
const rowCount = () => host!.querySelectorAll(".adm-audit-row").length;

beforeEach(() => {
  vi.useFakeTimers();
  api.mockReset();
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.useRealTimers();
});

describe("audit search", () => {
  it("sends the typed text to the server and shows what it returns, unfiltered", async () => {
    api.mockImplementation((p: string) =>
      Promise.resolve(p.includes("q=") ? { audit: [row("old", "pool.slot_wedged_detected")] } : { audit: [row("new", "fs.write")] }),
    );
    await mount();
    expect(paths()).toEqual(["api/admin/audit"]);
    expect(rowCount()).toBe(1);

    await type("wedged");
    expect(paths().at(-1)).toBe("api/admin/audit?q=wedged");
    expect(rowCount()).toBe(1);
    expect(host!.textContent).toContain("pool.slot_wedged_detected");
  });

  it("does not hide server rows that the old local filter would have dropped", async () => {
    // e.g. the server matched on the actor's email, which this row's visible fields do not show.
    api.mockImplementation((p: string) => Promise.resolve({ audit: p.includes("q=") ? [row("m", "fs.write")] : [] }));
    await mount();
    await type("dana@example");
    expect(rowCount()).toBe(1);
  });

  it("answers an empty search as 'no match', not as an empty ledger", async () => {
    api.mockImplementation((p: string) => Promise.resolve({ audit: p.includes("q=") ? [] : [row("a", "fs.write")] }));
    await mount();
    const emptyLedger = (await import("../../../lib/i18n/index.ts")).tMaybe("admin.no_audit");
    await type("never.happened");
    expect(rowCount()).toBe(0);
    expect(host!.textContent).not.toContain(emptyLedger);
    expect(host!.textContent).toContain(NO_MATCH);
  });

  it("says the list was cut off when the server reports truncation", async () => {
    api.mockResolvedValue({ audit: [row("a", "fs.write"), row("b", "fs.write")], truncated: true, limit: 2 });
    await mount();
    const note = host!.querySelector(".audit-truncated");
    expect(note).not.toBeNull();
    expect(note!.textContent).toContain("2");
  });

  it("shows no cut-off note for a complete answer", async () => {
    api.mockResolvedValue({ audit: [row("a", "fs.write")], truncated: false, limit: 200 });
    await mount();
    expect(host!.querySelector(".audit-truncated")).toBeNull();
  });

  it("ignores a slow answer for text that was replaced since", async () => {
    let release!: (v: unknown) => void;
    api.mockImplementation((p: string) => {
      if (p.endsWith("q=slow")) return new Promise((r) => (release = r));
      return Promise.resolve({ audit: p.includes("q=fast") ? [row("fast", "fs.fast")] : [] });
    });
    await mount();
    await type("slow");
    await type("fast");
    await act(async () => release({ audit: [row("slow", "fs.slow")] }));
    expect(host!.textContent).toContain("fs.fast");
    expect(host!.textContent).not.toContain("fs.slow");
  });

  it("does not show the old answer under text that was typed after it", async () => {
    let release!: (v: unknown) => void;
    api.mockImplementation((p: string) => {
      if (p.endsWith("q=slow")) return new Promise((r) => (release = r));
      return Promise.resolve({ audit: [] });
    });
    await mount();
    await type("slow");
    // "fast" is typed, but its request has not started yet when slow's empty answer lands.
    await typeNoWait("fast");
    await act(async () => release({ audit: [] }));
    expect(host!.textContent).not.toContain(NO_MATCH);
    expect(host!.textContent).toContain("読み込み");
  });

  it("refresh searches for the text in the box at once, not the previous one", async () => {
    api.mockResolvedValue({ audit: [] });
    await mount();
    await type("old");
    await typeNoWait("new");
    await act(async () => {
      host!.querySelector<HTMLButtonElement>("button.ghost")!.click();
    });
    expect(paths().at(-1)).toBe("api/admin/audit?q=new");
  });

  it("switching tenant fetches once, with the text in the box", async () => {
    api.mockResolvedValue({ audit: [] });
    await mount([{ slug: "a", name: "A" }, { slug: "b", name: "B" }]);
    await typeNoWait("foo");
    const before = api.mock.calls.length;
    const sel = host!.querySelector<HTMLSelectElement>("select")!;
    const set = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!;
    await act(async () => {
      set.call(sel, "b");
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(400);
    });
    expect(paths().slice(before)).toEqual(["api/admin/audit?tenant=b&q=foo"]);
  });

  it("a failed search shows the error, never 'no match'", async () => {
    api.mockImplementation((p: string) =>
      Promise.resolve(p.includes("q=") ? { error: { code: "internal", message: "boom" } } : { audit: [row("a", "fs.write")] }),
    );
    await mount();
    await type("x");
    expect(host!.querySelector(".form-err")).not.toBeNull();
    expect(host!.textContent).not.toContain(NO_MATCH);
    expect(rowCount()).toBe(0);
  });

  it("a network failure shows the error, never 'no match'", async () => {
    api.mockImplementation((p: string) => (p.includes("q=") ? Promise.reject(new Error("offline")) : Promise.resolve({ audit: [] })));
    await mount();
    await type("x");
    expect(host!.querySelector(".form-err")).not.toBeNull();
    expect(host!.textContent).not.toContain(NO_MATCH);
  });

  it("uses the search wording for a cut-off search", async () => {
    api.mockImplementation((p: string) =>
      Promise.resolve({ audit: [row("a", "fs.write")], truncated: true, limit: 1 }),
    );
    await mount();
    const plain = host!.querySelector(".audit-truncated")!.textContent;
    await type("fs");
    const searched = host!.querySelector(".audit-truncated")!.textContent;
    expect(searched).not.toBe(plain);
    expect(searched).toContain("一致");
  });
});
