// useSpaceLaunch — what the ▷ Launch / ▼ pair of an existing space does, shared by the Sessions
// view's space row and the Active view's space heading so the two cannot drift: which kinds are
// offered, when the controls are disabled, and what a press launches.
import { useRef, useState, type RefObject } from "react";
import { agentOf } from "../../agents/registry.ts";
import { usedUpKinds } from "../../agents/launchAccess.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useT } from "../../lib/i18n/index.ts";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useLaunchSeed, useLaunchTarget, useSpaceHandoff } from "../repos/store.ts";
import type { QuickLaunch } from "../repos/useQuickLaunch.ts";
import type { RepoRailContext } from "../repos/useRepoRail.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { spacesOwner, type Space } from "./store.ts";

export interface SpaceLaunchOptions {
  folder: string;
  /** Undefined while the spaces list does not have the folder: nothing can be launched then. */
  space?: Space;
  /** The workspace the controls were drawn for (spacesOwner). */
  owner: string;
  running: boolean;
  /** The row or heading may still be another workspace's (its session list has not arrived):
   *  nothing is launched until it has. */
  stale?: boolean;
  launchKinds: string[];
  access: RepoRailContext["access"];
  quickLaunch: QuickLaunch;
  /** The controls' own element: a press that outlives it launches nothing. */
  anchorRef: RefObject<HTMLElement | null>;
}

export function useSpaceLaunch({ folder, space, owner, running, stale, launchKinds, access, quickLaunch, anchorRef }: SpaceLaunchOptions) {
  const tr = useT();
  const toast = useToast();
  const [launching, setLaunching] = useState(false);
  const pending = useRef(false);
  const kinds = launchKinds.filter((kind) => agentOf(kind).caps.runsInDir || kind === "shell");
  const usedUp = usedUpKinds(access.kinds);
  const hasAgents = kinds.some((kind) => agentOf(kind).caps.runsInDir);
  const canChange = running && !!space && !stale;
  const canQuick = canChange && !launching && (kinds.length > 0 || usedUp.length > 0);
  const stillHere = () => !!anchorRef.current && spacesOwner() === owner;
  const unavailable = !running ? undefined : stale ? tr("common.loading") : !space ? tr("pj.space_unavailable") : launching ? tr("launch.launching") : undefined;

  const openLaunch = (kind?: string) => {
    if (!stillHere() || useWorkspaceStore.getState().state !== "running" || useSpaceHandoff.getState().offerId) return;
    // This is a fresh launch into this space. A first prompt or handoff left in the hub
    // belongs to the opening that put it there.
    const seed = useLaunchSeed.getState();
    seed.clear();
    seed.setSpace(folder, kind);
    useSessionsStore.getState().openStart();
  };
  const quick = async (kind: string, split: boolean) => {
    if (!stillHere() || pending.current || !canQuick) return;
    pending.current = true;
    setLaunching(true);
    const tick = useSessionsStore.getState().startTick;
    const launchId = useLaunchTarget.getState().id;
    try {
      const result = await quickLaunch({ space: folder }, kind, split);
      if (result === "dialog" && tick === useSessionsStore.getState().startTick && launchId === useLaunchTarget.getState().id) openLaunch(kind);
    } catch (e) {
      if (stillHere()) toast(tr("rp.launch_failed", { err: e instanceof Error ? e.message : String(e) }));
    } finally {
      pending.current = false;
      setLaunching(false);
    }
  };

  return { kinds, usedUp, hasAgents, canChange, canQuick, launching, unavailable, stillHere, openLaunch, quick };
}
