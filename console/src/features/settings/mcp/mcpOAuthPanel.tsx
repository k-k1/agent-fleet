import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useCallback, useEffect, useRef, useState } from "react";
import { useOAuthBoard } from "./mcpOAuthBoard.tsx";
import { errDetail, errText, type ApiError } from "../../../core/api/client.ts";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { fmtDateTime, DATETIME_FULL } from "../../../lib/intl.ts";
import { useT } from "../../../lib/i18n/index.ts";
import type { McpServer } from "./mcpWire.ts";
import { disconnectOAuth, fetchOAuthStatus, saveClientId, startSignIn } from "./mcpOAuthApi.ts";
import { EXCHANGE_RECHECKS, EXCHANGE_RECHECK_MS, signInFinished, signInStillOpen, stepUpRequest } from "./mcpOAuth.ts";
import type { SignInDone } from "./mcpOAuthSignal.ts";
import type { OAuthRegistration, OAuthReturn, OAuthState, OAuthStatus, Refusal } from "./mcpOAuth.ts";
import { clearSameTab, markSameTab, onSignInDone, outcomeKind, outcomeText, signInSubject } from "./mcpOAuthSignal.ts";
import { ScopeList } from "./mcpScopeList.tsx";
import { confirmCatalogIssuer, getCatalogVerdict } from "./mcpCatalogApi.ts";
import { BadgeView } from "./mcpCatalogBadge.tsx";
import { issuerHostOf, verdictIsFor } from "./mcpCatalogWire.ts";
import { isOk } from "../api.ts";
import type { ErrorReply } from "../api.ts";

// openSignInTab opens the tab the authorization server will be shown in. It has to run in the
// click's own task: the authorization URL only exists after an async start call, and a window
// opened after that await is popup-blocked (Safari in particular). The tab starts blank and is
// pointed at the URL later; opener is cut by hand because noopener would make window.open
// return null, leaving nothing to navigate. Null means the browser blocked it.
function openSignInTab(): Window | null {
  clearSameTab();
  let w: Window | null = null;
  try {
    w = window.open("about:blank", "_blank");
  } catch {
    return null;
  }
  if (w) {
    try {
      w.opener = null;
    } catch {
      /* cross-origin opener is read-only in some engines; the tab still works */
    }
  }
  return w;
}

// The Agent's refusal of an action aimed at a grant group the server has left (409).
const isGroupChanged = (e: ApiError | string | undefined) => typeof e === "object" && e?.code === "grant_group_changed";

// useOAuthFlow is the sign-in state of one OAuth server row (ADR 0119 P2): the Agent's status,
// and the actions that change it. The row, its panel and the connection-test report share one
// instance, so a sign-in started from the report is the same one the panel shows.
// guardGroup: the row or panel stands for a shared sign-in. Its actions then run only while the
// server still reports the grant group the member saw, because a tenant fetch or a switch can move
// the server to another group between the click and the call, and a Disconnect or a Sign in aimed
// at the group on screen must not land on the one the Agent now selects.
// onDefChanged: the definition itself changed here (a confirmed catalog issuer), so the list it came
// from has to be read again.
export function useOAuthFlow(s: McpServer, failedReturn?: OAuthReturn | null, guardGroup = false, onDefChanged?: () => void) {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const active = s.auth === "oauth" && s.transport === "http";
  // On the MCP tab the statuses live in the board, shared by the group panel and the rows of the
  // servers it covers; a row mounted alone (tests, other screens) keeps its own.
  const board = useOAuthBoard();
  const [ownStatus, setStatus] = useState<OAuthStatus | null>(null);
  const [ownErr, setStatusErr] = useState("");
  const status = board ? (board.statuses[s.id] ?? null) : ownStatus;
  const statusErr = board ? (board.errors[s.id] ?? "") : ownErr;
  const [busy, setBusy] = useState(false);
  // Set by a 409 client_id_needed: the issuer a client id has to be entered for.
  const [clientFor, setClientFor] = useState<string | null>(null);
  // Set when the client-id form is for a sign-in of this server alone that the member confirmed on a
  // group panel: what the resumed start keeps (the group digest they saw, the step-up scope).
  const [aloneRetry, setAloneRetry] = useState<{ grantGroup: string; scope?: string } | null>(null);
  const seq = useRef(0);
  // True while a sign-in started from this tab has not been seen to finish: only then does a
  // window focus re-read the status (a row per OAuth server would otherwise read on every focus).
  const awaiting = useRef(false);
  // Guards double clicks: React's busy state is not visible to a second click in the same tick.
  const inFlight = useRef(false);

  // The registration path the sign-in started from this tab used; a failed finish of a CIMD one
  // keeps the DCR retry on offer even though the Agent has already consumed its pending record.
  const startedReg = useRef<OAuthRegistration | undefined>(undefined);
  const [failedCimd, setFailedCimd] = useState(false);
  // A completion notice is being checked against the status. The latest notice that arrives meanwhile
  // is kept and checked after it: it may be the real outcome behind a stray failure notice.
  const checking = useRef(false);
  const queued = useRef<{ d: SignInDone; attempt: number } | null>(null);
  // The pending read again of a failure notice met during an exchange, and the check it runs: the
  // newest effect's, since the effect is set up again whenever what it closes over changes.
  const recheck = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const checkRef = useRef<(d: SignInDone, tries: number, attempt: number) => void>(() => {});
  // Counts the sign-ins started from this tab: a notice, read or timer of an earlier one is not
  // applied to a later one.
  const attempt = useRef(0);

  const boardLoad = board?.load;
  const boardLoadAll = board?.loadAll;
  const markPending = board?.markPending;
  // False once the tab (or a tenant / member switch that remounts it) is gone: an action that was
  // waiting for the member's confirmation must not go on to write.
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
      clearTimeout(recheck.current);
    };
  }, []);
  // The server a sign-in was started for. The panel may move to another member of the group (or
  // vanish) before the sign-in returns; the return still names this one.
  const startedFor = useRef("");
  const startedWas = useRef<OAuthStatus | null>(null);
  const shownGroup = status?.grantGroup;
  // endWait ends the wait of the sign-in started from this tab once, whichever read saw it finish
  // (a notice's, a focus re-read, a refresh), and says "Signed in" when this hook says outcomes itself.
  // On the board the board says it, from its own reads (loadAll), and this only stops waiting.
  const endWait = useRef<(st: OAuthStatus | null) => void>(() => {});
  endWait.current = (st) => {
    if (!awaiting.current || !alive.current) return;
    awaiting.current = false;
    clearTimeout(recheck.current);
    queued.current = null;
    if (!board) toast(outcomeText(tr, "ok", signInSubject(tr, s.label || s.name, st)), { kind: "success" });
  };
  const reload = useCallback(async (): Promise<OAuthStatus | null> => {
    if (!active) return null;
    // Only the sign-in awaited when the read began is judged by it: one started while it was out
    // began from a grant this answer may already have replaced.
    const at = attempt.current;
    const ended = (r: OAuthStatus | null) => at === attempt.current && signInFinished(r, startedWas.current);
    if (boardLoad) {
      const r = await boardLoad(s.id);
      if (ended(r)) endWait.current(r);
      return r;
    }
    const mine = ++seq.current;
    // A transport failure is a read error like any other: shown with its reload button, and the
    // caller (a notice being checked) reads again instead of stopping.
    const r = await fetchOAuthStatus(s.id).catch((e: unknown) => ({ error: e instanceof Error ? e.message : String(e) }));
    if (mine !== seq.current) return null; // a newer read is in flight
    if ("error" in r) {
      setStatusErr(errText(r.error));
      return null;
    }
    setStatusErr("");
    setStatus(r);
    if (ended(r)) endWait.current(r);
    return r;
  }, [active, s.id, boardLoad]);
  // After a change of the grant (sign-in finished, disconnect): this server and every server that
  // shares the grant, so no row keeps the state from before. A plain reload() is this server only.
  const refresh = useCallback(async (): Promise<OAuthStatus | null> => {
    if (boardLoadAll) {
      const at = attempt.current;
      const all = await boardLoadAll();
      const st = all[s.id] ?? null;
      if (at === attempt.current && signInFinished(st, startedWas.current)) endWait.current(st);
      return st;
    }
    return reload();
  }, [reload, boardLoadAll, s.id]);
  // A different member (a group panel moving to another representative) starts without the
  // previous one's client-id form: it was for that server.
  useEffect(() => {
    setClientFor(null);
    setAloneRetry(null);
  }, [s.id]);
  // The board reads every server's status itself.
  useEffect(() => {
    if (!boardLoad) void reload();
  }, [reload, boardLoad]);

  // The sign-in finishes in another tab. Only that tab's outcome for THIS server is acted on.
  useEffect(() => {
    if (!active) return;
    // A notice is a hint, never proof: it is acted on only while a sign-in started from this tab
    // is awaited (anyone can open a made-up return URL in another tab), and "Signed in" is said
    // only once the status read agrees. `st` is the status of the server the sign-in was started
    // for, which is not necessarily the one this hook now stands for (a group panel changes its
    // representative).
    const mine = (server: string) => server === s.id || server === startedFor.current;
    const confirm = (d: SignInDone, st: OAuthStatus | null, quiet = false) => {
      const finished = signInFinished(st, startedWas.current);
      // Named only when the notice is about this hook's own server; the board path names it on the tab.
      const subject = d.server === s.id ? signInSubject(tr, s.label || s.name, st) : undefined;
      if (finished) {
        // Whatever the notice said: the status shows the new grant (the read that found it has
        // usually ended the wait and said so already).
        if (quiet) awaiting.current = false;
        else endWait.current(st);
        return;
      }
      if (d.outcome === "ok") return; // not finished yet: keep waiting, the focus re-read tries again
      // A failure is confirmed the same way: the callback consumes the Agent's pending record
      // and then exchanges the code, so a record still there, an exchange still running (or an
      // unreadable status, or a connection) means the notice is made up or belongs to an earlier
      // attempt, and the wait goes on.
      // (An old grant still reading connected is a failed re-sign-in: the started sign-in is gone.)
      if (!st || finished || signInStillOpen(st)) return;
      awaiting.current = false;
      board?.clearPending(startedFor.current || s.id);
      if (startedReg.current === "cimd") setFailedCimd(true);
      if (!quiet) toast(outcomeText(tr, d.outcome, subject), { kind: outcomeKind(d.outcome) });
    };
    if (board) {
      // The board does the re-reading (once per notice, on focus too) and says the outcome itself,
      // because this hook may be gone by then (its panel is rebuilt when the group changes); here
      // only the DCR retry offer, which belongs to this hook's server, is kept.
      return board.onNotice((d, all) => {
        if (!mine(d.server) || !awaiting.current || checking.current) return;
        checking.current = true;
        try {
          confirm(d, all[startedFor.current || s.id] ?? null, true);
        } finally {
          checking.current = false;
        }
      });
    }
    // `at` is the sign-in the notice arrived for: a later start makes everything of it moot.
    const check = (d: SignInDone, tries: number, at: number) => {
      if (checking.current) {
        queued.current = { d, attempt: at };
        return;
      }
      checking.current = true;
      void (async () => {
        let again = false;
        try {
          const st = await reload();
          if (!alive.current) return;
          // A notice of an earlier sign-in decides nothing; one queued meanwhile is still checked.
          if (at === attempt.current) {
            confirm(d, st);
            // A failure notice read while the Agent exchanges a code is not decided yet: the outcome
            // may never be told again (the Control Plane can give up on the callback before the Agent
            // has), so the status is read again. So is one whose read was superseded by a newer one
            // (a focus re-read) or failed: that read decided nothing.
            again = awaiting.current && d.outcome !== "ok" && (!st || st.exchanging === true) && tries > 0;
          }
        } finally {
          checking.current = false;
        }
        const next = queued.current;
        queued.current = null;
        if (next && awaiting.current && next.attempt === attempt.current) check(next.d, EXCHANGE_RECHECKS, next.attempt);
        if (again) {
          clearTimeout(recheck.current);
          recheck.current = setTimeout(() => {
            if (alive.current && awaiting.current && at === attempt.current) checkRef.current(d, tries - 1, at);
          }, EXCHANGE_RECHECK_MS);
        }
      })();
    };
    checkRef.current = check;
    const off = onSignInDone((d) => {
      if (mine(d.server) && awaiting.current) check(d, EXCHANGE_RECHECKS, attempt.current);
    });
    const wake = () => {
      if (awaiting.current && document.visibilityState !== "hidden") void reload();
    };
    window.addEventListener("focus", wake);
    document.addEventListener("visibilitychange", wake);
    return () => {
      off();
      window.removeEventListener("focus", wake);
      document.removeEventListener("visibilitychange", wake);
    };
  }, [active, s.id, s.label, s.name, board, reload, toast, tr]);

  // Opens the authorization server in a new tab, so the Console stays where it is. `pre` is a
  // tab the caller already opened inside its own click; without one this opens it, which only
  // works when signIn runs synchronously from the click. A blocked tab falls back to this tab.
  const signIn = useCallback(
    async (opts: { registration?: "dcr" | "cimd" | "preregistered"; scope?: string; alone?: boolean } = {}, pre?: Window | null) => {
      if (inFlight.current) {
        pre?.close();
        return;
      }
      // Every start path goes through here (the button, the DCR retry, the resume after a client
      // id is saved), and the Agent adds the recorded step-up scope to a start that carries none:
      // so on a needs-more-permission row the scope is checked, and sent, whichever way it started.
      if (status?.state === "needs_more_permission") {
        const su = stepUpRequest(status);
        if (!su.ok) {
          pre?.close();
          toast(tr(su.reason === "too_long" ? "mcp.oauth_stepup_too_long" : "mcp.oauth_stepup_invalid"));
          return;
        }
        opts = { ...opts, scope: opts.scope ?? su.scope };
      }
      inFlight.current = true;
      setFailedCimd(false);
      const tab = pre === undefined ? openSignInTab() : pre;
      setBusy(true);
      try {
        if (guardGroup && boardLoad) {
          const cur = await boardLoad(s.id);
          if (!alive.current || cur?.grantGroup !== shownGroup) {
            tab?.close();
            if (alive.current) toast(tr("mcp.oauth_group_changed"), { kind: "info" });
            return;
          }
        }
        // A tenant or member switch while the member was confirming or the group was re-read: the
        // headers of this call would be the new member's.
        if (!alive.current) {
          tab?.close();
          return;
        }
        // The Agent checks the group again at the moment it acts: the re-read above narrows the
        // window, the digest closes it.
        const r = await startSignIn(s.id, guardGroup && shownGroup ? { ...opts, grantGroup: shownGroup } : opts);
        if (!alive.current) {
          tab?.close();
          return;
        }
        if ("error" in r) {
          tab?.close();
          if (r.error.code === "grant_group_changed") {
            toast(tr("mcp.oauth_group_changed"), { kind: "info" });
            await refresh();
            return;
          }
          if (r.error.code === "shared_signin_unavailable" && guardGroup && shownGroup && !opts.alone) {
            // Still the same group, but this start cannot be its sign-in (another issuer found, or the
            // set no longer fits): reloading reads the same, so the member picks. Alone is a sign-in of
            // this server only; the Agent still checks it against the group they saw.
            const again = await askConfirm({
              title: tr("mcp.oauth_alone_title", { name: s.label || s.name }),
              body: tr("mcp.oauth_alone_body"),
              confirmLabel: tr("mcp.oauth_alone_confirm"),
            });
            if (again && alive.current) {
              inFlight.current = false;
              await signIn({ ...opts, alone: true }, undefined);
            }
            return;
          }
          if (r.error.code === "catalog_issuer_changed" && r.error.issuer && s.catalogRef) {
            // Nothing was registered or redirected (ADR 0150 decision 5): the member sees the new
            // issuer with mcporigin's verdict read now, and only a confirmation records it. The policy
            // is not applied here (confirming is not an add), so a Warning is shown, not refused.
            const issuer = r.error.issuer;
            const ref = s.catalogRef;
            const v = await getCatalogVerdict(ref.name, ref.version, ref.remoteIndex).catch(
              (e: unknown): ErrorReply => ({ error: { message: e instanceof Error ? e.message : String(e) } }),
            );
            if (!alive.current) return;
            // A verdict is shown only for the remote the definition was added from; what mcporigin
            // observed is stated against the new issuer, never in place of it.
            const read = isOk(v);
            const same = read && verdictIsFor(v, ref);
            const host = issuerHostOf(issuer);
            const observed = same ? (v.issuerHost ?? "").toLowerCase() : "";
            const again = await askConfirm({
              title: tr("mcp.catalog_issuer_title"),
              body: (
                <div className="mcp-catalog-issuer">
                  <p>{tr("mcp.catalog_issuer_body", { name: s.label || s.name, issuer })}</p>
                  {ref.noOAuth && <p className="muted">{tr("mcp.catalog_issuer_was_none")}</p>}
                  <p className="muted">{tr("mcp.catalog_issuer_verdict")}</p>
                  {!read ? (
                    <p className="ps-note ps-note-warn" data-issuer-note="unread">
                      {tr("mcp.catalog_issuer_verdict_failed", { msg: errText(v?.error) })}
                    </p>
                  ) : !same ? (
                    <p className="ps-note ps-note-warn" data-issuer-note="other-target">
                      {tr("mcp.catalog_issuer_other_target")}
                    </p>
                  ) : (
                    <>
                      <BadgeView remote={v} issuerLine={false} />
                      <p className={observed === host ? "muted" : "ps-note ps-note-warn"} data-issuer-note={observed === host ? "same" : observed ? "other" : "none"}>
                        {observed === host
                          ? tr("mcp.catalog_issuer_observed_same", { host })
                          : observed
                            ? tr("mcp.catalog_issuer_observed_other", { observed, host })
                            : tr("mcp.catalog_issuer_observed_none")}
                      </p>
                    </>
                  )}
                </div>
              ),
              confirmLabel: tr("mcp.catalog_issuer_confirm"),
              danger: !same || v.badge.kind === "warning" || observed !== host,
            });
            if (!again || !alive.current) return;
            const rec = await confirmCatalogIssuer(s.id, issuer);
            if (!alive.current) return;
            if (!isOk(rec)) {
              toast(tr("mcp.catalog_issuer_failed", { msg: errText(rec?.error) }), { kind: "warn" });
              return;
            }
            // The retry opens its tab after the confirmation, outside the first click: where the
            // browser no longer allows a new tab there, signIn continues in this tab.
            // The definition is OAuth now (a "no OAuth" one included): the list reads it again.
            onDefChanged?.();
            inFlight.current = false;
            await signIn(opts, undefined);
            return;
          }
          if (r.error.code === "client_id_needed" && r.error.issuer) {
            // A shared sign-in uses the tenant's client; the member's own client id belongs to one
            // server's own sign-in and is asked for on that server's panel only.
            // Only a confirmed sign-in of this server alone may ask for it, on this row's form.
            if (guardGroup && opts.alone && shownGroup) {
              setAloneRetry({ grantGroup: shownGroup, scope: opts.scope });
              setClientFor(r.error.issuer);
            } else if (guardGroup) toast(tr("mcp.oauth_group_client_needed"), { kind: "warn" });
            else setClientFor(r.error.issuer);
            return;
          }
          // errDetail: the Agent's bad_request carries the reason (e.g. the server's scope
          // list is invalid) that the generic err.bad_request wording alone would hide.
          toast(tr("mcp.oauth_signin_failed", { msg: errDetail(r.error) }));
          return;
        }
        attempt.current++;
        clearTimeout(recheck.current);
        queued.current = null;
        startedReg.current = r.registration;
        startedFor.current = s.id;
        startedWas.current = status;
        markPending?.(s.id);
        if (tab) {
          if (tab.closed) return; // the member closed it: they changed their mind
          tab.location.href = r.authorizeUrl;
          awaiting.current = true;
          toast(tr("mcp.oauth_newtab_note"), { kind: "info" });
          return;
        }
        toast(tr("mcp.oauth_popup_blocked"), { kind: "warn" });
        markSameTab();
        window.location.assign(r.authorizeUrl);
      } catch (e) {
        tab?.close();
        toast(tr("mcp.oauth_signin_failed", { msg: errText(e instanceof Error ? e.message : String(e)) }));
      } finally {
        inFlight.current = false;
        setBusy(false);
      }
    },
    [s.id, s.label, s.name, s.catalogRef, status, toast, tr, askConfirm, guardGroup, boardLoad, shownGroup, markPending, refresh, onDefChanged],
  );

  const submitClient = useCallback(
    async (clientId: string, secret: string) => {
      if (!clientFor || inFlight.current) return;
      if (aloneRetry && (!boardLoad || shownGroup !== aloneRetry.grantGroup)) {
        // The group on screen is not the one the member confirmed this for.
        setClientFor(null);
        setAloneRetry(null);
        toast(tr("mcp.oauth_group_changed"), { kind: "info" });
        return;
      }
      inFlight.current = true;
      const tab = openSignInTab(); // still inside the click: the save below would outlive it
      setBusy(true);
      let saved = false;
      try {
        const r = await saveClientId(s.id, clientFor, clientId, secret);
        if (r.error) {
          toast(tr("mcp.save_failed", { msg: errText(r.error) }));
          return;
        }
        setClientFor(null);
        saved = true;
      } finally {
        inFlight.current = false;
        setBusy(false);
        if (!saved || !alive.current) tab?.close();
      }
      if (!alive.current) return; // switched while the client id was being saved: not this member's sign-in
      if (aloneRetry) {
        // The save took time: the group may have moved. The start checks it again (signIn re-reads
        // and sends the digest), and a different group than the confirmed one is refused here.
        setAloneRetry(null);
        const cur = boardLoad ? await boardLoad(s.id) : null;
        if (!alive.current || cur?.grantGroup !== aloneRetry.grantGroup) {
          tab?.close();
          if (alive.current) toast(tr("mcp.oauth_group_changed"), { kind: "info" });
          return;
        }
        await signIn({ scope: aloneRetry.scope, alone: true }, tab);
        return;
      }
      await signIn({}, tab); // the stored client id is first in the registration order
    },
    [clientFor, aloneRetry, boardLoad, shownGroup, s.id, signIn, toast, tr],
  );

  const disconnect = useCallback(async () => {
    const ok = await askConfirm({
      title: tr("mcp.oauth_disc_title", { name: s.label || s.name }),
      body: tr("mcp.oauth_disc_body"),
      confirmLabel: tr("mcp.oauth_disc_confirm"),
      danger: true,
    });
    if (!ok || !alive.current) return;
    setBusy(true);
    try {
      if (guardGroup && boardLoad) {
        const cur = await boardLoad(s.id);
        if (!alive.current || cur?.grantGroup !== shownGroup) {
          if (alive.current) toast(tr("mcp.oauth_group_changed"), { kind: "info" });
          return;
        }
      }
      const r = await disconnectOAuth(s.id, guardGroup ? shownGroup : undefined);
      if (isGroupChanged(r.error)) {
        toast(tr("mcp.oauth_group_changed"), { kind: "info" });
        await refresh();
        return;
      }
      if (r.error) {
        toast(tr("mcp.save_failed", { msg: errText(r.error) }));
        return;
      }
      toast(tr("mcp.oauth_disconnected", { name: s.label || s.name }), { kind: "success" });
      await refresh();
    } finally {
      setBusy(false);
    }
  }, [askConfirm, refresh, guardGroup, boardLoad, shownGroup, s.id, s.label, s.name, toast, tr]);

  // The DCR retry is offered after a CIMD sign-in that did not finish: either the redirect said
  // so, or the Agent still holds the unfinished attempt. Not once the sign-in has ended in a grant: a
  // connected server that is still being signed in again (or whose re-sign-in failed) still offers it.
  const cimdUnfinished =
    !guardGroup &&
    ((!signInFinished(status, startedWas.current) && (status?.pendingRegistration === "cimd" || failedCimd)) ||
      // A same-tab sign-in (pop-up blocked) that failed comes back to a freshly mounted Console that no
      // longer knows which grant it started from: the failed return itself is the evidence, for as long
      // as no sign-in was started from this mount (that one is judged against its own start).
      (failedReturn?.server === s.id && failedReturn.registration === "cimd" && (status?.state !== "connected" || !startedFor.current)));

  // A sign-in the Agent still holds and nothing came back for (the authorization server may have
  // refused the client on its own error page, where it cannot redirect to us).
  const unfinished = !!status?.pendingRegistration;

  return { active, targets: s.targets, status, unfinished, statusErr, busy, serverName: s.label || s.name, clientFor, setClientFor, aloneRetry, setAloneRetry, signIn, submitClient, disconnect, reload, cimdUnfinished, loading: !!board && !status && !statusErr };
}

export type OAuthFlow = ReturnType<typeof useOAuthFlow>;

const STATE_LABEL = {
  not_signed_in: "mcp.oauth_state_not_signed_in",
  connected: "mcp.oauth_state_connected",
  sign_in_again: "mcp.oauth_state_sign_in_again",
  needs_more_permission: "mcp.oauth_state_needs_more_permission",
} as const satisfies Record<OAuthState, string>;

const REG_LABEL = {
  preregistered: "mcp.oauth_reg_path_preregistered",
  tenant: "mcp.oauth_reg_path_tenant",
  cimd: "mcp.oauth_reg_cimd",
  dcr: "mcp.oauth_reg_dcr",
} as const satisfies Record<OAuthRegistration, string>;

const RELAY_NOTE = {
  not_signed_in: "mcp.oauth_relay_note_not_signed_in",
  connected: "mcp.oauth_relay_note_connected",
  sign_in_again: "mcp.oauth_relay_note_again",
  needs_more_permission: "mcp.oauth_relay_note_connected",
} as const satisfies Record<OAuthState, string>;

// stepUpHidden: the server's latest refusal was for a permission its tenant does not distribute. A
// step-up recorded for an earlier tool is not offered next to that, where the approval would read as
// the answer to it; the set-change repair (setChange) is a separate condition and stays.
export const stepUpHidden = (st: OAuthStatus | null | undefined) => st?.lastRefusal?.kind === "scope_not_distributed";

// The servers one shared sign-in covers, when the panel stands for all of them rather than one.
export interface OAuthGroupInfo {
  names: string[];
  // No member receives the grant in any session: promising session use would be wrong.
  noTarget: boolean;
  // No member can start a sign-in from the panel: "off" = every member is switched off (a sign-in
  // asks for the enabled ones only), "rows" = none that is on is covered, so each uncovered row
  // carries the fix. The state and Disconnect remain.
  block?: "off" | "rows";
  // The id of the line that names the members: the group card's nested list is labelled by it.
  headingId?: string;
}

// OAuthPanel is the sign-in block of an OAuth row, or of a whole shared sign-in (`group`): state,
// what was granted, and the buttons.
export function OAuthPanel({ flow, group }: { flow: OAuthFlow; group?: OAuthGroupInfo }) {
  const tr = useT();
  const { status, statusErr, busy, clientFor } = flow;
  // On the MCP tab the first read has not answered yet: nothing is said rather than "Not signed
  // in", which the answer may contradict a moment later.
  if (!flow.active || flow.loading) return null;
  // A step-up is one server's (its row offers it), so it does not change the state of the shared
  // sign-in the group panel stands for; a change of the set (setChange) still does.
  const rawState = status?.state ?? "not_signed_in";
  const state: OAuthState = (group || stepUpHidden(status)) && rawState === "needs_more_permission" && !status?.setChange ? "connected" : rawState;
  const signedIn = state === "connected" || state === "sign_in_again" || state === "needs_more_permission";
  const again = state === "sign_in_again";
  const stepUp = stepUpRequest(status);
  // The last call of this server was refused: the grant is valid but the server is not working, so
  // the card is drawn as a warning rather than green. A shared sign-in's panel stands for several
  // servers and a refusal is one server's, so its rows carry theirs (RefusalNote).
  const refusal = group ? undefined : status?.lastRefusal;
  const refusedConnected = !!refusal && state === "connected";
  // Only a missing permission is what a new sign-in fixes; the other kinds say that it does not.
  const signInFixes = refusal?.kind === "insufficient_scope";
  // A grant on a server no target receives is kept but unused: promising session use would be wrong.
  const noTarget = group ? group.noTarget : !flow.targets?.assistant && !flow.targets?.session;
  // A set change may hold the server back from sessions (it joined the shared sign-in or moved),
  // which the connected wording would deny.
  const setChange = state === "needs_more_permission" && !!status?.setChange;
  const relayNote =
    signedIn && state !== "sign_in_again" && noTarget
      ? "mcp.oauth_relay_note_no_target"
      : setChange
        ? "mcp.oauth_relay_note_set_change"
        : RELAY_NOTE[state];
  return (
    <div
      className={"mcp-oauth mcp-oauth-" + state + (group ? " mcp-oauth-group" : "") + (refusal ? " mcp-oauth-refused" : "")}
      data-testid={group ? "mcp-oauth-group-panel" : "mcp-oauth-panel"}
      data-state={state}
      data-refused={refusal?.kind}
    >
      {group && status?.groupLabel && (
        <div data-testid="mcp-oauth-group-name">
          <strong>{status.groupLabel}</strong>
        </div>
      )}
      {group && (
        <div className="muted" id={group.headingId} data-testid="mcp-oauth-group-members">
          {tr("mcp.oauth_group_members", { count: group.names.length, names: group.names.join(", ") })}
        </div>
      )}
      <div className="mcp-oauth-head">
        <span className="mcp-oauth-state">
          {tr(STATE_LABEL[state])}
          {refusedConnected && (
            <span className="mcp-oauth-flag" data-testid="mcp-oauth-flag">
              {" · "}
              {tr("mcp.oauth_state_refused")}
            </span>
          )}
        </span>
        <span className="mcp-actions">
          {/* "Sign in" beside "Connected" would read as not signed in, so a connected row offers the
              re-consent only as "Sign in again" (it replaces the grant when it finishes; an abandoned
              attempt keeps the old one). It is the primary action when the refusal says a permission is
              missing, which is what it fixes. */}
          {/* Only a server the Agent reports connected: a shared panel drawn as connected over a
              representative that has its own step-up pending would send that scope with this start. */}
          {state === "connected" && rawState === "connected" && !group?.block && (
            <button
              className={(signInFixes ? "primary" : "ghost") + " mcp-btn"}
              disabled={busy}
              title={tr("mcp.oauth_again_hint")}
              onClick={() => void flow.signIn()}
            >
              {tr("mcp.oauth_btn_signin_again")}
            </button>
          )}
          {state === "needs_more_permission" && !group?.block && (
            // The relay recorded the scope the server challenged for; the new sign-in asks for it
            // on top of what is already granted, since the new grant replaces the old one. It is the
            // only sign-in button here: the Agent adds the recorded scope to a scope-less start
            // itself, so a plain Sign in again would be the same request without this check.
            <button
              className="primary mcp-btn"
              disabled={busy || !stepUp.ok}
              onClick={() => stepUp.ok && void flow.signIn({ scope: stepUp.scope })}
            >
              {tr("mcp.oauth_btn_stepup")}
            </button>
          )}
          {state !== "connected" && state !== "needs_more_permission" && !group?.block && (
            <button className="primary mcp-btn" disabled={busy} onClick={() => void flow.signIn()}>
              {again ? tr("mcp.oauth_btn_signin_again") : tr("mcp.oauth_btn_signin")}
            </button>
          )}
          {signedIn && (
            <button className="ghost danger mcp-btn" disabled={busy} onClick={() => void flow.disconnect()}>
              {tr("mcp.oauth_btn_disconnect")}
            </button>
          )}
        </span>
      </div>
      
      {!group && <RefusalNote refusal={refusal} />}
      {statusErr && (
        <div className="ps-note ps-note-warn" data-testid="mcp-oauth-status-error">
          <div>{tr("mcp.oauth_status_failed", { msg: statusErr })}</div>
          <button className="ghost mcp-btn" onClick={() => void flow.reload()}>
            {tr("mcp.oauth_btn_reload")}
          </button>
        </div>
      )}
      {state === "connected" && (
        <div className="muted">
          {status?.expiresAt ? <div>{tr("mcp.oauth_expires", { when: fmtDateTime(status.expiresAt * 1000, DATETIME_FULL) })}</div> : null}
          {status?.scopes && status.scopes.length > 0 && (
            <ScopeList scopes={status.scopes} inlineKey="mcp.oauth_granted_scopes" summaryKey="mcp.oauth_granted_scopes_summary" />
          )}
        </div>
      )}
      {group?.block && (
        <p className="ps-note" data-testid={group.block === "off" ? "mcp-oauth-group-all-off" : "mcp-oauth-group-fix-rows"}>
          {tr(group.block === "off" ? "mcp.oauth_group_all_off" : "mcp.oauth_group_fix_rows")}
        </p>
      )}
      {state === "sign_in_again" && <p className="ps-note ps-note-warn">{tr("mcp.oauth_again_note")}</p>}
      {state === "needs_more_permission" && !setChange && (
        <p className="ps-note ps-note-warn">{tr("mcp.oauth_step_note", { scope: status?.stepUpScope || "?" })}</p>
      )}
      {setChange && (
        <p className="ps-note ps-note-warn" data-testid="mcp-oauth-set-change">
          {tr("mcp.oauth_set_change_note")}
        </p>
      )}
      {!group && status?.sharedWith && status.sharedWith.length > 0 && (
        <p className="muted" data-testid="mcp-oauth-shared">
          {tr("mcp.oauth_shared_with", { names: status.sharedWith.join(", ") })}
        </p>
      )}
      {state === "needs_more_permission" && !stepUp.ok && (
        <p className="ps-note ps-note-warn" data-testid="mcp-oauth-stepup-refused">
          {tr(stepUp.reason === "too_long" ? "mcp.oauth_stepup_too_long" : "mcp.oauth_stepup_invalid")}
        </p>
      )}
      {signedIn && status?.issuer && <div className="muted mono">{tr("mcp.oauth_as", { issuer: status.issuer })}</div>}
      {signedIn && status?.registration && (
        <div className="muted" data-testid="mcp-oauth-registration">
          {tr("mcp.oauth_reg_used", { path: tr(REG_LABEL[status.registration]) })}
        </div>
      )}
      <p className="muted" data-testid="mcp-oauth-relay-note">
        {tr(relayNote)}
      </p>
      {(flow.unfinished || flow.cimdUnfinished) && !(clientFor && !group) && (
        <div className="ps-note" data-testid="mcp-oauth-unfinished">
          <div>{flow.unfinished ? tr("mcp.oauth_unfinished_lead") : tr("mcp.oauth_dcr_note")}</div>
          <ul className="mcp-oauth-next">
            <li>{tr("mcp.oauth_unfinished_retry")}</li>
            {flow.cimdUnfinished && <li>{tr("mcp.oauth_unfinished_dcr")}</li>}
            <li>{tr("mcp.oauth_unfinished_trust")}</li>
          </ul>
          {flow.cimdUnfinished && (
            <button className="primary mcp-btn" disabled={busy} onClick={() => void flow.signIn({ registration: "dcr" })}>
              {tr("mcp.oauth_btn_dcr")}
            </button>
          )}
        </div>
      )}
      {clientFor && (!group || flow.aloneRetry) && (
        <ClientIdForm
          issuer={clientFor}
          serverName={flow.aloneRetry ? flow.serverName : undefined}
          busy={busy}
          onSubmit={flow.submitClient}
          onCancel={() => {
            flow.setClientFor(null);
            flow.setAloneRetry(null);
          }}
        />
      )}
    </div>
  );
}

function ClientIdForm({
  issuer,
  serverName,
  busy,
  onSubmit,
  onCancel,
}: {
  issuer: string;
  // Named when the form is for one server of a shared sign-in, signed in on its own.
  serverName?: string;
  busy: boolean;
  onSubmit: (id: string, secret: string) => Promise<void>;
  onCancel: () => void;
}) {
  const tr = useT();
  const [id, setId] = useState("");
  const [secret, setSecret] = useState("");
  return (
    <div className="mcp-oauth-client" data-testid="mcp-oauth-client">
      <div className="mcp-oauth-state">{tr("mcp.oauth_client_title")}</div>
      {serverName && <p className="ps-note" data-testid="mcp-oauth-client-for">{tr("mcp.oauth_client_for", { name: serverName })}</p>}
      <p className="ps-note">{tr("mcp.oauth_client_hint", { issuer })}</p>
      <input {...NO_AUTOFILL}
        className="cinput mono"
        aria-label={tr("mcp.oauth_client_id")}
        placeholder={tr("mcp.oauth_client_id")}
        value={id}
        onChange={(e) => setId(e.target.value)}
      />
      <input
        className="cinput"
        type="password"
        {...NO_AUTOFILL}
        aria-label={tr("mcp.oauth_client_secret")}
        placeholder={tr("mcp.oauth_client_secret")}
        value={secret}
        onChange={(e) => setSecret(e.target.value)}
      />
      <div className="mcp-actions">
        <button className="primary mcp-btn" disabled={busy || id.trim() === ""} onClick={() => void onSubmit(id, secret)}>
          {tr("mcp.oauth_btn_client_save")}
        </button>
        <button className="ghost mcp-btn" onClick={onCancel}>
          {tr("common.cancel")}
        </button>
      </div>
    </div>
  );
}

// GroupOAuthPanel is the one panel of a shared sign-in. It acts through `rep`, a member the grant
// covers; the Agent applies Sign in and Disconnect to every member, and the board re-reads them all.
// Its actions run only while `rep` still reports the group the panel was drawn for.
export function GroupOAuthPanel({ rep, members, block, headingId }: { rep: McpServer; members: McpServer[]; block?: "off" | "rows"; headingId?: string }) {
  const flow = useOAuthFlow(rep, undefined, true);
  const noTarget = members.every((m) => !m.targets?.assistant && !m.targets?.session);
  return (
    <OAuthPanel flow={flow} group={{ names: members.map((m) => m.label || m.name), noTarget, block, headingId }} />
  );
}

// OAuthRowDiff is all a member row of a shared sign-in says about it: that the grant does not
// cover this server as it is now (it joined later, or its scopes grew), and the one action that
// fixes it. Everything else is the group panel's.
export function OAuthRowDiff({ flow, enabled }: { flow: OAuthFlow; enabled: boolean }) {
  const tr = useT();
  const { status, busy } = flow;
  // Either the grant does not cover this server as it is now, or this server's own tool asked for a
  // permission (a step-up is kept per server: no other member is told about it).
  const asked = status?.state === "needs_more_permission" && !status.setChange && !stepUpHidden(status);
  const aloneForm = !!flow.clientFor && !!flow.aloneRetry;
  if (!flow.active || !(status?.setChange || asked || aloneForm)) return null;
  const stepUp = stepUpRequest(status);
  return (
    <div className="mcp-oauth-diff ps-note ps-note-warn" data-testid="mcp-oauth-row-diff">
      <span>{asked ? tr("mcp.oauth_row_stepup", { scope: status?.stepUpScope || "?" }) : tr("mcp.oauth_row_not_covered")}</span>
      {!enabled && <span data-testid="mcp-oauth-row-off">{tr("mcp.oauth_row_off")}</span>}
      {enabled && <button className="primary mcp-btn" disabled={busy || !stepUp.ok} onClick={() => stepUp.ok && void flow.signIn({ scope: stepUp.scope })}>
        {tr("mcp.oauth_btn_stepup")}
      </button>}
      {enabled && !stepUp.ok && <span data-testid="mcp-oauth-stepup-refused">{tr(stepUp.reason === "too_long" ? "mcp.oauth_stepup_too_long" : "mcp.oauth_stepup_invalid")}</span>}
      {aloneForm && (
        // This row's confirmed sign-in alone needs a client id of its own: the row is where it was asked.
        <ClientIdForm
          issuer={flow.clientFor!}
          serverName={flow.serverName}
          busy={busy}
          onSubmit={flow.submitClient}
          onCancel={() => {
            flow.setClientFor(null);
            flow.setAloneRetry(null);
          }}
        />
      )}
    </div>
  );
}

// refusalText says in the member's words why an upstream refused a call, with what to do about it.
// Everything shown comes from the closed set of kinds and two values the Agent validated; the
// upstream's own message is never shown.
export function refusalText(tr: ReturnType<typeof useT>, r: Refusal): string {
  switch (r.kind) {
    case "service_disabled":
      return r.service ? tr("mcp.refusal_service_disabled", { service: r.service }) : tr("mcp.refusal_service_disabled_any");
    case "insufficient_scope":
      return r.scope ? tr("mcp.refusal_insufficient_scope", { scope: r.scope }) : tr("mcp.refusal_insufficient_scope_any");
    case "scope_not_distributed":
      return tr("mcp.refusal_scope_not_distributed");
    default:
      return tr("mcp.refusal_permission_denied");
  }
}

// RefusalNote is the line a server row shows under its sign-in when the upstream last refused a call
// of it: "Connected" alone would read as working. It stays until a later call goes through.
export function RefusalNote({ refusal }: { refusal?: Refusal }) {
  const tr = useT();
  if (!refusal) return null;
  return (
    <p className="ps-note ps-note-warn" data-testid="mcp-refusal" data-kind={refusal.kind}>
      {refusalText(tr, refusal)}
      {refusal.at > 0 && <span className="muted"> {fmtDateTime(refusal.at * 1000, DATETIME_FULL)}</span>}
    </p>
  );
}
