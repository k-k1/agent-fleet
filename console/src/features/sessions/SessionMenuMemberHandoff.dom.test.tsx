// "Hand off to a member" in the session menu (#2651 / #2499): gated on a transcript kind, a live
// folder and a reachable Agent, so it never opens a dialog the CP would refuse; and it opens the offer dialog for THIS session with no proposal behind it.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../gallery/open.ts", () => ({ openGallery: () => {} }));
vi.mock("./open.ts", () => ({
  openSessionFromList: () => true,
  openSessionChat: () => {},
  openSessionChatSplit: () => {},
  openSessionTerminal: () => {},
}));
vi.mock("./useSessionActions.tsx", () => ({
  useSessionActions: () => new Proxy({}, { get: () => async () => {} }),
}));
vi.mock("../sharing/HandoffOfferModal.tsx", () => ({
  HandoffOfferModal: (p: { session: string; initialPrompt: string }) => (
    <div data-testid="offer-modal">{p.session}|{p.initialPrompt}|</div>
  ),
}));

const { SessionMenu } = await import("./SessionMenu.tsx");
const { SessionModals } = await import("./SessionModals.tsx");
const { useSessionUI } = await import("./ui.ts");
const { setTenant, setUser } = await import("../../core/api/client.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
type Session = import("../../types/session.ts").Session;
type SessionActions = import("./useSessionActions.tsx").SessionActions;

const actions = new Proxy({}, { get: () => async () => {} }) as SessionActions;
let root: Root;
let host: HTMLDivElement;

const base = (over: Partial<Session> = {}): Session =>
  ({ name: "sk7f3q9", kind: "claude", alive: true, state: "idle", title: "t", ...over }) as Session;
const render = async (s: Session, running = true) => {
  await act(async () => {
    root.render(
      <ToastProvider>
        <SessionModals />
        <SessionMenu s={s} actions={actions} running={running} open place={() => {}} onClose={() => {}} />
      </ToastProvider>,
    );
  });
};
const row = () => [...document.querySelectorAll<HTMLButtonElement>(".sess-menu .ui-menu-item")].find((b) => /Hand off to a member/.test(b.textContent!));

beforeEach(() => {
  useSessionUI.getState().dismiss("memberHandoff");
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  setTenant(null);
  setUser(null);
  useTenantStore.setState({ tenant: "" });
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("SessionMenu — hand off to a member", () => {
  it("is offered on a live transcript session and opens the offer dialog for it", async () => {
    await render(base());
    const b = row();
    expect(b).toBeTruthy();
    await act(async () => b!.click());
    expect(document.querySelector("[data-testid=offer-modal]")!.textContent).toBe("sk7f3q9||");
  });

  // The dialog is the app's, not the row's, so a row that goes with the previous tenant's list no
  // longer takes it along: it must not stay open over another workspace's sessions.
  // Each change moves only what the app moves: a tenant switch sets the tenant, a sign-in as
  // another member bumps identityRev.
  it.each([
    ["a tenant switch", () => (setTenant("other"), useTenantStore.setState({ tenant: "other" }))],
    ["a sign-in as another member", () => (setUser("someone-else"), useTenantStore.setState((st) => ({ identityRev: st.identityRev + 1 })))],
  ])("closes on %s", async (_name, change) => {
    setTenant("t1");
    setUser("u1");
    useTenantStore.setState({ tenant: "t1" });
    await render(base());
    await act(async () => row()!.click());
    expect(document.querySelector("[data-testid=offer-modal]")).not.toBeNull();
    await act(async () => void change());
    expect(document.querySelector("[data-testid=offer-modal]")).toBeNull();
    expect(useSessionUI.getState().memberHandoff).toBeNull();
  });

  it("is absent for a kind with no transcript (shell)", async () => {
    await render(base({ kind: "shell" }));
    expect(row()).toBeFalsy();
  });

  it("is absent while the Agent is unreachable", async () => {
    await render(base(), false);
    expect(row()).toBeFalsy();
  });

  it("is absent for a session whose folder is gone", async () => {
    await render(base({ alive: false, resumable: false }));
    expect(row()).toBeFalsy();
  });

  it("stays on a stopped session that can still be resumed", async () => {
    await render(base({ alive: false, resumable: true }));
    expect(row()).toBeTruthy();
  });
});
