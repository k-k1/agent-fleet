// The body half of a memory search, shared by the Memory view of the left pane and the memory
// viewer: the listed fields match at once, bodies only after a pause, through member-search (which
// counts no use of the memories it finds).
import { useEffect, useState } from "react";
import { api, errDetail } from "../../core/api/client.ts";
import { emptyMemorySearch, readMemorySearchResult } from "../settings/memory/memorySearch.ts";
import type { MemorySearchResult } from "../settings/memory/memoryTypes.ts";

/** Pause after the last keystroke before the body search is asked. */
export const SEARCH_DELAY_MS = 300;

/** Every scope at once: sends no scope param, which makes the Agent search the user scope and every project. */
export const ALL_SCOPES = "all";

interface BodySearch {
  result: MemorySearchResult;
  searching: boolean;
  error: string;
}

export function useMemoryBodySearch(q: string, scope: string, type: string, pinned: boolean): BodySearch {
  const [kind, projectId = ""] = scope.split(":");
  const scopeQ = kind === ALL_SCOPES ? "" : kind === "user" ? "scope=user&" : `scope=project&project=${encodeURIComponent(projectId)}&`;
  const path = q
    ? `api/agents/memory/entries/member-search?${scopeQ}limit=50&q=${encodeURIComponent(q)}&syntax=terms&type=${encodeURIComponent(type)}&pinned=${pinned ? 1 : 0}`
    : "";
  const [done, setDone] = useState({ path: "", result: emptyMemorySearch, error: "" });

  useEffect(() => {
    if (!path) return;
    const ctl = new AbortController();
    const timer = setTimeout(async () => {
      try {
        const res = await api(path, { signal: ctl.signal });
        if (!res || res.error) throw new Error(errDetail(res?.error));
        if (!ctl.signal.aborted) setDone({ path, result: readMemorySearchResult(res, q), error: "" });
      } catch (error) {
        if (!ctl.signal.aborted) setDone({ path, result: emptyMemorySearch, error: error instanceof Error ? error.message : String(error) });
      }
    }, SEARCH_DELAY_MS);
    return () => {
      ctl.abort();
      clearTimeout(timer);
    };
  }, [path, q]);

  return path && done.path === path
    ? { result: done.result, error: done.error, searching: false }
    : { result: emptyMemorySearch, error: "", searching: !!path };
}
