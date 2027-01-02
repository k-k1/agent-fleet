// InstructionsTab — user instructions (docs/log/60 / ADR 0042).
//
// The layer between the fleet policy (baked into the image, owned by the operator) and the
// project instructions (committed to the repository). The single text written here is
// delivered to every new session of every supported kind. The real state lives on the Agent
// side (~/.config/agent-fleet/user-notes.md); this screen only calls REST.
//
// What the screen deliberately does:
//   1. Show "written" and "in effect" as separate things. A save can succeed and still have no
//      effect when that kind's config cannot be read (for example an opencode .jsonc with
//      comments in it), so each row shows the delivery method, the real path and the applied
//      state, and a failure is shown with its reason code.
//   2. List unsupported kinds as rows too. Removing them reads as a gap in coverage and
//      invites the same question again; cursor has no local user layer (it lives in the Cursor
//      account), so it is listed permanently with that reason.
//   3. Say that it only takes effect from the next session: running sessions are not
//      retroactively changed. lcpp is the exception: it has no file (delivery "prompt", no
//      path), and its harness re-reads the text every turn, which its row's wording says.
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useCallback, useRef, useState } from "react";
import { errText, isTransientErr } from "../../../core/api/client.ts";
import { assertBody } from "../workspace/workspaceApi.ts";
import { editUserNotes, getUserNotePreview, getUserNotes, type UserNotesEdit } from "./personalApi.ts";
import { useRetryLoad } from "../../../lib/retryLoad.ts";
import { useWorkspaceStore, wsStartBusy } from "../../../core/store/workspace.ts";
import { holdScope, useScopeSwitches } from "../../../core/store/tenant.ts";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { Button } from "../../../ui/Button.tsx";
import { EmptyState } from "../../../ui/EmptyState.tsx";
import { agentOf } from "../../../agents/registry.ts";
import { OnOff, Row } from "../parts/controls.tsx";
import { useT, tMaybe } from "../../../lib/i18n/index.ts";
import { useReportDirty } from "../parts/dirtyScope.tsx";

interface Target {
  kind: string;
  supported: boolean;
  reason?: string;
  delivery?: string;
  path?: string;
  on: boolean;
  applied: boolean;
  error?: string;
}
export interface Payload {
  text: string;
  bytes: number;
  max_bytes: number;
  enabled: boolean;
  path: string;
  targets: Target[];
  fleet_bytes: number;
  /** A save the Agent could not finish and did not apply; its content is kept there. */
  kept_save?: string;
}

const utf8Bytes = (s: string) => new TextEncoder().encode(s).byteLength;

export function InstructionsTab() {
  // Another tenant's or member's instructions start over: the draft was typed over these ones.
  const switches = useScopeSwitches((s) => s.n);
  return <Instructions key={switches} />;
}

function Instructions() {
  const tr = useT();
  const toast = useToast();
  const wsState = useWorkspaceStore((s) => s.state);
  const startWs = useWorkspaceStore((s) => s.start);
  const running = wsState === "running";

  const [data, setData] = useState<Payload | null>(null);
  const [err, setErr] = useState("");
  // `base` is the saved text the draft was typed over: the value the member saw, which the save names.
  const [draft, setDraft] = useState<{ text: string; base: string } | null>(null);
  // The saved text a save was refused over, shown beside the draft.
  const [changedTo, setChangedTo] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  // One save at a time: an earlier one's answer arriving last would show its older state.
  const saving = useRef(false);
  // The actually-read file currently being peeked at. null = closed.
  const [peek, setPeek] = useState<{
    kind: string;
    path: string;
    content: string;
  } | null>(null);

  const load = useCallback(
    async (signal: AbortSignal) => {
      if (!running) return true; // don't call while stopped; deps re-run this once it starts
      const r = await getUserNotes();
      if (signal.aborted) return true;
      if (isTransientErr(r)) return false;
      if (r?.error) {
        setErr(errText(r.error));
        return true;
      }
      setErr("");
      setData(r);
      return true;
    },
    [running],
  );
  useRetryLoad(load, [running]);

  const text = draft?.text ?? data?.text ?? "";
  const bytes = utf8Bytes(text);
  const max = data?.max_bytes ?? 8192;
  const over = bytes > max;
  const dirty = draft !== null && draft.text !== (data?.text ?? "");
  useReportDirty(dirty);

  const discard = () => {
    setDraft(null);
    setChangedTo(null);
  };
  // Typed back to what the draft started from is no draft: the tab shows the saved text again.
  const type = (v: string) => {
    const base = draft?.base ?? data?.text ?? "";
    if (v === base) discard();
    else setDraft({ text: v, base });
  };

  // Returns the saved state, or the current one with `conflict` set; null when neither is known.
  const put = async (edit: UserNotesEdit, okMsg?: string): Promise<{ now: Payload; conflict: boolean } | null> => {
    if (saving.current) return null;
    saving.current = true;
    setBusy(true);
    const held = holdScope();
    try {
      const res = await editUserNotes(edit, held);
      if (res?.error) {
        toast(errText(res.error));
        if ((res.error as { code?: string }).code !== "instructions_conflict" || !held()) return null;
        const now = await getUserNotes();
        if (!now || now.error || !held()) return null;
        setData(now);
        return { now, conflict: true };
      }
      assertBody(res);
      if (!held()) return null;
      setData(res);
      if (okMsg) toast(okMsg, { kind: "success" });
      return { now: res, conflict: false };
    } catch {
      toast(tr("instr.save_unknown"), { kind: "warn" });
      return null;
    } finally {
      saving.current = false;
      setBusy(false);
    }
  };

  const save = async () => {
    if (over || !draft) return;
    const sent = draft;
    const r = await put({ text: { was: sent.base, now: sent.text } }, tr("instr.saved"));
    if (!r) return;
    // Either way the next save goes over the text just read; what was typed meanwhile stays.
    const done = !r.conflict;
    setDraft((cur) =>
      !cur || (done && cur.text === sent.text) || cur.text === r.now.text ? null : { text: cur.text, base: r.now.text },
    );
    setChangedTo(done ? null : r.now.text);
  };

  const openPeek = async (kind: string) => {
    const res = await getUserNotePreview(kind);
    if (res?.error) {
      toast(errText(res.error));
      return;
    }
    assertBody(res);
    setPeek({ kind, path: res.path, content: res.content });
  };

  if (!running) {
    return (
      <div className="instr-tab">
        <EmptyState
          icon="book"
          title={tr("instr.ws_required_title")}
          hint={tr("instr.ws_required_hint")}
        >
          <Button
            icon="play"
            disabled={wsStartBusy(wsState)}
            onClick={() => void startWs()}
          >
            {wsStartBusy(wsState)
              ? tr("common.starting")
              : tr("instr.start_ws")}
          </Button>
        </EmptyState>
      </div>
    );
  }

  return (
    <div className="instr-tab">
      <p className="ds-hint">{tr("instr.intro")}</p>
      {err && <div className="form-err">{err}</div>}
      {data?.kept_save && <div className="form-err">{tr("instr.kept_save", { path: data.kept_save })}</div>}

      <Row data-settings-item="instructions.enabled" label={tr("instr.enabled")}>
        <OnOff
          value={data?.enabled ?? true}
          onChange={(v) => data && void put({ enabled: { was: data.enabled, now: v } })}
        />
      </Row>

      <label className="instr-editor-label" htmlFor="instr-body">
        {tr("instr.body_label")}
      </label>
      <textarea {...NO_AUTOFILL}
        data-settings-item="instructions.text"
        id="instr-body"
        className="instr-editor"
        spellCheck={false}
        rows={12}
        value={text}
        readOnly={busy}
        placeholder={tr("instr.placeholder")}
        onChange={(e) => type(e.target.value)}
      />
      <div className="instr-meta">
        <span className={over ? "instr-over" : ""}>
          {tr("instr.bytes", { bytes: String(bytes), max: String(max) })}
        </span>
        {/* The limit exists for cost, not truncation: say that it is a fixed cost added to
            every session. */}
        <span>{tr("instr.cost_hint")}</span>
        <span className="instr-actions" data-settings-item="instructions.text">
          <Button disabled={!dirty || over || busy} onClick={() => void save()}>
            {tr("common.save")}
          </Button>
          <Button
            variant="ghost"
            disabled={!dirty || busy}
            onClick={discard}
          >
            {tr("common.cancel")}
          </Button>
        </span>
      </div>
      {over && <div className="form-err">{tr("instr.too_large")}</div>}
      {dirty && changedTo !== null && (
        <div className="instr-peek instr-conflict" role="alert">
          <div className="instr-peek-head">
            <span>{tr("instr.conflict_text")}</span>
          </div>
          <pre className="instr-peek-body">{changedTo || tr("instr.conflict_empty")}</pre>
        </div>
      )}

      <h4 className="ds-title">{tr("instr.targets_head")}</h4>
      <p className="ds-hint">{tr("instr.new_sessions_only")}</p>
      {/* Explicit roles: the narrow layout restyles the rows with display: block / flex, which
          drops the native table semantics in some browsers. */}
      <table className="instr-targets" role="table" data-settings-item="instructions.targets">
        <tbody role="rowgroup">
          {(data?.targets ?? []).map((t) => (
            <tr role="row" key={t.kind} className={t.supported ? "" : "instr-unsupported"}>
              <td role="cell" className="instr-kind">
                <span
                  className={`codicon codicon-${agentOf(t.kind).icon}`}
                  aria-hidden="true"
                />
                {agentOf(t.kind).label}
              </td>
              <td role="cell">
                {t.supported ? (
                  <OnOff
                    value={t.on}
                    onChange={(v) => void put({ targets: { [t.kind]: { was: t.on, now: v } } })}
                  />
                ) : (
                  <span className="instr-badge">
                    {tMaybe(`instr.reason_${t.reason}`) ?? t.reason}
                  </span>
                )}
              </td>
              <td role="cell" className="instr-where">
                {t.supported && (
                  <>
                    <span className="instr-delivery">
                      {tMaybe(`instr.delivery_${t.delivery}`) ?? t.delivery}
                    </span>
                    {t.path && <code title={t.path}>{t.path}</code>}
                  </>
                )}
              </td>
              <td role="cell" className="instr-state">
                {t.supported &&
                  (t.error ? (
                    <span className="instr-fail">
                      {tMaybe(`instr.err_${t.error}`) ?? t.error}
                    </span>
                  ) : t.applied ? (
                    <span className="instr-ok">{tr("instr.in_effect")}</span>
                  ) : (
                    <span className="instr-pending">
                      {tr("instr.not_in_effect")}
                    </span>
                  ))}
              </td>
              <td role="cell">
                {t.supported && (
                  <Button variant="ghost" onClick={() => void openPeek(t.kind)}>
                    {t.path ? tr("instr.peek") : tr("instr.peek_prompt")}
                  </Button>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>

      <div data-settings-item="instructions.fleet">
        <h4 className="ds-title">{tr("instr.fleet_head")}</h4>
        <p className="ds-hint">{tr("instr.fleet_hint")}</p>
        <Button variant="ghost" onClick={() => void openPeek("fleet")}>
          {tr("instr.fleet_view")}
        </Button>
      </div>

      {peek && (
        <div className="instr-peek">
          <div className="instr-peek-head">
            {peek.path ? (
              <code>{peek.path}</code>
            ) : (
              <span>{tr("instr.peek_prompt_head")}</span>
            )}
            <Button variant="ghost" icon="close" onClick={() => setPeek(null)}>
              {tr("common.close")}
            </Button>
          </div>
          <pre className="instr-peek-body">
            {peek.content ||
              tr(peek.path ? "instr.peek_empty" : "instr.peek_prompt_empty")}
          </pre>
        </div>
      )}
    </div>
  );
}
