import { useEffect, useRef } from "react";
import type { MutableRefObject } from "react";

// useBackClose — close-on-back for overlays (modals). Mounting pushes a throwaway
// history entry; the device/browser back button (or a back gesture) pops it and
// runs `onClose` instead of navigating away. Closing by any other means (Esc,
// backdrop, a button) consumes that entry on cleanup so history stays balanced.
//
// Like useEscLayer, overlays join a shared stack and only the topmost responds,
// so stacked modals peel one at a time — a single back press closes just the top
// one. `onClose` is read through a ref so a parent re-render with a fresh inline
// callback doesn't re-register the layer; only `active` toggling joins/leaves.
//
// Going back in the history is asynchronous, and three rules follow from that:
//   - The popstate it causes is not the user's. Untracked, it hit whatever layer was on top by then:
//     closing the top of a stacked pair closed the one below too. `suppress` counts those pops.
//   - A layer that comes in the commit another goes in takes over its entry. Measured in Chromium: a
//     pushState right after history.back() is lost, since the step back still lands on the entry
//     chosen before it, and a later press then leaves the Console.
//   - For the same reason a layer that comes while a step back is under way gets its entry after it.
//     A press before the step has landed counts from where the step was going, not from that entry, so
//     it lands one too deep; what the layers that stay lack is added again. Another's entry between two
//     layers (a change of the layout) looks the same from where the press lands, hence `onLayer`.
//
// A step forward is no Back press: it closes nothing. It can reach the entry of a layer that has closed,
// and the history steps back off that one when nothing lies beyond it: a step back with more ahead would
// keep Forward from ever getting past. Both signs of that are needed: `canGoForward` sees no page of
// another origin, and `history.length`, kept on the entry as it was made, stops growing in a full
// history. Which way a step went is asked of the Navigation API, since no
// entry can tell it: a Back press lands as deep on an entry buried when its layer closed. Where the
// browser has no such API, every step that is not our own stays a Back press.
//
// The guard entry carries { afModal: true, depth: its place among the layers, length }; App's drawer popstate
// logic keys off { drawer: true }, so the two histories don't collide.
/** What a back handler may answer: "hold" swallows the press and puts the guard entry back, so the
 *  layer stays open and the next press finds it again (a locked dialog stacked on another one). */
type BackAnswer = void | "hold";

interface Layer {
  cb: MutableRefObject<(() => BackAnswer) | undefined>;
  closedByBack: boolean;
}

const stack: Layer[] = [];
let suppress = 0;
/** Entries whose layer is gone and that are still in the history. */
let spare = 0;
/** Layers that wait for their entry until a step back has landed. */
let waiting = 0;
/** By depth: whether the entry of that layer was put right on the one of the layer below. */
const onLayer: boolean[] = [];
/** Whether the step now being told of went forward. */
let forward = false;
let wired = false;

function pushEntry(depth: number): void {
  onLayer[depth] = !!history.state?.afModal;
  try {
    const entry = { __af: true, afModal: true, depth };
    history.pushState(entry, "");
    history.replaceState({ ...entry, length: history.length }, "");
  } catch {}
}

/** A step back of our own: the popstate it causes is not the user's. */
function stepBack(n: number): void {
  suppress++;
  try {
    history.go(-n);
  } catch {
    suppress--;
  }
}

function dropSpare(): void {
  if (!spare || suppress) return;
  const n = spare;
  spare = 0;
  if (history.state?.afModal) stepBack(n);
}

function wire(): void {
  if (wired || typeof window === "undefined") return;
  wired = true;
  const nav = (window as { navigation?: Navigation }).navigation;
  // Told before the popstate of the same step. Only a traversal says which way it went: a listener added
  // before ours may restamp the entry it lands on (the layout history does) before ours is called.
  nav?.addEventListener("currententrychange", (e) => {
    if (e.navigationType === "traverse") forward = (nav.currentEntry?.index ?? 0) > e.from.index;
  });
  window.addEventListener("popstate", () => {
    const onward = forward;
    forward = false;
    if (suppress > 0) {
      suppress--; // our own step back, not a user back-press
      for (; waiting > 0; waiting--) pushEntry(stack.length - waiting + 1);
      dropSpare();
      return;
    }
    if (onward) {
      const entry = history.state;
      const last = !nav?.canGoForward && entry?.length === history.length;
      if (last && entry.afModal && entry.depth > stack.length) stepBack(1);
      return;
    }
    const top = stack[stack.length - 1];
    if (!top) return;
    const below = stack.length - 1;
    const landed: number = history.state?.afModal ? (history.state.depth ?? below) : 0;
    top.closedByBack = true; // the browser already popped this layer's entry
    let from = stack.length;
    while (from > landed + 1 && onLayer[from]) from--;
    let need = below;
    if (top.cb.current?.() === "hold") {
      // The press is refused: restore the entry it consumed, or the next one would fall through to
      // the layer below, and then to the page behind the Console.
      top.closedByBack = false;
      need++;
    }
    // A layer that closed others with it leaves fewer to restore.
    for (let depth = from; depth <= Math.min(need, stack.length); depth++) pushEntry(depth);
  });
}

export function useBackClose(onClose: (() => BackAnswer) | undefined, active = true): void {
  const cb = useRef(onClose);
  cb.current = onClose;
  const on = active && !!onClose;
  useEffect(() => {
    if (!on) return;
    wire();
    const layer: Layer = { cb, closedByBack: false };
    stack.push(layer);
    if (spare > 0) spare--;
    else if (suppress > 0) waiting++;
    else pushEntry(stack.length);
    return () => {
      const i = stack.lastIndexOf(layer);
      if (i >= 0) stack.splice(i, 1);
      if (layer.closedByBack) return;
      // Closed by UI (Esc / backdrop / button), not by back: its entry must not stay as a dead step
      // in the history. The microtask runs after the effects of this commit, so after a layer that
      // takes the entry over.
      if (waiting > 0) waiting--;
      else if (history.state?.afModal) {
        spare++;
        queueMicrotask(dropSpare);
      }
    };
  }, [on]);
}
