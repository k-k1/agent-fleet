// What the deployment's pages report as not saved (the settings screen asks before it leaves such a
// page), as tenant/tenantUnsaved.dom.test.tsx has it for the tenant's. Each case changes every field of
// a form by itself and puts it back, so a field added to one of them without being reported fails here.
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const LAN = { available: true, source: "panel", panel_url: "http://192.0.2.1:8188", url: "http://192.0.2.1:8188", panel_key_set: true };
const ENGINE = { key: "image", api: "images", mode: "ondemand", idle_secs: 600, idle_min_secs: 60, negative_always: "text", negative_max: 500, state: "stopped" };
const stored: Record<string, unknown> = {
  "api/admin/brand": { color: "teal", hex: "#149ba7", label: "PRD", name: "", source: "admin", env: { color: "", label: "" }, presets: [{ name: "teal", hex: "#149ba7" }, { name: "red", hex: "#bb2222" }], max_label: 16 },
  "api/admin/mcp-oauth/trusted-hosts": { hosts: ["a.example.com", "b.example.com"], source: "admin", fallback: [], fallback_source: "default", served: true },
  "api/admin/tts": { mode: "off", managed: false, dict: "AF = agent fleet" },
  "api/admin/engines": { engines: [ENGINE], super_admin: true, comfy_lan: LAN },
};
/** From a save on, no read is answered: the page has the answer of the save alone. */
let mute = false;
let refuse = false;
const answer = (path: string): unknown => stored[path] ?? (/token$/.test(path) ? { available: true, configured: false } : {});
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: (path: string) => (mute ? new Promise(() => {}) : Promise.resolve(answer(path))),
  apiJSON: (path: string, _method: string, body: { label?: string; panel_url?: string; url?: string; idle_secs?: number } = {}) => {
    if (refuse) return Promise.resolve({ error: { code: "bad_request", message: "no" } });
    mute = true;
    const now = answer(path) as object;
    if (path.endsWith("/issue-token")) return Promise.resolve({ token: "afw_x", tenant: "acme", user_key: "ann" });
    if (path === "api/admin/brand") return Promise.resolve({ ...now, ...body, label: body.label!.trim() });
    if (path.endsWith("/negative")) return Promise.resolve({ ...ENGINE, negative_always: (body as { negative: string }).negative });
    if (body.url !== undefined) return Promise.resolve({ ...LAN, panel_url: body.url });
    return Promise.resolve({ ...now, ...body });
  },
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../chat/ttsDict.ts", () => ({ setTenantDict: () => {} }));

const { DirtyScope } = await import("../parts/dirtyScope.tsx");
const { NewTenant } = await import("./adminTenants.tsx");
const { BrandAdminView } = await import("./adminBrand.tsx");
const { EgressView } = await import("./adminEgress.tsx");
const { McpTrustedHostsView } = await import("./adminMcpTrusted.tsx");
const { TtsAdminView } = await import("./adminTts.tsx");
const { EnginesAdminView } = await import("./adminEngines.tsx");
const { CivitaiTokenPanel, HfTokenPanel } = await import("./adminEngineTokens.tsx");
const { EngineIssueTokenPanel } = await import("./adminEngineIssueToken.tsx");
const { clearCatalogMemory } = await import("./catalogMemory.ts");

let root: Root;
let host: HTMLDivElement;
let dirty = false;
const onChange = (d: boolean) => {
  dirty = d;
};
const none = () => {};
const settle = () => act(async () => void (await new Promise((r) => setTimeout(r, 0))));
const draw = async (node: ReactNode) => {
  await act(async () => root.render(<DirtyScope onChange={onChange}>{node}</DirtyScope>));
  await settle();
};
type Field = HTMLInputElement | HTMLTextAreaElement;
/** What is typed in: the checkboxes and selects of these pages save at once. */
const fields = (within: string) => [...document.querySelectorAll<Field>(`${within} input:not([type="checkbox"]), ${within} textarea`)];
const set = (el: Field, value: string) =>
  act(async () => {
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
const click = async (el: Element | null | undefined) => {
  await act(async () => (el as HTMLElement).click());
  await settle();
};

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  dirty = mute = refuse = false;
  clearCatalogMemory();
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const item = (id: string) => `[data-settings-item="deployment.${id}"]`;
// [form, how many fields it has, what draws it, where they are]
const forms: [string, number, ReactNode, string][] = [
  ["a new tenant", 2, <NewTenant onCreated={none} onCancel={none} />, "form"],
  ["the label", 1, <BrandAdminView />, item("brand.label")],
  ["an entry of the allowlist", 2, <EgressView />, ".egress-add"],
  ["the trusted hosts", 1, <McpTrustedHostsView />, item("mcp-trusted.hosts")],
  ["the dictionary", 1, <TtsAdminView />, item("tts.dictionary")],
  ["when an engine stops", 1, <EnginesAdminView />, item("engines.idle")],
  ["what an engine leaves out", 1, <EnginesAdminView />, item("engines.negative")],
  ["the ComfyUI of the LAN", 2, <EnginesAdminView />, item("engines.lan")],
  ["whose token to show", 2, <EngineIssueTokenPanel />, item("engines.borrowing-token")],
  ["the Hugging Face token", 1, <HfTokenPanel />, item("engine-tokens.huggingface")],
  ["the Civitai token", 1, <CivitaiTokenPanel />, item("engine-tokens.civitai")],
];
const form = (name: string) => forms.find(([n]) => n === name)!;
const other = (el: Field) => (el.type === "number" ? String(Number(el.value) + 1) : el.value + "x");

/** Changes each field by itself and puts it back. */
async function eachField(within: string, count: number) {
  expect([fields(within).length, dirty]).toEqual([count, false]);
  for (let i = 0; i < count; i++) {
    const was = fields(within)[i].value;
    await set(fields(within)[i], other(fields(within)[i]));
    expect([i, dirty]).toEqual([i, true]);
    await set(fields(within)[i], was);
    expect([i, dirty]).toEqual([i, false]);
  }
}

describe("a field that was changed is not saved", () => {
  it.each(forms)("%s", async (_form, count, node, within) => {
    await draw(node);
    await eachField(within, count);
  });

  it("the TCP form of the allowlist, also while the other form shows", async () => {
    await draw(<EgressView />);
    const kind = (i: number) => click(document.querySelectorAll(".egress-add .seg-btn")[i]);
    await kind(1);
    await eachField(".egress-add", 3);
    await set(fields(".egress-add")[0], "db.example.com");
    await kind(0);
    expect(dirty).toBe(true);
  });

  it("the colour", async () => {
    await draw(<BrandAdminView />);
    const swatch = (name: string) => click(document.querySelector(`.swatch[title="${name}"]`));
    await swatch("red");
    expect(dirty).toBe(true);
    await swatch("teal");
    expect(dirty).toBe(false);
  });

  // A browser reads "" from a number field that holds "1e".
  it("an unfinished number", async () => {
    const [, , node, within] = form("when an engine stops");
    await draw(node);
    await set(fields(within)[0], "");
    expect(dirty).toBe(true);
  });
});

describe("what a save would not change is not unsaved", () => {
  it.each([
    ["a new tenant", 0, "  "],
    ["the label", 0, "PRD "],
    ["an entry of the allowlist", 0, " "],
    ["the trusted hosts", 0, "a.example.com,  b.example.com\n"],
    ["when an engine stops", 0, "010"],
    ["what an engine leaves out", 0, "text "],
    ["the ComfyUI of the LAN", 0, "http://192.0.2.1:8188 "],
    ["the ComfyUI of the LAN", 1, " "],
    ["whose token to show", 0, " "],
    ["the Hugging Face token", 0, " "],
  ])("%s: field %s, typed as '%s'", async (name, at, text) => {
    const [, , node, within] = form(name);
    await draw(node);
    await set(fields(within)[at], text);
    expect(dirty).toBe(false);
  });
});

describe("after a save", () => {
  // Two of the forms have their buttons beside the setting, not in it.
  const button = (within: string, name: string) =>
    [...(["the label", "the trusted hosts"].includes(name) ? document : document.querySelector(within)!).querySelectorAll<HTMLButtonElement>("button:not(.swatch):not([title])")].find((b) => !b.disabled);
  it.each(["the label", "the trusted hosts", "the dictionary", "when an engine stops", "what an engine leaves out", "the ComfyUI of the LAN", "whose token to show", "the Hugging Face token", "the Civitai token"])(
    "%s has nothing unsaved, before anything is read again, and still has when it was refused",
    async (name) => {
      const [, count, node, within] = form(name);
      await draw(node);
      for (let i = 0; i < count; i++) await set(fields(within)[i], other(fields(within)[i]));
      refuse = true;
      await click(button(within, name));
      expect([mute, dirty]).toEqual([false, true]);
      refuse = false;
      await click(button(within, name));
      expect([mute, dirty]).toEqual([true, false]);
      await set(fields(within)[0], other(fields(within)[0]));
      expect(dirty).toBe(true);
    },
  );
});
