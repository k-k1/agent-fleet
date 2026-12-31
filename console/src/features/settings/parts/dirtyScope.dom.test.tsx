// What counts as input not saved: the settings screen asks before it leaves a page that holds some.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const profile = { id: "p1", label: "acme", name: "acme", startUrl: "https://acme.awsapps.example/start", ssoRegion: "us-east-1", accountId: "1", roleName: "Dev", region: "us-east-1", signIn: "" };
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: (path: string) => Promise.resolve(path === "api/ssm/profiles" ? [profile] : path.startsWith("api/ssm/") ? [] : {}),
  apiJSON: () => Promise.resolve({}),
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => true }));

const { DirtyScope, useReportEdited } = await import("./dirtyScope.tsx");
const { IdentityFields } = await import("../connect/IdentityFields.tsx");
const { SsmTab } = await import("../workspace/SsmTab.tsx");

let root: Root;
let host: HTMLDivElement;
let dirty = false;
const onChange = (d: boolean) => {
  dirty = d;
};
const show = (node: React.ReactNode) => act(async () => root.render(<DirtyScope onChange={onChange}>{node}</DirtyScope>));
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
  dirty = false;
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
    await show(<SsmTab />);
    await click(host.querySelector(".ssm-edit"));
    const label = [...host.querySelectorAll<HTMLInputElement>("input")].find((i) => i.value === "acme")!;
    expect(dirty).toBe(false);
    await type(label, "acme-2");
    expect(dirty).toBe(true);
    await click([...host.querySelectorAll("button")].find((b) => b.textContent === "Cancel"));
    expect(dirty).toBe(false);
  });
});
