import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { resetMemberStore, startMemberStore } from "../../lib/memberStore.ts";
import { STORE_OWNER_KEY } from "../../lib/keptStorageKeys.ts";
import { signalAuthExpired } from "../../core/auth/authExpired.ts";
import { IdentityGate, WHOAMI_TIMEOUT_MS } from "./IdentityGate.tsx";

const answer = (body: unknown, status = 200) =>
  Promise.resolve(new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } }));
const gate = (reload = vi.fn()) => {
  act(() =>
    root.render(
      <IdentityGate reload={reload}>
        <p>the console</p>
      </IdentityGate>,
    ),
  );
  return reload;
};
const drawn = () => document.body.textContent?.includes("the console");
let root: Root;
let host: HTMLElement;
const settle = () => act(() => vi.advanceTimersByTimeAsync(0));

beforeEach(() => {
  vi.useFakeTimers();
  resetMemberStore();
  localStorage.clear();
  sessionStorage.clear();
  startMemberStore();
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("IdentityGate", () => {
  it("draws nothing of the Console until whoami answers, and retries after a failure", async () => {
    const fetch = vi.fn(() => answer({ error: { code: "internal" } }, 502));
    vi.stubGlobal("fetch", fetch);
    gate();
    expect(drawn()).toBe(false);
    await settle();
    expect(drawn()).toBe(false);
    expect(host.querySelector("button")).not.toBeNull();
    fetch.mockImplementation(() => answer({ resolved_user: "key-a" }));
    await act(() => vi.advanceTimersByTimeAsync(1000));
    expect(drawn()).toBe(true);
  });

  it("reloads instead of drawing when the store is another member's", async () => {
    localStorage.setItem(STORE_OWNER_KEY, "key-a");
    vi.stubGlobal("fetch", () => answer({ resolved_user: "key-b" }));
    const reload = gate();
    await settle();
    await settle();
    expect(reload).toHaveBeenCalled();
    expect(drawn()).toBe(false);
  });

  it("goes on where the deployment names nobody", async () => {
    vi.stubGlobal("fetch", () => answer({ auth_mode: "dev" }));
    gate();
    await settle();
    expect(drawn()).toBe(true);
  });

  it.each([401, 403, 404])("draws nothing on a plain-text %s", async (status) => {
    vi.stubGlobal("fetch", () => Promise.resolve(new Response("no", { status })));
    gate();
    await settle();
    expect(drawn()).toBe(false);
    expect(host.querySelector("button")).not.toBeNull();
  });

  it("gives up a request that hangs", async () => {
    const fetch = vi.fn(
      (_url: string, init?: RequestInit) =>
        new Promise<Response>((_ok, no) => init?.signal?.addEventListener("abort", () => no(new Error("aborted")))),
    );
    vi.stubGlobal("fetch", fetch);
    gate();
    await act(() => vi.advanceTimersByTimeAsync(WHOAMI_TIMEOUT_MS));
    expect(host.querySelector("button")).not.toBeNull();
    await act(() => vi.advanceTimersByTimeAsync(1000));
    expect(fetch).toHaveBeenCalledTimes(2);
  });

  it("reloads rather than keep the expired dialog of an earlier 401", async () => {
    vi.stubGlobal("fetch", () => answer({ resolved_user: "key-a" }));
    signalAuthExpired();
    const reload = gate();
    await settle();
    expect(reload).toHaveBeenCalled();
    expect(drawn()).toBe(false);
  });
});
