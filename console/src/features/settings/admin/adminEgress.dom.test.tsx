// The Admin Egress allowlist (control-plane/internal/egresssrv/api.go AllowlistList). The CP's own hosts arrive
// as `builtin`: always admitted by the served policy, so they are listed without a Retire button.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const apiJSON = vi.fn();
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
}));

import { t } from "../../../lib/i18n/index.ts";
import { EgressView } from "./adminEgress.tsx";

let root: Root | null = null;
let host: HTMLDivElement | null = null;

function serve(allowlist: Record<string, unknown>, kinds?: unknown, verdict?: { allowed: boolean; proposed?: boolean } | "fail") {
  api.mockImplementation(async (path: string) => {
    if (path.startsWith("api/admin/egress/allowlist")) return allowlist;
    if (path.startsWith("api/agents/kinds")) return kinds ?? {};
    if (path.startsWith("api/egress/check")) {
      if (verdict === "fail") throw new Error("down");
      const h = "storage.googleapis.com";
      return {
        configured: true,
        mode: "enforce",
        enforce: true,
        hosts: verdict ? { [h]: { host: h, allowed: verdict.allowed, proposed: !!verdict.proposed } } : {},
      };
    }
    return { egress: [], days: 7, mode: "enforce", enforce: true };
  });
}

// A GET /agents/kinds answer the Agent vouches for (policyConfirmed), listing the enabled kinds.
const kindsAnswer = (...names: string[]) => ({
  kinds: names.map((kind) => ({ kind })),
  access: { policyConfirmed: true },
});

async function mount() {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<EgressView />);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const rows = () => [...host!.querySelectorAll<HTMLElement>(".adm-allow-row")];

beforeEach(() => {
  api.mockReset();
  apiJSON.mockReset();
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

describe("EgressView allowlist", () => {
  it("lists the CP's own hosts as built-in, with no Retire button", async () => {
    serve({
      allowlist: [{ id: "a1", entry: "extra.example.org", state: "active", reason: "", added_by: "admin" }],
      defaults: ["github.com"],
      builtin: ["console.example.test"],
    });
    await mount();
    const [cp, added] = rows();
    expect(cp.textContent).toContain("console.example.test");
    expect(cp.textContent).toContain(t("admin.egress_builtin"));
    expect(cp.querySelector("button")).toBeNull();
    expect(added.textContent).toContain("extra.example.org");
    expect(added.querySelector("button")?.textContent).toBe(t("admin.retire"));
  });

  it("marks an active row the CP will not ship, with its reason, apart from a normal one", async () => {
    serve({
      allowlist: [
        { id: "a1", entry: "tcp:10.0.0.5:2222", state: "active", reason: "old", added_by: "admin", invalid_reason: "\"10.0.0.5\" is a private address" },
        { id: "a2", entry: "tcp:203.0.113.7:2222", state: "active", reason: "fine", added_by: "admin" },
      ],
      defaults: [],
      builtin: [],
    });
    await mount();
    const [bad, ok] = rows();
    expect(bad.classList.contains("adm-allow-invalid")).toBe(true);
    expect(bad.textContent).toContain(t("admin.egress_invalid_row"));
    expect(bad.querySelector(".egress-invalid")?.getAttribute("title")).toContain("private address");
    expect(bad.querySelector("button")?.textContent).toBe(t("admin.retire"));
    expect(ok.classList.contains("adm-allow-invalid")).toBe(false);
    expect(ok.querySelector(".egress-invalid")).toBeNull();
    expect(ok.textContent).toContain("fine");
  });

  it("shows the no-entries note next to the built-in rows, and copes with builtin: null", async () => {
    serve({ allowlist: [], defaults: [], builtin: null });
    await mount();
    expect(rows()).toHaveLength(0);
    expect(host!.textContent).toContain(t("admin.egress_no_entries"));
  });
});

// TCP passthrough entries (ADR 0122, addendum 2026-11-05).
describe("EgressView TCP entries", () => {
  const input = (label: string) => host!.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`)!;
  const type = async (el: HTMLInputElement, v: string) => {
    const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      set.call(el, v);
      el.dispatchEvent(new Event("input", { bubbles: true }));
    });
  };
  const tcpTab = async () => {
    const b = [...host!.querySelectorAll<HTMLButtonElement>(".egress-add .seg-btn")].find(
      (x) => x.textContent === t("admin.egress_kind_tcp"),
    )!;
    await act(async () => b.click());
  };
  const submit = () => host!.querySelector<HTMLButtonElement>('.egress-add button[type="submit"]')!;

  it("lists a tcp entry as host:ports with a tag, and a host entry unchanged", async () => {
    serve({
      allowlist: [
        { id: "a1", entry: "tcp:db.example.com:11000-11999", state: "active", reason: "", added_by: "admin" },
        { id: "a2", entry: "extra.example.org", state: "active", reason: "", added_by: "admin" },
      ],
      builtin: [],
    });
    await mount();
    const [tcp, plain] = rows();
    expect(tcp.querySelector(".egress-tcp-tag")?.textContent).toBe(t("admin.egress_tcp_tag"));
    expect(tcp.textContent).toContain("db.example.com:11000-11999");
    expect(tcp.querySelector(".as-name")?.getAttribute("title")).toBe("tcp:db.example.com:11000-11999");
    expect(plain.querySelector(".egress-tcp-tag")).toBeNull();
  });

  it("flags a proposed tcp entry as opening non-HTTP access, and not a proposed host", async () => {
    serve({
      allowlist: [
        { id: "p1", entry: "tcp:git.example.com:22", state: "proposed", reason: "ssh git", added_by: "member" },
        { id: "p2", entry: "api.example.org", state: "proposed", reason: "", added_by: "member" },
      ],
      builtin: [],
    });
    await mount();
    const flags = [...host!.querySelectorAll(".egress-tcp-flag")];
    expect(flags).toHaveLength(1);
    expect(flags[0].textContent).toBe(t("admin.egress_tcp_flag", { host: "git.example.com", ports: "22" }));
  });

  it("posts the canonical tcp entry from the TCP form", async () => {
    serve({ allowlist: [], builtin: [] });
    apiJSON.mockResolvedValue({ id: "n1" });
    await mount();
    await tcpTab();
    expect(submit().disabled).toBe(true);
    await type(input(t("admin.egress_tcp_host_ph")), " Git.Example.com. ");
    await type(input(t("admin.egress_tcp_ports_ph")), "22");
    expect(host!.querySelector(".egress-tcp-err")).toBeNull();
    expect(submit().disabled).toBe(false);
    await act(async () => submit().click());
    expect(apiJSON).toHaveBeenCalledWith("api/admin/egress/allowlist", "POST", { entry: "tcp:git.example.com:22", reason: "" });
  });

  it("explains an invalid destination with the CP's rule and does not send it", async () => {
    serve({ allowlist: [], builtin: [] });
    await mount();
    await tcpTab();
    await type(input(t("admin.egress_tcp_host_ph")), "db.example.com");
    await type(input(t("admin.egress_tcp_ports_ph")), "400-500");
    expect(host!.querySelector(".egress-tcp-err")?.textContent).toBe(t("admin.egress_tcp_err_refused", { port: 443 }));
    expect(submit().disabled).toBe(true);
    await type(input(t("admin.egress_tcp_ports_ph")), "1-5000");
    expect(host!.querySelector(".egress-tcp-err")?.textContent).toBe(t("admin.egress_tcp_err_width", { n: 2048 }));
    await type(input(t("admin.egress_tcp_host_ph")), "*.example.com");
    await type(input(t("admin.egress_tcp_ports_ph")), "22");
    expect(host!.querySelector(".egress-tcp-err")?.textContent).toBe(t("admin.egress_tcp_err_host"));
    expect(apiJSON).not.toHaveBeenCalled();
  });

  it("shows the CP's refusal when the add fails", async () => {
    serve({ allowlist: [], builtin: [] });
    apiJSON.mockResolvedValue({ error: "entry_invalid" });
    await mount();
    await tcpTab();
    await type(input(t("admin.egress_tcp_host_ph")), "git.example.com");
    await type(input(t("admin.egress_tcp_ports_ph")), "22");
    await act(async () => submit().click());
    expect(host!.querySelector(".egress-add-err")?.textContent).toContain(t("admin.egress_add_failed", { msg: "" }).replace(/\s*$/, ""));
  });
});

describe("EgressView suggestion", () => {
  const suggest = () => host!.querySelector('[data-testid="egress-suggest"]');
  const empty = { allowlist: [], defaults: [], builtin: [] };
  const flush = () => act(async () => { await Promise.resolve(); });

  it("suggests storage.googleapis.com while Antigravity is enabled and the policy refuses it", async () => {
    serve(empty, kindsAnswer("claude", "agy"), { allowed: false });
    await mount();
    expect(suggest()?.textContent).toContain("storage.googleapis.com");
  });

  it("stays away when Antigravity is off, the policy admits the host, a request is pending, or there is no verdict", async () => {
    for (const [kinds, verdict] of [
      [kindsAnswer("claude"), { allowed: false }],
      [undefined, { allowed: false }],
      [kindsAnswer("agy"), { allowed: true }],
      [kindsAnswer("agy"), { allowed: false, proposed: true }],
      [kindsAnswer("agy"), "fail"],
    ] as const) {
      serve(empty, kinds, verdict);
      await mount();
      expect(suggest()).toBeNull();
      act(() => root?.unmount());
      host?.remove();
    }
  });

  it("Add posts the entry, disables itself meanwhile, and the suggestion goes once the policy admits the host", async () => {
    let admitted = false;
    let release: (v: unknown) => void = () => {};
    api.mockImplementation(async (path: string) => {
      if (path.startsWith("api/admin/egress/allowlist")) return empty;
      if (path.startsWith("api/agents/kinds")) return kindsAnswer("agy");
      if (path.startsWith("api/egress/check")) {
        const h = "storage.googleapis.com";
        return { configured: true, mode: "enforce", enforce: true, hosts: { [h]: { host: h, allowed: admitted, proposed: false } } };
      }
      return { egress: [], days: 7, mode: "enforce", enforce: true };
    });
    apiJSON.mockImplementation(() => new Promise((res) => { release = res; }));
    await mount();
    const add = suggest()!.querySelector("button")!;
    await act(async () => { add.click(); });
    expect(apiJSON).toHaveBeenCalledWith("api/admin/egress/allowlist", "POST", expect.objectContaining({ entry: "storage.googleapis.com" }));
    expect(add.disabled).toBe(true);
    admitted = true;
    await act(async () => { release({ ok: true }); await Promise.resolve(); });
    await flush();
    await flush();
    expect(suggest()).toBeNull();
  });

  it("a lost answer shows an error, and the error outlives the suggestion when the outage lasts", async () => {
    serve(empty, kindsAnswer("agy"), { allowed: false });
    apiJSON.mockRejectedValue(new Error("network"));
    await mount();
    serve(empty, kindsAnswer("agy"), "fail"); // the policy cannot be asked again either
    await act(async () => { suggest()!.querySelector("button")!.click(); });
    await flush();
    await flush();
    expect(suggest()).toBeNull();
    expect(host!.querySelector('[data-testid="egress-suggest-err"]')?.textContent).toContain(t("admin.load_error"));
  });

  it("a lost answer with the policy still refusing keeps the suggestion and the error", async () => {
    serve(empty, kindsAnswer("agy"), { allowed: false });
    apiJSON.mockRejectedValue(new Error("network"));
    await mount();
    await act(async () => { suggest()!.querySelector("button")!.click(); });
    await flush();
    await flush();
    expect(host!.querySelector('[data-testid="egress-suggest-err"]')).not.toBeNull();
    expect(suggest()!.querySelector("button")!.disabled).toBe(false);
  });

  it("cannot press Add again while the policy is still being asked after a successful POST", async () => {
    let checks = 0;
    let releaseCheck: (v: unknown) => void = () => {};
    const h = "storage.googleapis.com";
    api.mockImplementation(async (path: string) => {
      if (path.startsWith("api/admin/egress/allowlist")) return empty;
      if (path.startsWith("api/agents/kinds")) return kindsAnswer("agy");
      if (path.startsWith("api/egress/check")) {
        if (++checks === 1) return { configured: true, mode: "enforce", enforce: true, hosts: { [h]: { host: h, allowed: false, proposed: false } } };
        return new Promise((res) => { releaseCheck = res; }); // the re-check, held open
      }
      return { egress: [], days: 7, mode: "enforce", enforce: true };
    });
    apiJSON.mockResolvedValue({ ok: true });
    await mount();
    const add = suggest()!.querySelector("button")!;
    await act(async () => { add.click(); });
    await flush();
    await flush();
    // The POST landed and the stats and list are back; the policy answer is not.
    expect(apiJSON).toHaveBeenCalledTimes(1);
    expect(suggest()?.querySelector("button")?.disabled ?? true).toBe(true);
    await act(async () => { releaseCheck({ configured: true, mode: "enforce", enforce: true, hosts: { [h]: { host: h, allowed: true, proposed: false } } }); });
    await flush();
    expect(suggest()).toBeNull();
    expect(apiJSON).toHaveBeenCalledTimes(1);
  });

  it("holds the suggestion's Add, and only it, while the policy is being asked again", async () => {
    let checks = 0;
    let releaseCheck: (v: unknown) => void = () => {};
    const h = "storage.googleapis.com";
    const verdict = { configured: true, mode: "enforce", enforce: true, hosts: { [h]: { host: h, allowed: false, proposed: false } } };
    api.mockImplementation(async (path: string) => {
      if (path.startsWith("api/admin/egress/allowlist")) return empty;
      if (path.startsWith("api/agents/kinds")) return kindsAnswer("agy");
      if (path.startsWith("api/egress/check")) {
        if (++checks === 1) return verdict;
        return new Promise((res) => { releaseCheck = res; }); // the re-ask, held open
      }
      return { egress: [], days: 7, mode: "enforce", enforce: true };
    });
    await mount();
    expect(suggest()!.querySelector("button")!.disabled).toBe(false);
    // Anything that reloads the tab asks the policy again (here: the refresh button, as a manual
    // add of the same host would): the old verdict may already be out of date.
    await act(async () => { host!.querySelector<HTMLButtonElement>('button[title="' + t("admin.refresh") + '"]')!.click(); });
    await flush();
    await flush();
    expect(suggest()!.querySelector("button")!.disabled).toBe(true);
    const enforce = [...host!.querySelectorAll<HTMLButtonElement>(".seg-btn")].find((b) => b.textContent === "enforce")!;
    expect(enforce.disabled).toBe(false); // the rest of the tab is not held
    await act(async () => { releaseCheck(verdict); });
    await flush();
    expect(suggest()!.querySelector("button")!.disabled).toBe(false);
  });

  it("a slow catalogue does not hold the mode toggle", async () => {
    api.mockImplementation(async (path: string) => {
      if (path.startsWith("api/admin/egress/allowlist")) return empty;
      if (path.startsWith("api/agents/kinds")) return new Promise(() => {}); // the Agent never answers
      return { egress: [], days: 7, mode: "log-only", enforce: false };
    });
    apiJSON.mockResolvedValue({ ok: true });
    await mount();
    const enforce = [...host!.querySelectorAll<HTMLButtonElement>(".seg-btn")].find((b) => b.textContent === "enforce")!;
    await act(async () => { enforce.click(); });
    await flush();
    await flush();
    expect(apiJSON).toHaveBeenCalledWith("api/admin/egress/mode", "PUT", { enforce: true });
    expect(enforce.disabled).toBe(false);
  });

  it("asks again on the refresh button: enabling Antigravity shows the suggestion without reopening", async () => {
    serve(empty, kindsAnswer("claude"), { allowed: false });
    await mount();
    expect(suggest()).toBeNull();
    serve(empty, kindsAnswer("claude", "agy"), { allowed: false });
    await act(async () => { host!.querySelector<HTMLButtonElement>('button[title="' + t("admin.refresh") + '"]')!.click(); });
    await flush();
    await flush();
    expect(suggest()?.textContent).toContain("storage.googleapis.com");
  });
});
