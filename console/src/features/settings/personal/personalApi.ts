// personalApi — typed wrappers for the endpoints the personal settings tabs call (account login
// methods, user instructions, the skills catalogue and the AI-assist resolution).
// The paths stay string literals (control-plane/console_routes_test.go reads them as text), except
// the skill-file URL, which SkillsTab.skillFileUrl builds and getSkillFile only sends.
//
// api() can resolve with a JSON `null` body. Every wrapper keeps `| null` in its type and the
// caller keeps the null handling it had; where it dereferenced a reply it stored, it calls
// `assertBody` (workspaceApi.ts) right after the `error` test.
import { api, apiJSON } from "../../../core/api/client.ts";
import type { Rep } from "../workspace/workspaceApi.ts";
import type { LinkableMethod, LinkedMethod } from "./AccountTab.tsx";
import type { Payload } from "./InstructionsTab.tsx";
import type { AiAssistResolutionRow } from "./aiAssistResolution.ts";
import type { CatalogKind } from "./SkillsTab.tsx";

export type LoginMethods = { enabled?: boolean; linked?: LinkedMethod[]; linkable?: LinkableMethod[] };
export const getLoginMethods = (): Promise<Rep<LoginMethods> | null> => api("api/me/login-methods");
/** `q` is the already-encoded `provider=…&subject=…` query. */
export const detachLoginMethod = (q: string): Promise<Rep<{ ok?: boolean }> | null> =>
  apiJSON("api/me/login-methods?" + q, "DELETE");

export const getUserNotes = (): Promise<Rep<Payload> | null> => api("api/user-notes");

/** What a save of the agent instructions changes, each value with the one the member saw (ADR 0160
 *  decision 3). */
export type UserNotesEdit = {
  text?: { was: string; now: string };
  enabled?: { was: boolean; now: boolean };
  targets?: Record<string, { was: boolean; now: boolean }>;
};

// An Agent from before the edit route. The Console is served by the Control Plane, so it is newer than
// the Agent of a workspace that has not restarted since the update.
const noEditRoute = (r: unknown): boolean =>
  /^http_40[45]$/.test(String((r as { error?: { code?: string } } | null)?.error?.code));

/** Saves `edit`; refused with `instructions_conflict` when a value it names was changed elsewhere. */
export async function editUserNotes(edit: UserNotesEdit): Promise<Rep<Payload> | null> {
  const send = (): Promise<Rep<Payload> | null> => apiJSON("api/user-notes/edit", "POST", edit);
  const res = await send();
  if (!noEditRoute(res)) return res;
  // The save of an older Agent: it compares nothing, and the last writer wins.
  const targets = edit.targets && Object.fromEntries(Object.entries(edit.targets).map(([k, c]) => [k, c.now]));
  const old: Rep<Payload> | null = await apiJSON("api/user-notes", "PUT", {
    text: edit.text?.now,
    enabled: edit.enabled?.now,
    targets,
  });
  // The workspace restarted in between: its Agent refuses that save, and takes edits.
  return (old?.error as { code?: string } | undefined)?.code === "reload_required" ? send() : old;
}
export type NotePreview = { path: string; content: string };
export const getUserNotePreview = (kind: string): Promise<Rep<NotePreview> | null> =>
  api("api/user-notes/preview?kind=" + encodeURIComponent(kind));

export const getSkillsCatalog = (): Promise<Rep<{ kinds?: CatalogKind[] }> | null> => api("api/skills/catalog");
/** `url` comes from `skillFileUrl`; `content` is checked by the caller. */
export const getSkillFile = (url: string): Promise<Rep<{ content?: string }> | null> => api(url);

/** An error body has no `features`, and the caller treats that as an empty list. */
export const getAiAssistResolution = (): Promise<{ features?: AiAssistResolutionRow[] } | null> =>
  api("api/ai-assist/resolution");
