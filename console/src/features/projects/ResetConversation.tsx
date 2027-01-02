// "Reset conversation" of a project's coordinator (ADR 0158): the session stays, its conversation
// starts over. The Agent says whether it can and why not; only then is the member asked, and offered
// a handover note the coordinator writes, which they may edit or leave out.
import { useEffect, useState } from "react";
import { errText } from "../../core/api/client.ts";
import { foldScopeKey } from "../../lib/foldStore.ts";
import { t, useT } from "../../lib/i18n/index.ts";
import type { MsgKey } from "../../lib/i18n/index.ts";
import { Button } from "../../ui/Button.tsx";
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { Icon } from "../../ui/Icon.tsx";
import { Modal } from "../../ui/Modal.tsx";
import { toast } from "../../ui/toast.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { resetConversation } from "./api.ts";

const REFUSED: Record<string, MsgKey> = {
  stopped: "pjx.reset_stopped",
  busy: "pjx.reset_busy",
  asking: "pjx.reset_asking",
  draft: "pjx.reset_draft",
  outdated: "pjx.reset_outdated",
  not_coordinator: "pjx.reset_not_coordinator",
  changed: "pjx.reset_changed",
  use_managed: "pjx.reset_use_managed",
  note_too_long: "pjx.reset_note_too_long",
};

type Answer = Awaited<ReturnType<typeof resetConversation>>;

/** Says what an answer other than "ready" means. */
function tell(res: Answer) {
  if (res.error !== undefined) {
    toast(res.error === "unclear" ? t("pjx.reset_unconfirmed") : errText(res.error), { kind: "error" });
    return;
  }
  if (res.outcome === "done") toast(t("pjx.reset_done"), { kind: "success" });
  else if (res.outcome === "unsupported") toast(t("pjx.reset_unsupported"), { kind: "error" });
  else if (res.outcome === "refused") toast(t(REFUSED[res.reason ?? ""] ?? "pjx.reset_not_ready"), { kind: "error" });
  else toast(t("pjx.reset_unconfirmed"), { kind: "error" });
}

/** How often the dialog asks how the note is coming, and whether the one shown is still current. */
const NOTE_POLL_MS = 2000;
const NOTE_FRESH_MS = 5000;
const NOTE_MAX = 6000;

const NOTE_FAILED: Record<string, MsgKey> = {
  stopped: "pjx.reset_stopped",
  no_note: "pjx.note_none_written",
  timeout: "pjx.note_timeout",
  not_sent: "pjx.note_not_sent",
};

/** What a note was shown as: an edit of it belongs to this and nothing else. */
function shown(res: Answer): string {
  if (res.error !== undefined) return "";
  return JSON.stringify([res.conversation ?? "", res.handoverNote?.text ?? ""]);
}

/** The look before the dialog: null when there is nothing to open it for, which is then said. */
export async function lookBeforeReset(session: string): Promise<Answer | null> {
  const scope = foldScopeKey();
  const check = await resetConversation(session, true);
  if (scope !== foldScopeKey()) return null;
  const note = check.error === undefined ? check.handoverNote?.state : undefined;
  // A note being written keeps the session busy: the dialog is where it is waited for.
  if (check.error !== undefined || (check.outcome !== "ready" && note !== "writing" && note !== "ready")) {
    tell(check);
    return null;
  }
  return check;
}

export function ResetDialog({ session, first, onClose }: { session: string; first: Answer; onClose: () => void }) {
  const tr = useT();
  const [scope] = useState(foldScopeKey);
  const [answer, setAnswer] = useState(first);
  const [busy, setBusy] = useState(false);
  // The member's own edit, dropped once the note or the conversation it was made of is another.
  const [edit, setEdit] = useState<{ of: string; text: string } | null>(null);
  const note = answer.error === undefined ? answer.handoverNote : undefined;
  const ready = answer.error === undefined && answer.outcome === "ready";
  const conversation = answer.error === undefined ? answer.conversation : undefined;
  const state = note?.state ?? "none";
  const text = edit?.of === shown(answer) ? edit.text : (note?.text ?? "");

  const take = (res: Answer): boolean => {
    if (scope !== foldScopeKey()) {
      onClose();
      return false;
    }
    setAnswer(res);
    return true;
  };

  useEffect(() => {
    if (state !== "writing" && state !== "ready") return;
    const timer = setTimeout(() => {
      void resetConversation(session, true).then((res) => {
        // A look that did not get through changes nothing here: the next one asks again.
        if (res.error === undefined) take(res);
        else setAnswer((a) => ({ ...a }));
      });
    }, state === "writing" || !ready ? NOTE_POLL_MS : NOTE_FRESH_MS);
    return () => clearTimeout(timer);
  }, [answer]);

  const write = async () => {
    setBusy(true);
    setEdit(null);
    const res = await resetConversation(session, false, { write: true, conversation });
    setBusy(false);
    // A refusal is always said: it also carries the note's state, which alone would show nothing.
    if (res.error !== undefined || res.outcome !== "ready") tell(res);
    if (res.error === undefined && res.handoverNote) take(res);
  };

  const reset = async (withNote: string) => {
    setBusy(true);
    if (withNote) {
      // Looked at again first: another device may have said something since the note was shown.
      const now = await resetConversation(session, true);
      if (scope !== foldScopeKey()) return onClose();
      const changed =
        now.error !== undefined ||
        now.outcome !== "ready" ||
        shown(now) !== shown(answer) ||
        (!!now.handoverNote?.stale && !note?.stale);
      if (changed) {
        setBusy(false);
        if (now.error !== undefined || now.outcome !== "ready") tell(now);
        else setAnswer(now);
        return;
      }
    }
    const res = await resetConversation(session, false, { conversation, note: withNote || undefined });
    if (scope !== foldScopeKey()) return onClose();
    tell(res);
    await useSessionsStore.getState().refresh();
    onClose();
  };

  const waiting = answer.error === undefined && answer.queued ? " " + t("pjx.reset_queued", { n: answer.queued }) : "";
  return (
    <Modal className="pjv-reset-dialog" title={tr("pjx.reset_title")} onClose={onClose} lockClose={busy}>
      <div className="ui-modal-body">
        <div>{tr("pjx.reset_body") + waiting}</div>
        {state === "none" && <div className="ui-field-hint">{tr("pjx.note_offer")}</div>}
        {state === "writing" && (
          <div className="ui-field-hint" role="status">
            <Icon name="loading" spin /> {tr(note?.reason === "asking" ? "pjx.note_asking" : "pjx.note_writing")}
          </div>
        )}
        {state === "failed" && (
          <div className="ui-field-hint" role="alert">
            <Icon name="warning" /> {tr(NOTE_FAILED[note?.reason ?? ""] ?? "pjx.note_unreadable")}
          </div>
        )}
        {state === "ready" && (
          <label className="ui-field">
            <span className="ui-field-label">{tr("pjx.note_label")}</span>
            {note?.stale && <span className="ui-field-hint">{tr("pjx.note_stale")}</span>}
            <textarea {...NO_AUTOFILL} className="pjv-note" rows={10} maxLength={NOTE_MAX} value={text} onChange={(e) => setEdit({ of: shown(answer), text: e.target.value })} />
          </label>
        )}
      </div>
      <footer className="ui-modal-foot">
        <Button variant="ghost" onClick={onClose} disabled={busy}>
          {tr(state === "writing" ? "ui.close" : "common.cancel")}
        </Button>
        {state !== "writing" && (
          <>
            <Button variant="ghost" onClick={() => void write()} disabled={busy || !ready}>
              {tr(state === "none" ? "pjx.note_write" : "pjx.note_write_again")}
            </Button>
            <Button variant={state === "ready" ? "ghost" : "primary"} onClick={() => void reset("")} disabled={busy || !ready}>
              {tr("pjx.reset_without_note")}
            </Button>
          </>
        )}
        {state === "ready" && (
          <Button variant="primary" onClick={() => void reset(text.trim())} disabled={busy || !ready || !text.trim()}>
            {tr("pjx.reset_with_note")}
          </Button>
        )}
      </footer>
    </Modal>
  );
}

export function ResetConversationButton({ session }: { session: string }) {
  const tr = useT();
  const [busy, setBusy] = useState(false);
  const [first, setFirst] = useState<Answer | null>(null);
  return (
    <>
      <Button
        small
        variant="ghost"
        icon="clear-all"
        disabled={busy}
        onClick={() => {
          setBusy(true);
          void lookBeforeReset(session)
            .then(setFirst)
            .finally(() => setBusy(false));
        }}
      >
        {tr("pjx.reset")}
      </Button>
      {first && <ResetDialog session={session} first={first} onClose={() => setFirst(null)} />}
    </>
  );
}
