// An account switch empties the share list until it is read again. When the member's own shares are
// all the shared view holds, that leaves it empty: the dialog opened from it has to stay.
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { setTenant, setUser } from "../../core/api/client.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { ConfirmProvider } from "../../ui/ConfirmProvider.tsx";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { setLocale, t } from "../../lib/i18n/index.ts";
import { SharedSessionsSection } from "./SharedSessionsSection.tsx";
import { useMySharesStore } from "./store.ts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
setLocale("ja");

let root: Root;
let host: HTMLDivElement;
let account: string;
let replies: ((recipient: string) => void)[];
const share = (recipient: string) => ({ id: recipient, recipientUserKey: recipient, scope: { type: "session", key: "s1" }, permission: "ro" });
const json = (body: unknown) => Promise.resolve(new Response(JSON.stringify(body)));

beforeEach(() => {
  account = "a@x.com";
  replies = [];
  setTenant("a");
  setUser(account);
  useTenantStore.setState({ tenant: "a", whoami: { email: account } as never });
  vi.stubGlobal("fetch", (input: RequestInfo | URL) => {
    const url = String(input);
    if (url.includes("api/whoami")) return json({ email: account });
    if (url.includes("api/tenants")) return json({ tenants: [{ slug: "a" }] });
    if (url.endsWith("api/session-shares")) {
      return new Promise<Response>((resolve) =>
        replies.push((recipient) => resolve(new Response(JSON.stringify({ shares: [share(recipient)] })))),
      );
    }
    return json({});
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  setTenant(null);
  setUser(null);
});

const answer = async (recipient: string) => {
  await act(async () => {
    for (const reply of replies.splice(0)) reply(recipient);
  });
};
const button = (label: string) => {
  const found = [...document.querySelectorAll("button")].find(
    (b) => b.getAttribute("aria-label") === label || b.textContent === label,
  );
  if (!found) throw new Error("no button: " + label);
  return found;
};
const dialog = (cls: string) => document.querySelector("." + cls);

it("keeps the share dialog and the new share form open over an account switch", async () => {
  await act(async () =>
    root.render(
      <ToastProvider>
        <ConfirmProvider>
          <SharedSessionsSection />
        </ConfirmProvider>
      </ToastProvider>,
    ),
  );
  await answer("of-a");
  await act(async () => button(t("share.list_title")).click());
  await act(async () => button(t("share.new")).click());
  await answer("of-a");
  const form = dialog("share-create-modal");
  expect(form).not.toBeNull();

  account = "b@x.com";
  await act(async () => useTenantStore.getState().refreshWhoami());
  expect(useMySharesStore.getState().shares).toEqual([]); // the read is still out
  expect(dialog("share-list-modal")).not.toBeNull();
  expect(dialog("share-create-modal")).toBe(form); // the same node: not mounted anew

  await answer("of-b");
  expect(dialog("share-list-modal")?.textContent).toContain("of-b");
  expect(dialog("share-list-modal")?.textContent).not.toContain("of-a");
  expect(dialog("share-create-modal")).toBe(form);
});
