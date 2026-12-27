// SendMemoModal (docs/log/21 UI overhaul) — the selection-send step of the memo queue. Opens with
// the selected memos concatenated into one editable message, then sends to a chosen
// destination:
//   - a running session (memoFlush with the edited text — sends once + stamps them sent),
//   - a NEW session (seeds the launch hub's first prompt with the text and opens it — the
//     memos stay queued until the user actually launches), or
//   - an assistant chat (opens a chat prefilled with the text — memos stay queued).
// The composed default mirrors the server's buildFlushMessage so "send as-is" is identical
// to the old one-tap flush.
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useMemo, useState, useEffect, useRef } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { t, useT } from "../../lib/i18n/index.ts";
import { errText, type ApiError } from "../../core/api/client.ts";
import { promptLeftInBox, sendMayHaveLanded } from "../../core/api/sendOutcome.ts";
import { memoFlush } from "./api.ts";
import { composeMemoMessage, splitForSend } from "./compose.ts";
import { FILE_PROMPT } from "../../lib/pastedImages.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { useLaunchSeed } from "../repos/store.ts";
import { chatCreate, assistantList } from "../chat/api.ts";
import { assistantName } from "../chat/assistantI18n.ts";
import { openNewChat } from "../chat/openNew.ts";
import { useLeft, watchLeft } from "../chat/useLeft.ts";
import { agentOf } from "../../agents/registry.ts";
import { displayName, stateInfo } from "../../lib/sessionview.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { sessionPanes, ordClass } from "../../layout/badges.ts";
import type { Memo } from "../../types/memo.ts";
import type { Session } from "../../types/session.ts";
import type { Assistant } from "../../types/assistant.ts";

// appendImagePaths adds the machine-facing "open with Read tool" line + the attachments'
// absolute in-container paths (mirrors buildImagePrompt / the server's buildFlushMessage)
// so whichever target the memos flush to actually opens the images. The names shown in
// the editable text stay human-readable; the paths ride only on send.
function appendImagePaths(text: string, memos: Memo[]): string {
  const paths = memos.flatMap((m) => (m.attachments || []).map((a) => a.path));
  if (!paths.length) return text;
  return text + "\n\n" + FILE_PROMPT + " " + paths.join(" ");
}

const KEEP_KEY = "af.memo-send-keep";

/** The last "Keep the memos after sending" choice of this browser; off when none is stored. */
function loadKeep(): boolean {
  try {
    return localStorage.getItem(KEEP_KEY) === "true";
  } catch {
    return false; // private mode: the preference is auxiliary
  }
}

function saveKeep(v: boolean) {
  try {
    localStorage.setItem(KEEP_KEY, String(v));
  } catch {
    // storage unavailable or full: the send itself must not be affected
  }
}

type Target = { type: "session"; name: string } | { type: "new" } | { type: "assistant"; id: string };

/** One flush of a send: the whole selection, or in a mixed one the own memos ("own") and each
 *  taken-in memo (keyed by its id). */
type Batch = { key: string; ids: string[]; text: string };

/** The batches of a send that went part way, and the session they went to. Fixed once a batch
 *  went or may have gone: a retry sends the rest of the same plan to the same session, whatever
 *  the list or the selection looks like by then. */
type Plan = { target: string; batches: Batch[] };

type BatchOutcome = { sent: string[] } | { error?: ApiError; unknown: boolean };

/** Whether a failed flush may still have reached the session. The CP could not tell
 *  (flush_failed); the Agent typed the text but its Enter failed (tmux_failed) or could not
 *  confirm the delivery (delivery_unconfirmed), or left the text in the CLI's input box
 *  (prompt_left_in_box), all passed through by the CP; a proxy answered a
 *  5xx without the CP's body; or the request itself was lost. Any other code is a refusal that
 *  sent nothing, as the CP's own settle reads it (memoSendUnknown): runtime_failed in particular
 *  is mostly a runtime that could not be resumed before the send, and calling it unknown would
 *  pin the dialog to a session that never got the text. The CP answers 200 once the send went,
 *  even when recording it failed. */
async function flushBatch(session: string, b: Batch, keep: boolean): Promise<BatchOutcome> {
  try {
    const r = await memoFlush(session, b.ids, b.text, keep);
    if (r.error) return { error: r.error, unknown: sendMayHaveLanded(r.error.code) };
    // The CP's answer to a send that went carries the count and the ids it sent: the requested
    // ones it still found (a memo deleted meanwhile is left out). Anything else (an empty 2xx,
    // a proxy's JSON, a login page, ids it was not asked for) says nothing about the send.
    const asked = new Set(b.ids);
    const ids: unknown[] = Array.isArray(r.ids) ? r.ids : [];
    const fine =
      ids.length > 0 &&
      r.sent === ids.length &&
      new Set(ids).size === ids.length &&
      ids.every((id) => typeof id === "string" && asked.has(id));
    if (fine) return { sent: ids as string[] };
    return { unknown: true };
  } catch {
    return { unknown: true };
  }
}

interface SendMemoModalProps {
  memos: Memo[]; // the selected memos to send
  onClose: () => void;
  onSent: () => void; // bump the store after a session flush stamps them sent
  /** A send that stopped part way: some batches went, the dialog stays open for the rest. */
  onProgress?: () => void;
  /** Whether the dialog holds a batch whose outcome is unknown. The parent keeps it mounted
   *  while true, even with every selected memo gone from the list: closing it would drop the
   *  only note saying the memo may already have reached the session. */
  onHoldsUnknown?: (holds: boolean) => void;
}

export function SendMemoModal({ memos, onClose, onSent, onProgress, onHoldsUnknown }: SendMemoModalProps) {
  const sessions = useSessionsStore((s) => s.sessions);
  const layout = useLayoutStore((s) => s.layout);
  const openStart = useSessionsStore((s) => s.openStart);
  const setSeed = useLaunchSeed((s) => s.set);
  const toast = useToast();
  const tr = useT();
  const left = useLeft(onClose);
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const [assistants, setAssistants] = useState<Assistant[]>([]);
  // Memos taken in from the inbox are sent on their own (ADR 0111 decision 3). With other
  // memos in the selection only a running session can take them, one message each; the
  // editable text is the member's own memos.
  const { own, origins } = useMemo(() => splitForSend(memos), [memos]);
  const mixed = origins.length > 0 && memos.length > 1;
  const [text, setText] = useState(() => composeMemoMessage(mixed ? own : memos));
  const [target, setTarget] = useState<Target | null>(null);
  const [busy, setBusy] = useState(false);
  const [keepChoice, setKeepChoice] = useState(loadKeep);
  // A send of a mixed selection that stopped part way: the plan it ran, the batches of it that
  // went (with the ids the CP confirmed for each) and the ones whose outcome is unknown. A retry skips
  // what went: sending it again would deliver its text twice, and with keep nothing on the
  // server records that it went. An unknown batch stays flagged until a send of it succeeds.
  const [plan, setPlan] = useState<Plan | null>(null);
  const [done, setDone] = useState<ReadonlyMap<string, string[]>>(() => new Map());
  const [unknown, setUnknown] = useState<ReadonlySet<string>>(() => new Set());
  // A text batch (the edited text) whose memos partly left the list after its outcome became
  // unknown: its text still carries the gone memos' bodies, so the retry waits for the person to
  // confirm or rebuild the text. Keyed by batch, valued by the memos left at that moment; a
  // further change asks again.
  const [changed, setChanged] = useState<ReadonlyMap<string, string[]>>(() => new Map());
  const doneIds = useMemo(() => new Set([...done.values()].flat()), [done]);
  const pending = memos.filter((m) => !doneIds.has(m.id));
  // An unknown batch still in the list is sent again by the next Send; one that left the list
  // is not, and the note must not say it will be.
  const listedIds = new Set(memos.map((m) => m.id));
  const unknownBatches = (plan?.batches ?? []).filter((b) => unknown.has(b.key));
  const unknownListed = unknownBatches.some((b) => b.ids.some((id) => listedIds.has(id)));
  const unknownGone = unknownBatches.some((b) => !b.ids.some((id) => listedIds.has(id)));
  // The list holds none of the selection any more: what is left is a note about a batch that
  // cannot be sent again, and a Send would only report "0 sent".
  const nothingLeft = !!plan && memos.length === 0;
  // A text batch waiting for the person's confirmation still has memos in the list; once the
  // last of them is gone there is nothing to confirm or edit.
  const holdingText = (plan?.batches ?? []).some((b) => changed.has(b.key) && b.ids.some((id) => listedIds.has(id)));
  // A send in flight counts too: its answer may turn out lost after the list already emptied.
  const holdsUnknown = unknownBatches.length > 0 || busy;
  useEffect(() => {
    onHoldsUnknown?.(holdsUnknown);
    return () => onHoldsUnknown?.(false);
  }, [holdsUnknown, onHoldsUnknown]);
  // A memo that was already sent keeps its old sent_at when kept and would be swept on that
  // date, so keep is offered for unsent selections only (the server refuses it too). A batch
  // that already went is not sent again, so its stamp does not count.
  const hasSent = pending.some((m) => !!m.sentAt);
  const keep = keepChoice && !hasSent;

  useEffect(() => {
    assistantList()
      .then((r) => setAssistants(r.assistants || []))
      .catch(() => {});
  }, []);

  useEffect(() => {
    if (textareaRef.current) {
      textareaRef.current.focus();
    }
  }, []);

  const ids = useMemo(() => memos.map((m) => m.id), [memos]);

  // Waiting for input: an alive chat-capable session sitting idle — the best flush target.
  const isWaiting = (s: Session) => !!s.alive && agentOf(s.kind).caps.chat && (!s.state || s.state === "idle");
  const aliveSessions = useMemo(
    () => sessions.filter((s) => s.alive).slice().sort((a, b) => (isWaiting(b) ? 1 : 0) - (isWaiting(a) ? 1 : 0)),
    [sessions],
  );

  // Default target: the top-ranked alive session, else launching a new one.
  useEffect(() => {
    if (target) return;
    if (aliveSessions[0]) setTarget({ type: "session", name: aliveSessions[0].name });
    else if (!mixed) setTarget({ type: "new" });
  }, [aliveSessions, target, mixed]);

  const isNew = target?.type === "new";
  const canSend =
    !busy && !nothingLeft && !(holdingText && text.trim() === "") && (!!plan || (!!target && (text.trim().length > 0 || (mixed && own.length === 0)) && (!mixed || target.type === "session")));

  const targetLabel = (name: string) => {
    const s = sessions.find((x) => x.name === name);
    return s ? displayName(s) : name;
  };

  const send = async () => {
    if (!target || busy) return;
    setBusy(true);
    const gone = watchLeft();
    // Attach the images' absolute paths (kept out of the editable text) so the target
    // agent opens them; a no-op when the selection has no image attachments.
    const outText = appendImagePaths(text, memos);
    try {
      if (plan || target.type === "session") {
        // Only a send to a running session consumes memos, so only there is the choice made.
        saveKeep(keepChoice);
        // A mixed selection: the member's own memos as edited, then each taken-in memo as a
        // message of its own; the server composes those and heads them with their origin.
        const run: Plan = plan ?? {
          target: (target as { name: string }).name,
          batches: !mixed
            ? [{ key: "all", ids, text: outText }]
            : [
                ...(own.length > 0 ? [{ key: "own", ids: own.map((m) => m.id), text: appendImagePaths(text, own) }] : []),
                ...origins.map((o) => ({ key: o.id, ids: [o.id], text: "" })),
              ],
        };
        // A memo deleted or moved out of the selection since the plan was made is not sent:
        // a batch left with none is dropped, and the own text still goes for what is left of it.
        const listed = new Set(memos.map((m) => m.id));
        const went = new Map(done);
        const unsure = new Set(unknown);
        const flags = new Map(changed);
        // The plan as it stands after this send: a text batch the person confirmed for fewer
        // memos is kept with those memos and that text, so a further retry is not asked again.
        const batches = [...run.batches];
        let dropped = 0;
        let droppedUnsure = false;
        for (let i = 0; i < batches.length; i++) {
          const b = batches[i];
          if (went.has(b.key)) continue;
          const live = b.ids.filter((id) => listed.has(id));
          if (live.length === 0) {
            dropped += b.ids.length;
            droppedUnsure ||= unsure.has(b.key);
            continue;
          }
          let cur: Batch = { ...b, ids: live };
          // An edited text that went, or may have gone, for memos that have left since: it
          // would carry their bodies to the session again. Stop and let the person look first.
          // A batch already waiting for confirmation is asked about again whenever its memos
          // differ from the ones the person saw, memos that came back included.
          if (b.text !== "" && (live.length < b.ids.length || flags.has(b.key))) {
            if (flags.get(b.key)?.join(",") !== live.join(",")) {
              flags.set(b.key, live);
              setChanged(flags);
              setDone(went);
              setUnknown(unsure);
              setPlan({ ...run, batches });
              toast(t("memo.send_changed", { target: targetLabel(run.target) }), { kind: "error" });
              return;
            }
            flags.delete(b.key);
            cur = { ...cur, text: appendImagePaths(text, memos.filter((m) => live.includes(m.id))) };
            batches[i] = cur;
          }
          const r = await flushBatch(run.target, cur, keep);
          // The rest would be requested as whoever is here now, with the text of the one who left,
          // and a toast would name their session: stop without a word, useLeft closes the dialog.
          if (gone()) return;
          if ("sent" in r) {
            went.set(b.key, r.sent);
            unsure.delete(b.key);
            continue;
          }
          if (r.unknown) unsure.add(b.key);
          setChanged(flags);
          setDone(went);
          setUnknown(unsure);
          if (went.size > 0 || unsure.size > 0) setPlan({ ...run, batches });
          // A text left in the terminal's box gets the Agent's own guidance (submit or clear it
          // there); the generic unknown note would send the member to the conversation instead.
          toast(
            r.unknown && !promptLeftInBox(r.error?.code)
              ? t("memo.send_unknown", { target: targetLabel(run.target) })
              : errText(r.error) || t("common.send_failed"),
            { kind: "error" },
          );
          if (went.size > done.size) onProgress?.();
          return;
        }
        const sent = [...went.values()].reduce((a, ids) => a + ids.length, 0);
        const opens = sessionPanes(layout).get(run.target) || [];
        toast(
          <span className="toast-sent">
            {opens.map((o) => (
              <span key={o.id} className={"toast-ord " + ordClass(o.ordinal)}>
                {o.ordinal}
              </span>
            ))}
            {tr("memo.sent_n", { count: sent, target: targetLabel(run.target) })}
          </span>,
          { kind: "success" },
        );
        // A memo whose last send may have gone and that has left the list since cannot be sent
        // again, but whether it reached the session is still open: say so, not just "not sent".
        if (droppedUnsure) toast(t("memo.send_dropped_unknown", { target: targetLabel(run.target) }), { kind: "warn", persist: true });
        else if (dropped > 0) toast(t("memo.send_dropped", { count: String(dropped) }), { kind: "warn", persist: true });
        onSent();
        onClose();
      } else if (target.type === "new") {
        // Seed the launch hub's first prompt and open it — the launch itself (repo /
        // agent / worktree) happens in the hub. Memos stay queued until then.
        setSeed(outText);
        // A lone memo taken in from the inbox: the session it starts carries its provenance.
        if (origins.length === 1 && memos.length === 1) useLaunchSeed.getState().setInboxMemo(origins[0].id);
        openStart();
        toast(t("memo.new_session_started"), { kind: "success" });
        onClose();
      } else {
        const r = await openNewChat(() => chatCreate(target.id, t("memo.assistant_title")), () => outText);
        if (r === "opened") onClose();
        else if (r === "failed") toast(t("send.chat_create_failed"));
      }
    } catch {
      toast(t("common.send_failed"));
    } finally {
      setBusy(false);
    }
  };

  if (left) return null;

  const on = (tg: Target) =>
    target?.type === tg.type &&
    (tg.type !== "session" || (target as { name: string }).name === tg.name) &&
    (tg.type !== "assistant" || (target as { id: string }).id === tg.id);

  return (
    <Modal title={tr("memo.send_title")} onClose={onClose} className="memo-send-modal" lockClose={busy}>
      <div className="ui-modal-body">
        <div className="ui-field">
          <div className="ui-field-label">
            {tr("memo.content_label")} <span className="memo-send-hint">{tr("memo.content_hint")}</span>
          </div>
          <textarea {...NO_AUTOFILL}
            ref={textareaRef}
            className="memo-send-text"
            value={text}
            onChange={(e) => setText(e.target.value)}
            readOnly={!!plan && !holdingText}
            spellCheck={false}
            rows={9}
          />
        </div>

        <div className="ui-field">
          <div className="ui-field-label">{tr("memo.target_label")}</div>
          <div className="memo-targets">
            {aliveSessions.length > 0 && <div className="memo-tgroup">{tr("memo.target_running")}</div>}
            {aliveSessions.map((s) => (
              <button
                key={s.name}
                type="button"
                className={"memo-tgt" + (on({ type: "session", name: s.name }) ? " memo-tgt--on" : "")}
                disabled={!!plan && s.name !== plan.target}
                onClick={() => setTarget({ type: "session", name: s.name })}
              >
                <span className="memo-tgt-av">
                  <Icon name={agentOf(s.kind).icon || "comment"} />
                </span>
                <span className="memo-tgt-main">
                  <span className="memo-tgt-name">{displayName(s)}</span>
                  <span className="memo-tgt-sub">{s.name}</span>
                </span>
                <span className={"memo-tgt-state" + (isWaiting(s) ? " memo-tgt-state--ok" : "")}>
                  {isWaiting(s) ? tr("memo.state_waiting") : stateInfo(s).text}
                </span>
              </button>
            ))}

            {!mixed && <div className="memo-tgroup">{tr("memo.target_other")}</div>}
            {!mixed && <button
              type="button"
              className={"memo-tgt" + (on({ type: "new" }) ? " memo-tgt--on" : "")}
              disabled={!!plan}
              onClick={() => setTarget({ type: "new" })}
            >
              <span className="memo-tgt-av">
                <Icon name="add" />
              </span>
              <span className="memo-tgt-main">
                <span className="memo-tgt-name">{tr("memo.target_new")}</span>
                <span className="memo-tgt-sub">{tr("memo.target_new_sub")}</span>
              </span>
              <span className="memo-tgt-state new">NEW</span>
            </button>}
            {!mixed && assistants.map((a) => (
              <button
                key={a.id}
                type="button"
                className={"memo-tgt" + (on({ type: "assistant", id: a.id }) ? " memo-tgt--on" : "")}
                disabled={!!plan}
                onClick={() => setTarget({ type: "assistant", id: a.id })}
              >
                <span className="memo-tgt-av">
                  <Icon name="sparkle" />
                </span>
                <span className="memo-tgt-main">
                  <span className="memo-tgt-name">{assistantName(a)}</span>
                  <span className="memo-tgt-sub">{tr("memo.target_assistant_sub")}</span>
                </span>
              </button>
            ))}
          </div>
          {mixed && (
            <div className="ui-field-hint memo-origin-hint" role="note">
              {tr("inbox.memo_send_separately", { n: String(origins.length) })}
            </div>
          )}
          {target?.type === "session" && (
            <label className="memo-send-keep">
              <input type="checkbox" checked={keep} disabled={busy || hasSent} onChange={(e) => setKeepChoice(e.target.checked)} />
              {tr("memo.send_keep")}
            </label>
          )}
          {target?.type === "session" && hasSent && <div className="ui-field-hint">{tr("memo.send_keep_sent")}</div>}
          {plan && done.size > 0 && !nothingLeft && (
            <div className="ui-field-hint" role="note">
              {tr("memo.send_partial", {
                count: String(doneIds.size),
                total: String(plan.batches.reduce((a, b) => a + b.ids.length, 0)),
                target: targetLabel(plan.target),
              })}
            </div>
          )}
          {holdingText && (
            <div className="ui-field-hint" role="alert">
              {tr("memo.send_changed_hint", { target: targetLabel(plan!.target) })}{" "}
              <Button
                small
                variant="ghost"
                onClick={() => {
                  const held = new Set(
                    (plan?.batches ?? []).filter((b) => changed.has(b.key)).flatMap((b) => b.ids.filter((id) => listedIds.has(id))),
                  );
                  setText(composeMemoMessage(memos.filter((m) => held.has(m.id))));
                }}
              >
                {tr("memo.send_rebuild")}
              </Button>
            </div>
          )}
          {unknownListed && !holdingText && (
            <div className="ui-field-hint" role="alert">
              {tr("memo.send_unknown_hint", { target: targetLabel(plan!.target) })}
            </div>
          )}
          {unknownGone && (
            <div className="ui-field-hint" role="alert">
              {tr(nothingLeft ? "memo.send_unknown_left_hint" : "memo.send_unknown_gone_hint", { target: targetLabel(plan!.target) })}
            </div>
          )}
          {target?.type === "session" && keep && memos.some((m) => m.state) && (
            <div className="ui-field-hint">{tr("memo.send_keep_queue")}</div>
          )}
          <div className="ui-field-hint">
            {isNew ? tr("memo.new_hint") : target?.type === "assistant" ? tr("memo.assistant_hint") : ""}
          </div>
        </div>
      </div>

      <footer className="ui-modal-foot">
        <Button variant="ghost" onClick={onClose}>
          {nothingLeft ? tr("common.close") : tr("common.cancel")}
        </Button>
        <Button variant="primary" disabled={!canSend} onClick={() => void send()}>
          {isNew ? tr("memo.launch_send") : tr("common.send")}
        </Button>
      </footer>
    </Modal>
  );
}
