import { useState, type ReactNode } from "react";
import { NyanPix } from "nyanpix/react";
import type { MotionId } from "nyanpix";
import { useSettings } from "../lib/settings.ts";
import { coatFor } from "./WorkSpinner.tsx";

// RoamingCat — the session's cat with room to itself: nyanpix picks what it does next (sit, wash,
// stretch, hunt ...) and walks it along the track. It redraws from a timer, unlike WorkSpinner, so
// it is for the one place a pane shows it, never for lists.

// A sleeping cat would say the agent is not working.
const NEVER: MotionId[] = ["sleep"];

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
  return (
    <span className="nyan-track">
      <NyanPix
        coat={coatFor(seed)}
        width={48}
        scale={1}
        roam="fill"
        exclude={NEVER}
        label=""
        // A browser out of canvas memory has no 2D context to give.
        onError={() => setFailed(true)}
      />
    </span>
  );
}
