// `?settings=<id>` in what an assistant answers (parts/mdSettingsLinks.ts): it opens that setting in
// place, under the setting's own name, for the settings an administrator has too; an id nobody knows
// is text, and nothing of it is live where it was not asked for.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const toast = () => {};
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));
const calls: string[] = [];
vi.mock("../../core/api/client.ts", async (importActual) => {
  const call = (path: string, x?: unknown) => {
    const method = typeof x === "string" ? x : (x as { method?: string } | undefined)?.method;
    if (method && method !== "GET") calls.push(`${method} ${path}`);
    return Promise.resolve({});
  };
  return { ...(await importActual<typeof import("../../core/api/client.ts")>()), api: call, apiJSON: call };
});

const { ChatMarkdown } = await import("../chat/parts/ChatMarkdown.tsx");
const { MarkdownView } = await import("./MarkdownView.tsx");
const { useSettingsUI } = await import("../settings/store.ts");

let host: HTMLDivElement;
let root: Root;
const ui = () => useSettingsUI.getState();
const answer = (source: string, streaming = false) => act(async () => root.render(<ChatMarkdown source={source} breaks settingsLinks streaming={streaming} />));
const links = () => [...host.querySelectorAll<HTMLAnchorElement>("a.md-settings-link")];
const click = (a: HTMLElement) => {
  const e = new MouseEvent("click", { bubbles: true, cancelable: true });
  act(() => void a.dispatchEvent(e));
  return e;
};

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  act(() => {
    ui().closeSettings();
    ui().closeTenantSettings();
    ui().closeAdmin();
  });
  host.remove();
});

describe("a setting in an assistant's answer", () => {
  it.each([false, true])("opens in place, under its own name (streaming: %s)", async (streaming) => {
    await answer("Go to [click me](?settings=display.theme).", streaming);
    expect(links().map((a) => a.textContent)).toEqual(["Theme"]);
    expect(links()[0].hasAttribute("href")).toBe(false);
    expect(click(links()[0]).defaultPrevented).toBe(true);
    expect(ui()).toMatchObject({ settingsOpen: true, settingsItem: { id: "display.theme" } });
    expect(calls).toEqual([]);
  });

  it("may be one of tenant settings, of the tenant it names, or of Admin", async () => {
    await answer("[a](?settings=tenant.network.addresses&tenant=sales) and [b](?settings=deployment.tts.engine) and [c](?settings=tenant.audit)");
    expect(links()).toHaveLength(3);
    click(links()[0]);
    expect(ui()).toMatchObject({ tenantOpen: true, orgItem: { id: "tenant.network.addresses", slug: "sales" } });
    act(() => ui().closeTenantSettings());
    click(links()[1]);
    expect(ui()).toMatchObject({ tenantOpen: false, adminOpen: true, orgItem: { id: "deployment.tts.engine" } });
    act(() => ui().closeAdmin());
    click(links()[2]);
    expect(ui()).toMatchObject({ tenantOpen: true, orgItem: { id: "tenant.audit" } });
    expect(calls).toEqual([]);
  });

  it("opens from the keyboard", async () => {
    await answer("[x](?settings=display.theme)");
    act(() => void links()[0].dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
    expect(ui().settingsItem?.id).toBe("display.theme");
  });

  it("is also known by the full URL of this Console, and of no other", async () => {
    await answer(`[x](${location.origin}/?settings=display.theme) [y](https://elsewhere.example/?settings=display.theme)`);
    expect(links()).toHaveLength(1);
    expect(host.querySelector('a[href^="https://elsewhere.example/"]')?.textContent).toBe("y");
  });

  it("is text where no setting has the id", async () => {
    await answer("[Turn **it** on](?settings=tenant.network.gone) or [this](?settings=nonsense)");
    expect(host.querySelectorAll("a")).toHaveLength(0);
    expect(host.textContent).toContain("Turn it on or this");
  });

  it("is not live in a document, or in what others wrote", async () => {
    await act(async () => root.render(<MarkdownView source="[x](?settings=display.theme)" />));
    expect(links()).toEqual([]);
    await act(async () => root.render(<ChatMarkdown source="[x](?settings=display.theme)" />));
    expect(links()).toEqual([]);
  });
});
