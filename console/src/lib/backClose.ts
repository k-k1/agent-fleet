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
// Not every step is a Back press. Forward reaches the entry of a layer that has closed, and there is
// nothing to close there: the history steps back off it. Such a step lands deeper than the layers that
// are up, on a higher id than the entry it left. The depth alone does not tell: a Back press lands as
// deep on an entry buried under another's when its layer closed, or left from before a reload.
//
// The guard entry carries { afModal: true, depth: its place among the layers, id }; App's drawer popstate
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
/** The last id given to a guard entry. Ids only grow, from one load of the page to the next too. */
let lastId = Date.now();
/** The id of the guard entry last stood on; a little under it after a step to another's entry, so
 *  that the step forward from there reads as one. */
let at = 0;
let wired = false;

function pushEntry(depth: number): void {
  onLayer[depth] = !!history.state?.afModal;
  at = ++lastId;
  try {
    history.pushState({ __af: true, afModal: true, depth, id: at }, "");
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
  window.addEventListener("popstate", () => {
    const state = history.state;
    const left = at;
    at = state?.afModal ? (state.id ?? 0) : at - 0.5;
    if (suppress > 0) {
      suppress--; // our own step back, not a user back-press
      for (; waiting > 0; waiting--) pushEntry(stack.length - waiting + 1);
      dropSpare();
      return;
    }
    // Forward: close nothing.
    if (state?.afModal && state.depth > stack.length && state.id > left) {
      stepBack(state.depth - stack.length);
      return;
    }
    const top = stack[stack.length - 1];
    if (!top) return;
    const below = stack.length - 1;
    const landed: number = state?.afModal ? (state.depth ?? below) : 0;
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
