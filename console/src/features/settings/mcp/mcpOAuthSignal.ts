// How the tab that finished an MCP sign-in tells the tab that started it. The authorization
// server's redirect lands in the new tab (ADR 0119), so the Console tab the member came from
// learns of the outcome only through this signal. The payload is a server id and an outcome
// code from our own closed sets: never a code, a state, a token or any other received text,
// because BroadcastChannel and localStorage are readable by every script of the origin.
import { tMaybe } from "../../../lib/i18n/index.ts";
import type { t } from "../../../lib/i18n/index.ts";
import { RETURN_REASONS } from "./mcpOAuth.ts";
import type { OAuthStatus, ReturnReason } from "./mcpOAuth.ts";

const CHANNEL = "af-mcp-oauth";
const STORAGE_KEY = "af.mcp_oauth.done";
const SERVER_ID_RE = /^[A-Za-z0-9_-]{1,64}$/;

export interface SignInDone {
  server: string;
  outcome: "ok" | ReturnReason;
}

// readDone accepts only a well-formed payload; anything else (another script's write, a stale
// format) reads as null.
export function readDone(raw: unknown): SignInDone | null {
  if (!raw || typeof raw !== "object") return null;
  const { server, outcome } = raw as Record<string, unknown>;
  if (typeof server !== "string" || !SERVER_ID_RE.test(server)) return null;
  const o = outcome === "ok" ? "ok" : RETURN_REASONS.find((r) => r === outcome);
  return o ? { server, outcome: o } : null;
}

// announceSignInDone is called by the tab the callback returned to.
export function announceSignInDone(done: SignInDone): void {
  const payload: SignInDone = { server: done.server, outcome: done.outcome };
  try {
    if (typeof BroadcastChannel !== "undefined") {
      const ch = new BroadcastChannel(CHANNEL);
      ch.postMessage(payload);
      ch.close();
      return;
    }
    // No BroadcastChannel: a storage event reaches the other tabs. The key is removed again at
    // once so nothing lingers in storage; the removal's own event is ignored by the listener.
    localStorage.setItem(STORAGE_KEY, JSON.stringify({ ...payload, at: Date.now() }));
    localStorage.removeItem(STORAGE_KEY);
  } catch {
    // Storage blocked: the focus re-read in the original tab still picks the result up.
  }
}

// onSignInDone listens in the tab that started a sign-in; it returns the unsubscribe.
export function onSignInDone(cb: (d: SignInDone) => void): () => void {
  let ch: BroadcastChannel | null = null;
  if (typeof BroadcastChannel !== "undefined") {
    ch = new BroadcastChannel(CHANNEL);
    ch.onmessage = (e: MessageEvent) => {
      const d = readDone(e.data);
      if (d) cb(d);
    };
  }
  const onStorage = (e: StorageEvent) => {
    if (e.key !== STORAGE_KEY || !e.newValue) return;
    try {
      const d = readDone(JSON.parse(e.newValue));
      if (d) cb(d);
    } catch {
      /* not ours */
    }
  };
  window.addEventListener("storage", onStorage);
  return () => {
    ch?.close();
    window.removeEventListener("storage", onStorage);
  };
}

// The same-tab fallback (the browser blocked the new tab) leaves this marker in the tab's own
// sessionStorage, which survives the round trip through the authorization server. Its presence
// on the return means "this is the Console tab itself": show the outcome in place and carry on.
// A tab opened by window.open copies sessionStorage, so the marker is cleared whenever a
// sign-in starts.
const SAME_TAB_KEY = "af.mcp_oauth.same_tab";
export const markSameTab = () => {
  try {
    sessionStorage.setItem(SAME_TAB_KEY, "1");
  } catch {
    /* ignore */
  }
};
export const clearSameTab = () => {
  try {
    sessionStorage.removeItem(SAME_TAB_KEY);
  } catch {
    /* ignore */
  }
};
export const takeSameTab = (): boolean => {
  try {
    const v = sessionStorage.getItem(SAME_TAB_KEY) === "1";
    sessionStorage.removeItem(SAME_TAB_KEY);
    return v;
  } catch {
    return false;
  }
};

// signInSubject is what a sign-in is called in a toast or on the return tab: the tenant's name for the
// shared sign-in, else the covered servers (this one first), else the server's own name. Every part
// comes from the Console's own server list and the Agent's status, never from the return URL.
// `own` is the server's label or name; the status lists the others by name, which `labelOf` turns into
// the label the member sees on the row. More than three covered servers are cut to two and a count.
export function signInSubject(tr: typeof t, own: string, st: OAuthStatus | null, labelOf: (name: string) => string = (n) => n): string {
  const others = (st?.sharedWith ?? []).map(labelOf).filter((n) => n !== "" && n !== own);
  // Before anyone has signed in the status lists no covered servers yet, but it already carries the
  // group's name: a failed first sign-in of a shared group is the group's, not the representative's.
  if (others.length === 0) return st?.state === "not_signed_in" && st.groupLabel ? st.groupLabel : own;
  if (st?.groupLabel) return st.groupLabel;
  const names = [own, ...others];
  if (names.length <= 3) return names.join(", ");
  return tr("mcp.oauth_names_more", { names: names.slice(0, 2).join(", "), n: names.length - 2 });
}

// labelByName maps a server name, as the Agent's status lists the covered servers, to the label its row shows.
export const labelByName =
  (servers: { name: string; label?: string }[]) =>
  (name: string): string => {
    const x = servers.find((y) => y.name === name);
    return x ? x.label || x.name : name;
  };

// outcomeKind is the toast kind of an outcome: a finished sign-in is a success, anything else an error.
export const outcomeKind = (outcome: SignInDone["outcome"]): "success" | "error" => (outcome === "ok" ? "success" : "error");

// outcomeText is the member-facing sentence for an outcome: the reason picks one of our own
// texts, nothing received is shown as it came. `name` (see signInSubject) says what was signed in
// to; without it the sentence is the generic one.
export function outcomeText(tr: typeof t, outcome: SignInDone["outcome"], name?: string): string {
  if (outcome === "ok") return name ? tr("mcp.oauth_return_ok", { name }) : tr("mcp.oauth_return_ok_generic");
  // Per-reason texts live under their own prefix so a reason code can never name a wrapper key
  // (mcp.oauth_return_failed is the "{reason}" template itself); "failed" has no text of its own.
  const why = (outcome !== "failed" && tMaybe("mcp.oauth_return_reason_" + outcome)) || tr("mcp.oauth_return_failed_generic");
  return name ? tr("mcp.oauth_return_failed_named", { name, reason: why }) : tr("mcp.oauth_return_failed", { reason: why });
}
