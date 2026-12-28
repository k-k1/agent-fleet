import { describe, expect, it } from "vitest";
import { MOTIONS } from "nyanpix";
import { step, travels, type Roam } from "./roam.ts";

const walkFor = (at: Roam, motion: string, ms: number, room: number) => {
  const seen: Roam[] = [];
  for (let t = 0; t < ms; t += 80) seen.push((at = step(at, motion, (t % 900) / 900, 80, room)));
  return seen;
};

describe("roam", () => {
  it("only names motions nyanpix has", () => {
    expect([...MOTIONS.keys()].filter(travels)).toEqual(["walk", "run", "sneak"]);
  });

  it("crosses the track, turns round at both ends and never leaves it", () => {
    const seen = walkFor({ x: 0, facing: 1 }, "run", 10_000, 100);
    expect(Math.min(...seen.map((s) => s.x))).toBe(0);
    expect(Math.max(...seen.map((s) => s.x))).toBe(100);
    expect(new Set(seen.map((s) => s.facing)).size).toBe(2);
    // It moves the way it faces.
    for (let i = 1; i < seen.length; i++) {
      expect((seen[i].x - seen[i - 1].x) * seen[i - 1].facing).toBeGreaterThanOrEqual(0);
    }
  });

  it("stays put for a motion done on the spot, but comes along when the track shrinks", () => {
    expect(step({ x: 40, facing: -1 }, "groom", 0.5, 1000, 100)).toEqual({ x: 40, facing: -1 });
    expect(step({ x: 40, facing: 1 }, "groom", 0.5, 80, 10)).toEqual({ x: 10, facing: 1 });
  });

  it("has nowhere to go on a track no wider than the cat", () => {
    expect(walkFor({ x: 0, facing: 1 }, "walk", 2000, 0).every((s) => s.x === 0)).toBe(true);
  });

  it("does not spin on the spot when there is no room", () => {
    expect(new Set(walkFor({ x: 0, facing: 1 }, "walk", 2000, 0).map((s) => s.facing)).size).toBe(1);
  });
});
