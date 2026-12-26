// Launching from a handoff another member offered (docs/log/77 / ADR 0057, issue #2020).
//
// The offer is TAKEN before the session is created: a conditional transition on the CP that
// the sender's withdraw cannot get past, and that fails once the sender has withdrawn. Taking
// it first is what keeps "exactly one side starts the work" (decision 6); reporting the
// acceptance after the launch let a just-withdrawn offer be launched anyway. The create
// carries the take, and the CP confirms it immediately before the Agent is asked: a Console
// that went quiet past the take window and lost the offer to the sender creates nothing when
// it resumes (handoff_take_lost). A launch that fails gives the take back, so the offer is
// pending again; a launch that succeeds settles it as accepted with the take's token.
//
// A launch whose create got no definite answer (no answer, a gateway's page) keeps the take
// (#2040): the session may exist, and giving the offer back would let the sender start the
// same work. The CP settles the take itself whenever it saw the Agent's answer, and the next
// press reconciles the rest: it sends the lost launch's token, and the CP either gives an
// unconfirmed take back and takes afresh, or asks the recipient's Agent about the confirmed
// create and accepts the session it finds (status "accepted" with its name).
//
// The CP still never launches anything (decision 3): the recipient's own Console creates the
// session in their own workspace, through the launch callback, between the take and the
// accept. The take happens on the launch press, not when the dialog opens, so a dialog that is
// cancelled never holds the offer.
//
// A launch belongs to the tenant and account it began under. The API client stamps every request
// with the CURRENT tenant, so a switch while the chain is in flight would send the create (and
// the release or accept) to a tenant the take was never made in, and an automatic workspace
// start there is decided before the CP's take check. Each step between the take and the create
// therefore asks `sameScope` and stops when the scope moved; the take it leaves behind lapses
// with the CP's take window. A create that already went out is settled by its own CP, or, for an
// Agent that cannot confirm it, by the accept this module keeps and sends the next time the
// member presses the offer in the scope it was made under.
//
// It lives in sharing, not in the launch flow, to avoid a circular import (an offer's lifetime
// is subordinate to the share ACL).
import { apiJSON, errText, getTenant } from "../../core/api/client.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { t } from "../../lib/i18n/index.ts";
import type { LaunchResult } from "../repos/LaunchModal.tsx";
import type { HandoffTake } from "../repos/useStartWork.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { useHandoffStore } from "./handoffStore.ts";
import type { ToastOptions } from "../../ui/ToastProvider.tsx";

const offerPath = (id: string, verb: string) => `api/session-handoff-offers/${encodeURIComponent(id)}/${verb}`;

// The token of each offer's launch whose outcome is unknown, sent with the next take. Kept in
// memory only: after a reload the CP still reconciles a confirmed take on its own, and an
// unconfirmed one lapses after its take window.
const lostTakes = new Map<string, string>();

// The CP names the offer's status in offerStatus. Never read `status`: the API client stamps
// it with the HTTP status on every error (apiResult), so the CP's string never arrives there.
interface HandoffErrorBody {
  code?: string;
  offerStatus?: string;
  message?: string;
  sessionName?: string;
}

/** Why a take was refused, in the recipient's words. */
function takeRefusal(e: HandoffErrorBody | undefined): string {
  if (e?.code === "handoff_being_taken") return t("handoff.take_busy");
  if (e?.code === "handoff_launch_unknown") return t("handoff.take_unknown");
  if (e?.code === "handoff_unavailable") return t("handoff.take_unavailable");
  if (e?.code === "handoff_session_after_give_back") return t("handoff.take_after_give_back", { name: e.sessionName || "" });
  if (e?.code === "handoff_already_decided") {
    switch (e.offerStatus) {
      case "withdrawn":
        return t("handoff.take_withdrawn");
      case "declined":
        return t("handoff.take_declined");
      case "accepted":
        return t("handoff.take_accepted");
      default:
        // expired, or a row the share revocation removed (status "")
        return t("handoff.take_expired");
    }
  }
  if (e?.code === "not_found") return t("handoff.take_expired");
  return t("handoff.take_failed", { err: e?.code || e?.message ? errText({ code: e.code, message: e.message }) : t("err.network") });
}

/**
 * What a launch needs to know about the tenant and account it began under. Two sources must
 * agree: the store (what the Console shows) and the API client's selection (what the next
 * request is stamped with); a tenant switch whose storage write throws updates only the second.
 * `agreed` says they did at the start; a launch does not begin when they did not.
 * An account that was still unresolved at the start (whoami arrives late, with the same login) is
 * not a switch: the first identity seen afterwards is the one the launch then holds. The store is
 * watched for the whole launch, so a switch is remembered even if the scope returns (A to B to A)
 * and a late identity is latched when it arrives, not when the first check happens to look.
 */
function scopeWatch() {
  const who = () => {
    const w = useTenantStore.getState().whoami;
    return w?.email || w?.user || "";
  };
  const tenant = useTenantStore.getState().tenant;
  const sent = getTenant();
  let account = who();
  // The key names the scope as the launch held it: the identity latched before any switch, never
  // one seen afterwards, so a kept accept is found again when the member returns to this scope.
  const key = () => [tenant, sent, account].join("|");
  const began = key();
  // The take goes through the request side and the UI effects through the store: a launch that
  // begins with the two already apart (a failed storage write left them so) would take the offer
  // in a tenant the screen does not show. The CP's destination check then refuses it and nothing
  // is created, so the launch is not begun at all.
  const agreed = tenant === sent;
  let moved = false;
  const same = () => {
    if (useTenantStore.getState().tenant !== tenant || getTenant() !== sent) moved = true;
    if (!moved) {
      const now = who();
      if (!account) account = now;
      else if (now !== account) moved = true;
    }
    return !moved;
  };
  const stop = useTenantStore.subscribe(same);
  return { same, stop, began, key, agreed };
}

/** Forgets the launches this tab remembers across presses (tests: the maps outlive a mounted dialog). */
export function forgetHandoffLaunches(): void {
  lostTakes.clear();
  lostAccepts.clear();
}

// The create of an offer finished, but its accept could not be sent because the scope had
// switched. An Agent that cannot confirm a create leaves the take unsettled on the CP, so the
// accept is kept (with the scope it belongs to) and sent before the next take in that scope.
const lostAccepts = new Map<string, { token: string; sessionName: string; scope: string }>();

/**
 * Takes the offer, runs the launch, then accepts or gives it back. A refused take launches
 * nothing and tells the user why through `notify`. The launch's own result is returned as it
 * is, so the dialog behaves exactly as for any other launch.
 */
export async function launchFromHandoffOffer(
  offerId: string,
  launch: (take: HandoffTake) => Promise<LaunchResult>,
  notify: (msg: string, opts?: ToastOptions) => void,
): Promise<LaunchResult> {
  const watch = scopeWatch();
  try {
    return await launchWatched(offerId, launch, notify, watch);
  } finally {
    watch.stop();
  }
}

async function launchWatched(
  offerId: string,
  launch: (take: HandoffTake) => Promise<LaunchResult>,
  notify: (msg: string, opts?: ToastOptions) => void,
  watch: ReturnType<typeof scopeWatch>,
): Promise<LaunchResult> {
  const sameScope = watch.same;
  if (!watch.agreed) {
    notify(t("handoff.scope_mismatch"), { kind: "error" });
    return { ok: false };
  }
  const pending = lostAccepts.get(offerId);
  if (pending && pending.scope === watch.began) {
    const d = await apiJSON(offerPath(offerId, "accept"), "POST", { sessionName: pending.sessionName, token: pending.token }).catch(() => ({
      error: { message: t("err.network") },
    }));
    if (!sameScope()) return { ok: false };
    const code = (d?.error as HandoffErrorBody | undefined)?.code;
    // Only the accepted status settles it: an empty reply must not forget the accept.
    if (d?.status === "accepted") {
      lostAccepts.delete(offerId);
      lostTakes.delete(offerId);
      notify(t("handoff.launch_recovered", { name: pending.sessionName }), { kind: "success" });
      void useHandoffStore.getState().refresh();
      void useSessionsStore.getState().refresh();
      return { ok: true, name: pending.sessionName };
    }
    // No answer either way: the session exists and the accept may have landed, so a take could
    // only refuse it as already decided or start the work again. Keep both for the next press.
    if (!d?.error) {
      notify(t("handoff.accept_unconfirmed", { name: pending.sessionName }), { kind: "error" });
      void useHandoffStore.getState().refresh();
      void useSessionsStore.getState().refresh();
      return { ok: false };
    }
    // A decided offer answers for itself below; any other failure keeps the accept for a retry.
    if (code === "handoff_already_decided" || code === "not_found" || code === "handoff_not_taken") lostAccepts.delete(offerId);
  }
  const prev = lostTakes.get(offerId);
  const taken = await apiJSON(offerPath(offerId, "take"), "POST", prev ? { token: prev } : {}).catch(() => ({ error: {} }));
  let token = typeof taken?.token === "string" ? taken.token : "";
  if (!sameScope()) {
    // The answer belongs to the tenant the take was sent to: report nothing about it here, and
    // create nothing. A take that was granted lapses on its own; the token it replaced is spent.
    if (token || taken?.status === "accepted") lostTakes.delete(offerId);
    return { ok: false };
  }
  if (taken?.status === "accepted" && typeof taken?.sessionName === "string" && taken.sessionName) {
    // The lost launch did create its session; the CP has now accepted the offer with it.
    lostTakes.delete(offerId);
    notify(t("handoff.launch_recovered", { name: taken.sessionName }), { kind: "success" });
    void useHandoffStore.getState().refresh();
    void useSessionsStore.getState().refresh();
    return { ok: true, name: taken.sessionName };
  }
  if (!token) {
    notify(takeRefusal(taken?.error));
    void useHandoffStore.getState().refresh();
    return { ok: false };
  }
  lostTakes.delete(offerId);
  let r: LaunchResult = { ok: false };
  try {
    // The CP gave a refused create's take back already; the release is for any other case.
    const renew = async (): Promise<HandoffTake | null> => {
      if (!sameScope()) return null;
      await apiJSON(offerPath(offerId, "release"), "POST", { token }).catch(() => undefined);
      if (!sameScope()) return null;
      const again = await apiJSON(offerPath(offerId, "take"), "POST", {}).catch(() => ({ error: {} }));
      if (!sameScope()) return null;
      if (typeof again?.token !== "string" || !again.token) {
        notify(takeRefusal(again?.error));
        return null;
      }
      token = again.token;
      return { offerId, token, renew, sameScope };
    };
    r = await launch({ offerId, token, renew, sameScope });
  } catch {
    // A launch that threw part-way may have created its session.
    r = { ok: false, unknown: true };
  } finally {
    if (!sameScope()) {
      // Neither the accept nor the release may go to another tenant. A create that was already
      // out reached the tenant it began under, whose CP settles the take itself; the token is
      // kept either way, so the next press there reconciles a create the CP could not settle
      // (an Agent that cannot confirm it) instead of taking the offer afresh.
      if (r.unknown || r.ok) lostTakes.set(offerId, token);
      if (r.ok && r.name) lostAccepts.set(offerId, { token, sessionName: r.name, scope: watch.key() });
    } else if (r.unknown) {
      lostTakes.set(offerId, token);
      notify(t("handoff.launch_unknown"), { kind: "error" });
    } else if (r.ok) {
      const d = await apiJSON(offerPath(offerId, "accept"), "POST", { sessionName: r.name || "", token }).catch(() => ({
        error: { message: t("err.network") },
      }));
      if (d?.error) {
        const e = d.error as HandoffErrorBody;
        notify(t("handoff.accept_unrecorded", { err: e.offerStatus || errText({ code: e.code, message: e.message }) }), { kind: "error" });
      }
    } else {
      // Best-effort: an unreleased take stops holding the offer after the CP's take window.
      // The CP keeps a take whose create reached the Agent unless the Agent itself refused it:
      // what read as a failure here (a gateway's error, say) may have made the session.
      const rel = await apiJSON(offerPath(offerId, "release"), "POST", { token }).catch(() => undefined);
      if ((rel?.error as HandoffErrorBody | undefined)?.code === "handoff_launch_unknown") {
        r = { ...r, unknown: true };
        lostTakes.set(offerId, token);
        notify(t("handoff.launch_unknown"), { kind: "error" });
      }
    }
    void useHandoffStore.getState().refresh();
  }
  return r;
}
