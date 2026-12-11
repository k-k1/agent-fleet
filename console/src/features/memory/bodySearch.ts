// The body half of a memory search, shared by the Memory view of the left pane and the memory
// viewer: the listed fields match at once, bodies only after a pause, through member-search (which
// counts no use of the memories it finds).
import { useEffect, useState } from "react";
import { api } from "../../core/api/client.ts";
import type { MemorySearchHit } from "../settings/memory/memoryTypes.ts";

/** Pause after the last keystroke before the body search is asked. */
export const SEARCH_DELAY_MS = 300;

/** Every scope at once: sends no scope param, which makes the Agent search the user scope and every project. */
export const ALL_SCOPES = "all";

interface BodySearch {
  hits: MemorySearchHit[];
  searching: boolean;
  failed: boolean;
}

export function useMemoryBodySearch(q: string, scope: string, type: string, pinned: boolean): BodySearch {
  const [kind, projectId = ""] = scope.split(":");
  const scopeQ = kind === ALL_SCOPES ? "" : kind === "user" ? "scope=user&" : `scope=project&project=${encodeURIComponent(projectId)}&`;
  const path = q
    ? `api/agents/memory/entries/member-search?${scopeQ}limit=50&q=${encodeURIComponent(q)}&syntax=terms&type=${encodeURIComponent(type)}&pinned=${pinned ? 1 : 0}`
    : "";
  const [done, setDone] = useState({ path: "", hits: [] as MemorySearchHit[], failed: false });

  useEffect(() => {
    if (!path) return;
    const ctl = new AbortController();
    const timer = setTimeout(async () => {
      try {
        const res = await api(path, { signal: ctl.signal });
        if (!ctl.signal.aborted) setDone({ path, hits: res?.hits ?? [], failed: !res || !!res.error });
      } catch {
        if (!ctl.signal.aborted) setDone({ path, hits: [], failed: true });
      }
    }, SEARCH_DELAY_MS);
    return () => {
      ctl.abort();
      clearTimeout(timer);
    };
  }, [path]);

  return path && done.path === path
    ? { hits: done.hits, failed: done.failed, searching: false }
    : { hits: [], failed: false, searching: !!path };
}
