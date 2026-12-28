// Where a roaming cat is along its track. nyanpix animates a cat on the spot; this moves it, at the
// speed its feet push the ground, so they do not slide.

export interface Roam {
  /** Dots from the left end of the track. */
  x: number;
  facing: 1 | -1;
}

// Dots per second at 48 dots across, at phase p of the motion's cycle. A motion that is not here
// happens on the spot.
const SPEED: Record<string, (p: number) => number> = {
  walk: () => 12,
  run: () => 70,
  // Its steps freeze twice a cycle.
  sneak: (p) => 3.4 * (1 - 0.94 * Math.cos(4 * Math.PI * p)),
};

export const travels = (motion: string): boolean => motion in SPEED;

/** The next position after `dt` ms of `motion`; it turns round at either end of `room`. */
export function step(at: Roam, motion: string, phase: number, dt: number, room: number): Roam {
  let { x, facing } = at;
  x += (facing * (SPEED[motion]?.(phase) ?? 0) * dt) / 1000;
  if (room > 0 && travels(motion) && (x >= room || x <= 0)) facing = x >= room ? -1 : 1;
  // The track can also have shrunk under a cat that stands still.
  return { x: Math.max(0, Math.min(x, room)), facing };
}
