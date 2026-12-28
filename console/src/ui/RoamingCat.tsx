import { useEffect, useRef, useState, type ReactNode } from "react";
import { AutoCat, CatPlayer, frameSize, renderFrame, resolveLook } from "nyanpix";
import { usePrefersReducedMotion } from "../lib/device.ts";
import { useSettings } from "../lib/settings.ts";
import { step, travels, type Roam } from "./roam.ts";
import { coatFor } from "./WorkSpinner.tsx";

// RoamingCat — the session's cat with room to itself: nyanpix's auto mode picks what it does next
// (sit, wash, stretch, hunt ...), and it crosses its track when that is a walk, a run or a sneak.
// It redraws from a timer, unlike WorkSpinner, so it is for the one place a pane shows it, never
// for lists.

const WIDTH = 48;
const FRAME_MS = 1000 / 12;

interface RoamingCatProps {
  /** Picks the coat: the session name, so it is the cat of the session's chips. */
  seed: string;
  /** Shown instead when the cat is off or cannot be drawn. */
  plain: ReactNode;
}

export function RoamingCat({ seed, plain }: RoamingCatProps) {
  const { nyanSpinner } = useSettings();
  const [failed, setFailed] = useState(false);
  if (!nyanSpinner || failed || typeof ImageData === "undefined") return plain;
  return <Track seed={seed} onFail={() => setFailed(true)} />;
}

function Track({ seed, onFail }: { seed: string; onFail: () => void }) {
  const still = usePrefersReducedMotion();
  const track = useRef<HTMLSpanElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const fail = useRef(onFail);

  useEffect(() => {
    const el = canvas.current!;
    const ctx = el.getContext("2d");
    // A browser out of canvas memory answers null.
    if (!ctx) return fail.current();
    const look = resolveLook({ coat: coatFor(seed) });
    const player = new CatPlayer(still ? "sit" : "walk");
    let at: Roam = { x: 0, facing: 1 };
    let clock = 0;
    const draw = () => {
      const f = renderFrame(player.sample(clock), look, { width: WIDTH, flip: at.facing < 0 });
      ctx.putImageData(new ImageData(f.data, f.width, f.height), 0, 0);
      el.style.transform = `translateX(${Math.round(at.x)}px)`;
    };
    draw();
    if (still) return;

    // A new seed per turn: the same one would play the same scene every time.
    const auto = new AutoCat(player, Math.floor(Math.random() * 65535));
    let began = 0;
    let room = 0;
    const measure = () => {
      room = Math.max(0, track.current!.clientWidth - WIDTH);
    };
    measure();
    const resize = new ResizeObserver(measure);
    resize.observe(track.current!);

    let raf = 0;
    let last = performance.now();
    const tick = (now: number) => {
      raf = requestAnimationFrame(tick);
      if (now - last < FRAME_MS) return;
      // Capped, so a tab that comes back does not find the cat teleported.
      const dt = Math.min(now - last, 250);
      last = now;
      clock += dt;
      let changed = auto.update(clock);
      if (changed?.id === "sleep") {
        // A sleeping cat would say the agent is not working.
        player.play("stretch", clock);
        changed = player.motion;
      }
      if (changed) {
        began = clock;
        if (travels(changed.id) && Math.random() < 0.3) at = { ...at, facing: at.facing < 0 ? 1 : -1 };
      }
      const { id, duration } = player.motion;
      at = step(at, id, (clock - began) / duration, dt, room);
      draw();
    };
    raf = requestAnimationFrame(tick);
    return () => {
      cancelAnimationFrame(raf);
      resize.disconnect();
    };
  }, [seed, still]);

  const { width, height } = frameSize(WIDTH);
  return (
    <span ref={track} className="nyan-track" aria-hidden="true">
      <canvas ref={canvas} width={width} height={height} />
    </span>
  );
}
