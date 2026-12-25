// SpaceDeleteModal — delete a space through the trash (ADR 0142 decision 2). The folder and its
// files move to the trash and its sessions go with it, the way deleting a working copy does: AI
// sessions to the shelf, shell and SSM sessions to the trash, and Cleanup → Trash puts all of it
// back. A session that is running or locked is refused by the Agent whatever is sent, so the
// dialog says which and leaves the button off rather than offering a press that cannot work.
import { useEffect, useRef, useState } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { errText } from "../../core/api/client.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { useSessionsStore } from "../sessions/store.ts";
import type { Session } from "../../types/session.ts";
import { isTerminalSession } from "../../lib/project.ts";
import { foldersInSpace, sessionInSpace } from "./running.ts";
import { displayName } from "../../lib/sessionview.ts";
import { deleteSpace, spacesOwner, useSpacesStore } from "./store.ts";

// The Agent's refusals, worded here: the shared codes say "working copy".
const DELETE_ERRORS = {
  space_not_found: "pj.space_delete_gone",
  space_sessions_running: "pj.space_delete_running_error",
  space_locked_sessions: "pj.space_delete_locked_error",
  space_sessions_trash_failed: "pj.space_delete_sessions_trash_failed",
  space_sessions_settle_failed: "pj.space_delete_sessions_settle_failed",
  space_sessions_unobservable: "pj.space_delete_unobservable",
  space_sessions_changed: "pj.space_delete_changed_agent",
  space_trash_failed: "pj.space_delete_trash_failed",
  space_trash_other_filesystem: "pj.space_delete_other_fs",
  delete_in_progress: "pj.space_delete_in_progress",
} as const;

/** `owner` is the workspace the dialog was opened in; the delete is only sent to it, and the
 *  dialog is closed by its parent when the workspace changes. */
export function SpaceDeleteModal({
  folder,
  label,
  owner,
  onClose,
}: {
  folder: string;
  label: string;
  owner: string;
  onClose: () => void;
}) {
  const tr = useT();
  const toast = useToast();
  const closeSessionPanes = useLayoutStore((s) => s.closeSessionPanes);
  // The Agent settles every session at or under the space's folder, so one started in a
  // subfolder counts as well as one named by `space`.
  const dir = useSpacesStore(
    (s) => s.spaces.find((x) => x.folder === folder)?.dir ?? "",
  );
  const all = useSessionsStore((s) => s.sessions);
  // Sessions the Agent found in the space that the Console's own rule did not (a path through a
  // link it cannot resolve, or a running row whose stored place the Console judged stale): named by
  // a space_sessions_changed or space_sessions_running refusal, and shown from then on.
  const [extra, setExtra] = useState<ReadonlySet<string>>(() => new Set());
  // A named session may have no row yet (made since the last poll): the press waits for the list
  // to be read again, so it is shown, or known gone, before the next request.
  const [relisting, setRelisting] = useState(false);
  // The names of the last refusal whose re-read failed with one of them still without a row.
  const [unread, setUnread] = useState<readonly string[]>([]);
  const inSpace = (s: Session) => extra.has(s.name) || sessionInSpace(s, folder, dir);
  const current = all.filter(inSpace);
  // What the member read: frozen, so a press never lands on a set they did not see. When the
  // sessions in the space change while the dialog is open (a shell opened elsewhere, one removed)
  // the button waits for a second look rather than deleting what was never listed.
  const [reviewed, setReviewed] = useState<Session[]>(() =>
    useSessionsStore.getState().sessions.filter(inSpace),
  );
  const currentNames = current
    .map((s) => s.name)
    .sort()
    .join("\n");
  const changed =
    currentNames !==
    reviewed
      .map((s) => s.name)
      .sort()
      .join("\n");
  // Whether a reviewed session runs or is locked is read live: stopping or unlocking one
  // elsewhere is the way to unblock the button.
  const live = new Map(all.map((s) => [s.name, s]));
  const mine = reviewed.map((s) => live.get(s.name) ?? s);
  const alive = mine.filter((s) => s.alive);
  const locked = mine.filter((s) => s.locked);
  const shells = reviewed.filter((s) => isTerminalSession(s)).length;
  const ai = reviewed.length - shells;
  // A child session's folder inside the space is easy to forget when its parent's space is deleted.
  const folders = foldersInSpace(reviewed, dir);
  // Without the space's location a session started in a subfolder cannot be told from one that is
  // elsewhere, so the list read above may be short of what the Agent will settle: no press, and a
  // way to ask again, until the list names it.
  const noDir = !dir;
  // A later poll can bring the rows without the member reading again.
  const missing = unread.filter((n) => !live.has(n));
  const blocked =
    alive.length > 0 || locked.length > 0 || changed || noDir || relisting || missing.length > 0;
  const [busy, setBusy] = useState(false);
  // The dialog can be closed during the re-read; what it would say then is about a dialog that is
  // gone, and reads as being about the next one.
  const open = useRef(true);
  useEffect(() => {
    open.current = true;
    return () => {
      open.current = false;
    };
  }, []);

  const listed = (list: typeof mine) =>
    list.map((s) => displayName(s)).join(", ");

  // A read that fails keeps the old list, where a named session with no row stays unshown, so
  // another press would only meet the same refusal. Resolves false then.
  const relist = async (names: readonly string[]) => {
    setRelisting(true);
    const fresh = await useSessionsStore.getState().reread();
    const rows = new Set(useSessionsStore.getState().sessions.map((s) => s.name));
    const short = !fresh && names.some((n) => !rows.has(n));
    setUnread(short ? names : []);
    setRelisting(false);
    return !short;
  };

  const run = async () => {
    if (busy || blocked) return;
    setBusy(true);
    try {
      const res = await deleteSpace(
        folder,
        owner,
        reviewed.map((s) => s.name),
      );
      if (res?.stale) {
        onClose();
        return;
      }
      if (res?.error) {
        const err = res.error as Parameters<typeof errText>[0];
        const code =
          err && typeof err === "object" && err.code
            ? (err.code as keyof typeof DELETE_ERRORS)
            : undefined;
        const key = code ? DELETE_ERRORS[code] : undefined;
        const named = err && typeof err === "object" ? (err as { sessions?: unknown }).sessions : undefined;
        const names = Array.isArray(named)
          ? named.filter((n): n is string => typeof n === "string")
          : [];
        // A running refusal that names sessions is the same news when the dialog did not list
        // one: it is added and the list read again, so the next press is blocked by the row the
        // member can see. An older Agent names none, and the refusal toast stands.
        const unlisted = code === "space_sessions_running" && names.some((n) => !reviewed.some((s) => s.name === n));
        if (code === "space_sessions_changed" || unlisted) {
          setExtra((prev) => new Set([...prev, ...names]));
          // Said after the read: what to do next depends on whether it arrived.
          void relist(names).then((shown) => {
            if (!open.current || spacesOwner() !== owner) return;
            toast(tr(shown ? (unlisted ? "pj.space_delete_running_error" : "pj.space_delete_changed_agent") : "pj.space_delete_unread"), { kind: "error" });
          });
          return;
        }
        // What could not be observed (which record, what tmux said) is the only clue when it does
        // not pass on its own, so it is shown after the wording.
        const detail =
          (code === "space_sessions_unobservable" || code === "space_sessions_settle_failed") &&
          typeof err === "object" && err?.message
            ? " " + err.message
            : "";
        toast(
          key ? tr(key) + detail : tr("pj.space_delete_error", { detail: errText(err) }),
          { kind: "error" },
        );
        if (code === "space_sessions_settle_failed") {
          void useSpacesStore.getState().refresh();
          void useSessionsStore.getState().refresh();
          onClose();
        }
        return;
      }
      for (const s of reviewed) closeSessionPanes(s.name);
      // The shelved sessions leave the list on the next poll; ask now so the row does not linger.
      void useSessionsStore.getState().refresh();
      toast(tr("pj.space_deleted", { name: label }), { kind: "success", persist: true });
      onClose();
    } catch {
      if (spacesOwner() === owner) toast(tr("pj.space_delete_failed"));
    } finally {
      setBusy(false);
    }
  };

  return (
    // holdKeys: opened over the Start hub's place list, Escape and Back while the request is in
    // flight must not fall through to the list and the hub underneath.
    <Modal
      title={tr("pj.space_delete_title")}
      onClose={onClose}
      lockClose={busy}
      holdKeys
    >
      <div className="ui-modal-body">
        <p>{tr("pj.space_delete_body", { name: label, folder })}</p>
        {reviewed.length > 0 && (
          <p>{tr("pj.space_delete_sessions", { ai, shells })}</p>
        )}
        {folders.length > 0 && (
          <p>{tr("pj.space_delete_folders", { folders: folders.join(", ") })}</p>
        )}
        {noDir && (
          <p role="alert" className="ui-field-hint">
            {tr("pj.space_delete_no_dir")}{" "}
            <Button variant="ghost" small onClick={() => void useSpacesStore.getState().refresh()}>
              {tr("pj.space_delete_reload")}
            </Button>
          </p>
        )}
        {missing.length > 0 && (
          <p role="alert" className="ui-field-hint">
            {tr("pj.space_delete_unread")}{" "}
            <Button variant="ghost" small disabled={busy || relisting} onClick={() => void relist(missing)}>
              {tr("pj.space_delete_reload")}
            </Button>
          </p>
        )}
        {changed && !noDir && (
          <p role="alert" className="ui-field-hint">
            {tr("pj.space_delete_changed")}{" "}
            <Button variant="ghost" small onClick={() => setReviewed(current)}>
              {tr("pj.space_delete_review")}
            </Button>
          </p>
        )}
        <p className="ui-field-hint">{tr("pj.space_delete_restore")}</p>
        {alive.length > 0 && (
          <p role="alert" className="ui-field-hint">
            {tr("pj.space_delete_running", { names: listed(alive) })}
          </p>
        )}
        {locked.length > 0 && (
          <p role="alert" className="ui-field-hint">
            {tr("pj.space_delete_locked", { names: listed(locked) })}
          </p>
        )}
      </div>
      <footer className="ui-modal-foot">
        <Button variant="ghost" onClick={onClose} disabled={busy}>
          {tr("sx.cancel")}
        </Button>
        <Button
          variant="danger"
          onClick={() => void run()}
          disabled={busy || blocked}
          data-autofocus
        >
          {tr("pj.space_delete_do")}
        </Button>
      </footer>
    </Modal>
  );
}
