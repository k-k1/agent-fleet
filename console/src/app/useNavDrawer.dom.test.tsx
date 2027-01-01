// The phone's drawer over the real layout store and browser history: Back closes it, a navigation
// from it closes it, and an entry of another user neither restores a layout nor jams it open.
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { setTenant, setUser } from "../core/api/client.ts";
import { activePane, allPanes } from "../layout/ops.ts";
import { useLayoutStore, wireLayoutHistory } from "../layout/store.ts";
import type { OpenTarget } from "../layout/types.ts";
import { MOBILE_QUERY } from "../lib/device.ts";
import { closeNavDrawer, useNavDrawer } from "./useNavDrawer.ts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let unwire: () => void;
let drawer: { open: boolean; set: (open: boolean) => void };

function Probe() {
  const [open, set] = useNavDrawer(useLayoutStore((s) => s.layout));
  drawer = { open, set };
  return null;
}

const store = () => useLayoutStore.getState();
const files = () => allPanes(store().layout).flatMap((p) => (p.content.kind === "file" ? [p.content.filePath] : []));
const openFile = (filePath: string) =>
  act(async () => store().openTarget({ content: { kind: "file", filePath } } as OpenTarget));
const setDrawer = (open: boolean) => act(async () => drawer.set(open));
/** popstate arrives a task after history.back(), even in jsdom. */
const back = () =>
  act(async () => {
    const popped = new Promise<void>((r) => window.addEventListener("popstate", () => setTimeout(r, 0), { once: true }));
    history.back();
    await popped;
  });

beforeEach(async () => {
  const real = window.matchMedia;
  vi.spyOn(window, "matchMedia").mockImplementation((q) => {
    const mq = real.call(window, q);
    return q === MOBILE_QUERY ? Object.assign(Object.create(mq) as MediaQueryList, { matches: true }) : mq;
  });
  sessionStorage.clear();
  localStorage.clear();
  setTenant("acme");
  setUser("first");
  root = createRoot(document.createElement("div"));
  await act(async () => root.render(<Probe />)); // before the wiring, as in App
  unwire = wireLayoutHistory();
  await act(async () => store().loadMode("acme", "split"));
});
afterEach(async () => {
  unwire();
  await act(async () => root.unmount());
  vi.restoreAllMocks();
  setUser("");
  setTenant("");
  useLayoutStore.setState({ owner: null });
});

it("reopens over the view it was opened on, and closes on the Back after that", async () => {
  await openFile("a.txt");
  await setDrawer(true);
  await openFile("b.txt");
  expect(drawer.open).toBe(false);
  await back();
  expect([drawer.open, files()]).toEqual([true, ["a.txt"]]);
  await back();
  expect([drawer.open, files()]).toEqual([false, ["a.txt"]]);
});

it("restores the view under it when the navigation came from a modal over it", async () => {
  await openFile("a.txt");
  await setDrawer(true);
  history.pushState({ __af: true, afModal: true }, ""); // the modal's back-to-close guard (lib/backClose)
  await openFile("b.txt");
  await back();
  await back();
  expect([drawer.open, files()]).toEqual([true, ["a.txt"]]);
});

it("closes on a navigation made from it after Back reached another user's drawer entry", async () => {
  await openFile("a.txt");
  await setDrawer(true);
  await openFile("b.txt");
  setUser("second");
  await act(async () => store().loadMode("acme", "split"));
  await back();
  expect([drawer.open, files()]).toEqual([true, []]); // the drawer flag is not the previous user's layout
  await openFile("mine.txt");
  expect(drawer.open).toBe(false);
});

it("closes on request when what was chosen is on screen already", async () => {
  await openFile("a.txt");
  await setDrawer(true);
  const layout = store().layout;
  await openFile("a.txt");
  expect(drawer.open).toBe(true); // the layout did not change, so nothing else closes it
  const popped = new Promise<void>((r) => window.addEventListener("popstate", () => setTimeout(r, 0), { once: true }));
  await act(async () => closeNavDrawer());
  await act(async () => popped); // the drawer's own history entry is consumed
  expect([drawer.open, files(), activePane(store().layout)?.id]).toEqual([false, ["a.txt"], activePane(layout)?.id]);
});
