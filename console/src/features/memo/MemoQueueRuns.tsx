// The latest runs of one auto-run category, inline under its header (the left-pane twin of the
// schedule run list). Read-only: "Run now", the tidy history and the full list stay in the
// deliveries dialog, reached through "show all". It is mounted only while the category's list is
// expanded, so a collapsed category reads nothing and the memo section's own poll stays free of
// deliveries.
import { useCallback, useEffect, useRef, useState } from "react";
import { useInterval } from "../../lib/useInterval.ts";
import { Icon } from "../../ui/Icon.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { fmtDateTime } from "../../lib/intl.ts";
import { openSessionChat } from "../sessions/open.ts";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import type { MemoDelivery } from "../../types/memo.ts";
import { memoQueueDeliveries } from "./api.ts";
import { canEndRun, confirmEndRun, refocusAfterEnd } from "./runEnd.ts";
import { answerWords, deferWords, deliveryStateKey, firstTurnWords, heldNames, heldWords, readDeliveries, refusalText } from "./queues.ts";

const POLL_MS = 30000;
const SHOWN = 5;

export function MemoQueueRuns({ categoryId, onShowAll }: { categoryId: string; onShowAll: () => void }) {
  const tr = useT();
  const askConfirm = useConfirm();
  const toast = useToast();
  // A press while one end is in flight does nothing. A ref, not a disabled button: the confirm
  // dialog returns focus to the button that opened it, which a disabled one cannot take.
  const ending = useRef(false);
  // The run just ended, whose End button the next read takes away with focus on it.
  const refocus = useRef("");
  const box = useRef<HTMLDivElement>(null);
  const [rows, setRows] = useState<MemoDelivery[] | null>(null);
  const [failed, setFailed] = useState(false);
  const alive = useRef(true);
  // Only the newest read may land: a slow earlier one must not overwrite a later answer.
  const seq = useRef(0);

  const load = useCallback(async () => {
    const mine = ++seq.current;
    try {
      const got = readDeliveries(await memoQueueDeliveries(categoryId));
      if (!alive.current || mine !== seq.current) return;
      if (got) {
        setRows(got);
        setFailed(false);
      } else setFailed(true);
    } catch {
      if (alive.current && mine === seq.current) setFailed(true);
    }
  }, [categoryId]);

  useEffect(() => {
    alive.current = true;
    void load();
    return () => {
      alive.current = false;
    };
  }, [load]);
  useInterval(() => {
    if (!document.hidden) void load();
  }, POLL_MS);

  // Ends an open run after a confirmation (it stops the run's session); the list is re-read after.
  const end = async (d: MemoDelivery) => {
    if (ending.current) return;
    ending.current = true;
    try {
      if (await confirmEndRun({ categoryId, d, askConfirm, toast, tr })) refocus.current = d.id;
    } finally {
      ending.current = false;
      void load();
    }
  };

  useEffect(() => {
    if (!refocus.current) return;
    // A read that still shows the run endable (one that began before the end landed) keeps it
    // tracked: only the read that takes the End button away moves focus.
    if ((rows ?? []).some((d) => d.id === refocus.current && canEndRun(d))) return;
    refocusAfterEnd(box.current, refocus.current, ".memo-run.is-openable", ".memo-runs-all");
    refocus.current = "";
  }, [rows]);

  if (rows === null) {
    return (
      <div className="memo-runs">
        <div className={failed ? "memo-runs-err" : "memo-runs-note"} role={failed ? "alert" : undefined}>
          {failed ? tr("memo.d_load_failed") : tr("common.loading")}
        </div>
      </div>
    );
  }
  const shown = rows.slice(0, SHOWN);
  return (
    <div className="memo-runs" ref={box}>
      {failed && (
        <div className="memo-runs-err" role="alert">
          {tr("memo.d_load_failed")}
        </div>
      )}
      {rows.length === 0 && !failed && <div className="memo-runs-note">{tr("memo.d_empty")}</div>}
      {shown.map((d) => {
        const k = deliveryStateKey(d);
        const why = heldWords(d);
        const heldText = why ? (heldNames(d) ? tr("memo.d_held_wakers_named", { names: heldNames(d) }) : tr(why)) : "";
        const turn = firstTurnWords(d);
        const answer = answerWords(d);
        const openable = !!d.session;
        const open = () => openSessionChat(d.session);
        const deferred = deferWords(d);
        const refused = d.refusal ? tr("memo.d_refused", { why: refusalText(d.refusal.code, d.refusal.message) }) : "";
        const tip = [
          openable ? tr("memo.d_open_session", { name: d.session }) : "",
          turn ? tr(turn) : "",
          answer ? tr(answer.key) + (answer.head ? ": " + answer.head : "") : "",
          deferred && d.defer ? tr(deferred) + ": " + d.defer.reason : "",
          refused,
        ]
          .filter(Boolean)
          .join(" · ");
        return (
          <div
            key={d.id}
            data-run-id={d.id}
            className={"memo-run" + (openable ? " is-openable" : "")}
            role={openable ? "button" : undefined}
            tabIndex={openable ? 0 : undefined}
            title={tip || undefined}
            aria-label={openable ? [k ? tr(k) : d.state, fmtDateTime(d.createdAt), tr("memo.d_open_session", { name: d.session })].join(", ") : undefined}
            onClick={openable ? open : undefined}
            onKeyDown={
              openable
                ? (e) => {
                    if (e.key === "Enter" || e.key === " ") {
                      e.preventDefault();
                      open();
                    }
                  }
                : undefined
            }
          >
            <span className={"memo-d-state s-" + (d.state === "closed" ? d.outcome || "closed" : d.state)}>
              {k ? tr(k) : tr("memo.d_unknown_state", { state: d.state })}
            </span>
            <span className="memo-run-time">{fmtDateTime(d.createdAt)}</span>
            <span className="memo-d-tag">{tr(d.auto ? "memo.d_auto_short" : "memo.d_manual_short")}</span>
            {why && <span className="memo-run-held" title={heldText}>{heldText}</span>}
            {refused && (
              <span className="memo-run-held memo-run-refused" title={refused}>
                {refused}
              </span>
            )}
            {canEndRun(d) && (
              <button
                type="button"
                className="linkish memo-run-end"
                onClick={(e) => {
                  e.stopPropagation();
                  void end(d);
                }}
                onKeyDown={(e) => e.stopPropagation()}
              >
                {tr("memo.d_end")}
              </button>
            )}
            {openable && <Icon name="link-external" className="memo-run-open" />}
          </div>
        );
      })}
      {rows.length > SHOWN && (
        <button type="button" className="linkish memo-runs-all" onClick={onShowAll}>
          {tr("memo.d_runs_all", { count: rows.length })}
        </button>
      )}
    </div>
  );
}
