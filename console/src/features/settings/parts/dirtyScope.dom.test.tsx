// What counts as input not saved: the settings screen asks before it leaves a page that holds some.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const signIn = { id: "s1", name: "acme-sso", startUrl: "https://acme.awsapps.example/start", ssoRegion: "us-east-1" };
const profile = { id: "p1", label: "acme", name: "acme", startUrl: "https://acme.awsapps.example/start", ssoRegion: "us-east-1", accountId: "1", roleName: "Dev", region: "us-east-1", signIn: "acme-sso" };
let maxTtlDays = 365;
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: (path: string) => Promise.resolve(path === "api/ssm/profiles" ? [profile] : path === "api/ssm/sign-ins" ? [signIn] : path.startsWith("api/ssm/") ? [] : path === "api/pat" ? { tokens: [], max_ttl_days: maxTtlDays } : {}),
  apiJSON: () => Promise.resolve({}),
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => true }));

const { DirtyScope, useReportEdited } = await import("./dirtyScope.tsx");
const { IdentityFields } = await import("../connect/IdentityFields.tsx");
const { ForgeSection } = await import("../connect/ForgeCards.tsx");
const { TokensTab } = await import("../connect/TokensTab.tsx");
const { ProviderKeyCard } = await import("../credentials/ProviderKeyCard.tsx");
const { OpsTestCards } = await import("../../../test/OpsTestCards.tsx");
const { useWorkspaceStore } = await import("../../../core/store/workspace.ts");
const { AwsProfiles } = await import("../workspace/AwsProfiles.tsx");
const { setLocale } = await import("../../../lib/i18n/index.ts");

let root: Root;
let host: HTMLDivElement;
let dirty = false;
const onChange = (d: boolean) => {
  dirty = d;
};
const show = (node: React.ReactNode) => act(async () => root.render(<DirtyScope onChange={onChange}>{node}</DirtyScope>));
const button = (text: string) => [...host.querySelectorAll("button")].find((b) => b.textContent === text);
async function choose(select: HTMLSelectElement, value: string) {
  await act(async () => {
    select.value = value;
    select.dispatchEvent(new Event("change", { bubbles: true }));
  });
}
const click = (el: Element | null | undefined) => act(async () => (el as HTMLElement).click());
async function type(field: HTMLInputElement, text: string) {
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  await act(async () => {
    set.call(field, text);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  setLocale("en");
  dirty = false;
  maxTtlDays = 365;
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("useReportEdited", () => {
  const Form = ({ draft, saved }: { draft: unknown; saved?: unknown }) => (useReportEdited(draft, saved), null);

  it("compares with what the form opened with, or with what is saved", async () => {
    await show(<Form draft={["a"]} />);
    expect(dirty).toBe(false);
    await show(<Form draft={["b"]} />);
    expect(dirty).toBe(true);
    await show(<Form draft={["b"]} saved={["b"]} />);
    expect(dirty).toBe(false);
    await show(<Form draft={["a"]} saved={["b"]} />);
    expect(dirty).toBe(true);
    await show(null);
    expect(dirty).toBe(false);
  });
});

describe("a scope inside another", () => {
  it("reports on to it, and takes it back", async () => {
    const inner = vi.fn();
    const Editor = ({ draft }: { draft: string }) => (useReportEdited(draft, ""), null);
    const at = (draft: string) => show(<DirtyScope onChange={inner}><Editor draft={draft} /></DirtyScope>);
    await at("");
    expect(dirty).toBe(false);
    await at("x");
    expect([dirty, inner.mock.lastCall]).toEqual([true, [true]]);
    await at("");
    expect([dirty, inner.mock.lastCall]).toEqual([false, [false]]);
  });
});

describe("a form that was saved", () => {
  let save: () => void;
  const Form = ({ draft, stored }: { draft: string; stored: string }) => ((save = useReportEdited(draft, stored)), null);
  const at = async (draft: string, stored: string) => {
    await show(<Form draft={draft} stored={stored} />);
    return dirty;
  };

  it("is compared with what was sent until the stored values are read again", async () => {
    expect(await at("b", "a")).toBe(true);
    await act(async () => save());
    expect(dirty).toBe(false);
    expect(await at("c", "a")).toBe(true);
    expect(await at("a", "a")).toBe(true); // what is stored is "b" by now
    expect(await at("b", "a")).toBe(false);
    expect(await at("b", "b")).toBe(false);
    expect(await at("a", "b")).toBe(true);
    // Someone else set it back: what was sent then counts no more.
    expect(await at("a", "a")).toBe(false);
  });
});

describe("the forms", () => {
  it("a form that stays after its save is clean again", async () => {
    await show(<IdentityFields host="github.com" name0="Aoi" email0="aoi@example.test" />);
    expect(dirty).toBe(false);
    await type(host.querySelector("input")!, "Aoi T");
    expect(dirty).toBe(true);
    await click(host.querySelector("button"));
    expect(dirty).toBe(false);
  });

  it("an edit form opens clean, and is clean once it closes", async () => {
    await show(<AwsProfiles />);
    await click(host.querySelector(".ssm-edit:not(.ssm-signin-edit)"));
    const label = [...host.querySelectorAll<HTMLInputElement>("input")].find((i) => i.value === "acme")!;
    expect(dirty).toBe(false);
    await type(label, "acme-2");
    expect(dirty).toBe(true);
    await click(button("Cancel"));
    expect(dirty).toBe(false);
  });

  it("a profile's form that gave way to the sign-in's holds nothing", async () => {
    await show(<AwsProfiles />);
    await click(host.querySelector(".ssm-edit:not(.ssm-signin-edit)"));
    await click(host.querySelector(".ssm-signin-edit"));
    expect(host.querySelector(".ssm-signin-save")).toBeTruthy();
    expect(dirty).toBe(false);
    await click(button("Cancel"));
    expect(dirty).toBe(false);
  });

  it("a server's URL alone counts, until it is what the form opened with", async () => {
    await show(<ForgeSection conns={{}} reload={() => {}} />);
    for (const at of [0, 1]) {
      await click(host.querySelectorAll(".p-opt")[at]);
      const url = host.querySelector<HTMLInputElement>("input.cinput")!;
      const opened = url.value;
      expect(dirty).toBe(false);
      await type(url, "https://git.example.test");
      expect(dirty).toBe(true);
      await type(url, opened);
      expect(dirty).toBe(false);
      await click(button("Back"));
    }
  });

  it("a key's variable name or provider alone counts", async () => {
    const presets = [
      { id: "a", label: "A", env: "A_KEY", route: "a" },
      { id: "custom", label: "Custom", env: "", route: "custom" },
    ];
    // The providers the policy allows can arrive after the card.
    await show(<ProviderKeyCard id="other" name="Other" presets={[]} stored={[]} reload={() => {}} />);
    await show(<ProviderKeyCard id="other" name="Other" presets={presets} stored={[]} reload={() => {}} />);
    expect(dirty).toBe(false);
    await choose(host.querySelector("select")!, "custom");
    await choose(host.querySelector("select")!, "a");
    expect(dirty).toBe(false);
    await choose(host.querySelector("select")!, "custom");
    expect(dirty).toBe(true);
    await type(host.querySelector<HTMLInputElement>("input:not([type=password])")!, "MY_KEY");
    await type(host.querySelector<HTMLInputElement>("input[type=password]")!, "k");
    // The provider stays chosen after the save, and is no longer input.
    await click(host.querySelector(".flow button"));
    expect(host.querySelector("select")!.value).toBe("custom");
    expect(dirty).toBe(false);
    await type(host.querySelector<HTMLInputElement>("input:not([type=password])")!, "MY_KEY");
    expect(dirty).toBe(true);
  });

  it("a token's choices alone count, and not once it is issued with them", async () => {
    await show(<TokensTab />);
    const endpoint = [...host.querySelectorAll("select")].find((s) => s.value === "mcp")!;
    expect(dirty).toBe(false);
    await choose(endpoint, "memory");
    expect(dirty).toBe(true);
    await choose(endpoint, "mcp");
    expect(dirty).toBe(false);
    await choose(endpoint, "memory");
    await type(host.querySelector("input")!, "ci");
    await click(button("Issue token"));
    expect(endpoint.value).toBe("memory");
    expect(dirty).toBe(false);
  });

  it("a token's lifetime is compared as it shows, under a deployment's own cap", async () => {
    maxTtlDays = 60;
    await show(<TokensTab />);
    const ttl = [...host.querySelectorAll("select")].find((s) => s.value === "60")!;
    expect(dirty).toBe(false);
    await choose(ttl, "30");
    expect(dirty).toBe(true);
    await choose(ttl, "60");
    expect(dirty).toBe(false);
    await choose(ttl, "30");
    await type(host.querySelector("input")!, "ci");
    await click(button("Issue token"));
    expect(ttl.value).toBe("30");
    expect(dirty).toBe(false);
  });

  it("a choice beside an empty key or profile counts", async () => {
    useWorkspaceStore.setState({ state: "running" });
    await show(<OpsTestCards />);
    expect(dirty).toBe(false);
    const eu = host.querySelectorAll('[data-settings-item="ops.pagerduty.eu"] button');
    for (const [at, now] of [[0, true], [1, false]] as const) {
      await click(eu[at]);
      expect(dirty).toBe(now);
    }
    const endpoint = [...host.querySelectorAll("select")].find((s) => s.value === "us-east-1")!;
    await choose(endpoint, "eu-central-1");
    expect(dirty).toBe(true);
    await choose(endpoint, "us-east-1");
    expect(dirty).toBe(false);
  });
});
