// The one place a first instruction the Agent gave up on (a create's initial prompt, or an accepted
// when_ready input) turns into a toast. The Agent settles the prompt in the background, long after the create call
// returned, and with the login already dead it settles within milliseconds of the create — so the
// first list that carries the session may already say failed, with no pending in between. The
// rule is therefore not "pending -> failed" but "failed that was not in the list we last saw":
// a session first SEEN failed in the opening snapshot of a scope (page reload, workspace switch)
// is old news and stays quiet, while one that appears or changes to failed afterwards is new.
//
// Everything observed belongs to one (user, tenant) scope. Another workspace can hold a session
// of the same name, so a scope change drops both the observations and the sticky toasts shown
// for the old scope.
import { getTenant, getUser } from "../../core/api/client.ts";
import {
  initialPromptAuthExpiredText,
  initialPromptToastKey,
  toastInitialPromptAuthExpired,
  toastInitialPromptFailed,
} from "../../lib/authExpiredToast.tsx";
import { t as tr } from "../../lib/i18n/index.ts";
import { dismissToast, toast } from "../../ui/toast.ts";
import type { Session } from "../../types/session.ts";

const REASON_AUTH_EXPIRED = "auth_expired";
const REASON_NO_PANE = "no_pane";

// Reasons with a sentence of their own and no login flow to open from the toast.
const REASON_TEXT = {
  [REASON_NO_PANE]: "start.initial_prompt_no_pane",
  copilot_sign_in: "start.initial_prompt_copilot_sign_in",
  prompt_left_in_box: "start.initial_prompt_left_in_box",
} as const;

const DETAIL_MODEL_LOAD_FAILED = "model_load_failed";

const scopeNow = () => `${getUser()}\u0000${getTenant()}`;

let scope = "";
let baselined = false;
let seen = new Map<string, string>(); // session name -> what the last list said (observed)
let shown = new Set<string>(); // sticky toast keys raised for the current scope

// A failure whose earlier attempt may have arrived is another piece of news: a tab that missed the
// attempts in between still shows the toast that says to send the task again.
const observed = (s: Session): string => (s.initialPromptState ?? "") + (s.projectPrompt?.mayHaveArrived ? "?" : "");

function reset(next: string): void {
  for (const k of shown) dismissToast(k);
  shown = new Set();
  seen = new Map();
  baselined = false;
  scope = next;
}

/** noteInitialPromptFailures compares each arriving list against the previous one. No poll of its
 *  own: applyList already sees every list. */
export function noteInitialPromptFailures(list: Session[]): void {
  const now = scopeNow();
  if (now !== scope) reset(now);
  // A fetch that fails never reaches applyList (store.refresh keeps the last list), so an empty
  // list here is a real answer. As the opening snapshot it baselines an empty workspace: the
  // first session ever created there must be announced when it arrives failed. After a baseline
  // it is ignored rather than remembered, or the next full list would read every session in it
  // as new.
  if (!list.length) {
    baselined = true;
    return;
  }
  const next = new Map<string, string>();
  for (const s of list) {
    const said = observed(s);
    next.set(s.name, said);
    if (baselined && s.initialPromptState === "failed" && seen.get(s.name) !== said) {
      shown.add(initialPromptToastKey(now, s.name));
      // The reason tells of the last attempt; one before it may have arrived.
      const text = (line: string) => (s.projectPrompt?.mayHaveArrived ? `${line} ${tr("start.initial_prompt_maybe")}` : line);
      if (s.initialPromptReason === REASON_AUTH_EXPIRED) {
        toastInitialPromptAuthExpired(toast, now, s.name, text(initialPromptAuthExpiredText(tr, s.name, s.kind)), s.kind);
      } else {
        // A reason this Console does not know (an older or newer Agent) reads as the generic text.
        const reason = s.initialPromptReason ?? "";
        // The detail sharpens one reason's line, and only for the pair named here: any other
        // detail, known or not, leaves the reason's own line (a table lookup would answer an
        // inherited property such as "constructor").
        const key =
          reason === "prompt_left_in_box" && s.initialPromptDetail === DETAIL_MODEL_LOAD_FAILED
            ? "start.initial_prompt_left_model_load_failed"
            : (Object.hasOwn(REASON_TEXT, reason) ? REASON_TEXT[reason as keyof typeof REASON_TEXT] : undefined) ??
              "start.initial_prompt_failed";
        toastInitialPromptFailed(toast, now, s.name, text(tr(key, { name: s.name })));
      }
    }
  }
  seen = next;
  baselined = true;
}

/** Test seam: forget everything observed. */
export function resetInitialPromptFailuresForTest(): void {
  reset("");
}
