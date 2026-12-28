import type { CSSProperties, ReactNode } from "react";
import { COATS, MOTIONS, drawCat, type CoatId } from "nyanpix";
import type { StateInfo } from "../agents/registry.ts";
import { useSettings } from "../lib/settings.ts";
import { Icon } from "./Icon.tsx";

// WorkSpinner — "an agent or the assistant is at work". A small pixel cat (nyanpix), or the
// plain spinner when Settings > Display > "Cat spinner" is off. Only for that meaning: loading,
// saving and sending keep <Icon name="loading" spin />.
//
// Each cat is one strip of frames stepped by CSS. nyanpix's own <NyanPix> redraws a canvas from
// a timer per cat, and the rail, tabs and overview can show dozens of working sessions at once;
// a strip costs its few frames once per coat and nothing after that.

type Gait = "run" | "walk";
type Size = "chip" | "text";

const FRAMES = 8;
// Dots across the undrawn frame. At 24 (nyanpix's minimum) the running cat itself is 20x12, which
// fits the state chips without growing them.
const DOTS: Record<Size, number> = { chip: 24, text: 48 };

const CHIP_LINE = 16;

interface Strip {
  url: string;
  width: number;
  height: number;
  ms: number;
}

// Black is left out: on the dark theme's chips it is a dark blot.
const COAT_IDS = ([...COATS.keys()] as CoatId[]).filter((id) => id !== "black");

/** The coat a seed always gets, so one session is the same cat on every screen. */
export function coatFor(seed: string): CoatId {
  let h = 0;
  for (let i = 0; i < seed.length; i++) h = (Math.imul(h, 31) + seed.charCodeAt(i)) >>> 0;
  return COAT_IDS[h % COAT_IDS.length];
}

const strips = new Map<string, Strip>();

function stripFor(coat: CoatId, gait: Gait, size: Size): Strip | null {
  const key = `${coat}/${gait}/${size}`;
  const known = strips.get(key);
  if (known) return known;
  const strip = drawStrip(coat, gait, size);
  if (strip) strips.set(key, strip);
  return strip;
}

// null where there is no canvas to draw on (jsdom); the caller then shows the plain spinner.
function drawStrip(coat: CoatId, gait: Gait, size: Size): Strip | null {
  if (typeof ImageData === "undefined") return null;
  const frames = Array.from({ length: FRAMES }, (_, i) =>
    drawCat({ coat, motion: gait, width: DOTS[size], p: i / FRAMES }),
  );
  // Crop to what any frame paints: the frame leaves headroom for jumps, which would make the
  // chips taller.
  const { width: fw, height: fh } = frames[0];
  let left = fw, top = fh, right = 0, bottom = 0;
  for (const f of frames) {
    for (let y = 0; y < fh; y++) {
      for (let x = 0; x < fw; x++) {
        if (!f.data[(y * fw + x) * 4 + 3]) continue;
        left = Math.min(left, x);
        right = Math.max(right, x + 1);
        top = Math.min(top, y);
        bottom = Math.max(bottom, y + 1);
      }
    }
  }
  const width = right - left;
  const height = bottom - top;
  const canvas = document.createElement("canvas");
  canvas.width = width * FRAMES;
  canvas.height = height;
  const ctx = canvas.getContext("2d");
  if (!ctx) return null;
  frames.forEach((f, i) => {
    ctx.putImageData(new ImageData(f.data, fw, fh), i * width - left, -top, left, top, width, height);
  });
  return { url: canvas.toDataURL(), width, height, ms: MOTIONS.get(gait)!.duration };
}

interface WorkSpinnerProps {
  /** Picks the coat: the session name or conversation id. */
  seed: string;
  /** "walk" for background work behind an idle session. */
  gait?: Gait;
  /** "text" is the larger cat beside a line of its own in a conversation. */
  size?: Size;
  /** Shown when there is no cat, where the place had an indicator other than the spinner. */
  plain?: ReactNode;
}

export function WorkSpinner({ seed, gait = "run", size = "chip", plain }: WorkSpinnerProps) {
  const { nyanSpinner } = useSettings();
  const strip = nyanSpinner ? stripFor(coatFor(seed), gait, size) : null;
  if (!strip) return plain ?? <Icon name="loading" spin />;
  return (
    <span
      className="nyan-spin"
      style={
        {
          width: strip.width,
          height: strip.height,
          // Takes the line a codicon takes, so a row keeps its height when its session starts.
          marginBlock: size === "chip" ? (CHIP_LINE - strip.height) / 2 : undefined,
          backgroundImage: `url("${strip.url}")`,
          animationDuration: `${strip.ms}ms`,
          "--nyan-end": `${-strip.width * FRAMES}px`,
        } as CSSProperties
      }
      aria-hidden="true"
    />
  );
}

/** The icon of a session's state chip: the working cat while it spins, else the state's codicon. */
export function StateIcon({ state, seed }: { state: Pick<StateInfo, "cls" | "icon" | "spin">; seed: string }) {
  if (!state.spin) return <Icon name={state.icon} />;
  return <WorkSpinner seed={seed} gait={state.cls === "bg" ? "walk" : "run"} />;
}
