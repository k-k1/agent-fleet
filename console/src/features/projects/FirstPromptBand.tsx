// FirstPromptBand — in a session started from a project, the first task that has not arrived: it
// still waits for its files, or its delivery failed or had no known end.
import { useEffect, useRef } from "react";
import { Icon } from "../../ui/Icon.tsx";
import { Button } from "../../ui/Button.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { displayName } from "../../lib/sessionview.ts";
import { getTenant, getUser } from "../../core/api/client.ts";
import { isManagedSession, type Session } from "../../types/session.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { loadFirstPromptFiles, sendFirstPrompt, setFirstPromptFiles, useFirstPrompts } from "./firstPrompt.ts";
import type { LaunchFile } from "../repos/launchDelivery.ts";
import "./projects.css";

const NONE: LaunchFile[] = [];

export function FirstPromptBand({ session }: { session?: Session | null }) {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const picker = useRef<HTMLInputElement>(null);
  const name = session?.name ?? "";
  const first = session?.projectPrompt;
  const id = first?.id ?? "";
  const held = useFirstPrompts((s) => s.files[id]);
  const files = held ?? NONE;
  const sending = useFirstPrompts((s) => !!s.sending[id]);
  const unkept = useFirstPrompts((s) => !!s.unkept[id]);
  // Another session took the role since the launch: the Agent refuses this prompt until the member
  // says that it replaces that one.
  const lead = useSessionsStore((s) => (first?.replaces === undefined ? undefined : s.sessions.find((x) => x.coordinator && x.projectId === session?.projectId)));
  const other = lead && lead.name !== name && lead.name !== first?.replaces ? lead : undefined;
  const load = !!first?.waiting && !held;
  useEffect(() => {
    if (load) void loadFirstPromptFiles(id);
  }, [load, id]);
  if (!session || !first || (!first.waiting && session.initialPromptState === "pending")) return null;
  const waiting = !!first.waiting;
  const unknown = !waiting && (session.initialPromptState !== "failed" || !!first.mayHaveArrived);
  // Until its turn ends the prompt is most likely in it, or queued behind it: some runtimes confirm
  // an input only with the turn's result.
  if (unknown && session.alive && session.state !== "idle" && !sending) return null;
  // Typing needs a running terminal; a Managed session is started by the delivery.
  const reachable = session.alive || isManagedSession(session);

  const send = async () => {
    const scope = getTenant() + "\n" + getUser();
    const current = () => getTenant() + "\n" + getUser() === scope;
    if (other) {
      const ok = await askConfirm({ title: tr("pjx.first_replace_title"), body: tr("pjx.first_replace_body", { name: displayName(other) }), confirmLabel: tr("pjx.first_replace") });
      if (!ok || !current()) return;
    }
    if (unknown) {
      const ok = await askConfirm({ title: tr("pjx.first_again_title"), body: tr("pjx.first_again_body"), confirmLabel: tr("pjx.first_again") });
      if (!ok || !current()) return;
    } else if (waiting && !files.length) {
      // The Agent only knows that there were files. Another browser does not have them.
      const ok = await askConfirm({ title: tr("pjx.first_nofiles_title"), body: tr("pjx.first_nofiles_body"), confirmLabel: tr("pjx.first_nofiles") });
      if (!ok || !current()) return;
    }
    await sendFirstPrompt(name, first.id, waiting ? files : [], { again: !waiting, mayDuplicate: unknown, replaces: other?.name, toast, current });
    if (current()) void useSessionsStore.getState().refresh();
  };

  return (
    <div className="pjx-band" role="status">
      <Icon name={sending ? "loading" : "warning"} spin={sending} />
      <span className="pjx-band-txt">
        {tr(sending ? "pjx.first_sending" : waiting ? "pjx.first_waiting" : unknown ? "pjx.first_unknown" : "pjx.first_failed")}
        {waiting && files.length > 0 && <span className="muted"> {files.map((f) => f.file.name).join(", ")}</span>}
        {other && !sending && <div>{tr("pjx.first_other", { name: displayName(other) })}</div>}
        {waiting && files.length > 0 && unkept && <div>{tr("pjx.first_not_kept")}</div>}
      </span>
      {waiting && (
        <>
          <input
            ref={picker}
            type="file"
            multiple
            hidden
            onChange={(e) => {
              const added = [...(e.target.files ?? [])].map((file) => ({ file, path: "" }));
              e.target.value = "";
              setFirstPromptFiles(id, [...files, ...added]);
            }}
          />
          <Button small disabled={sending || load} onClick={() => picker.current?.click()}>{tr("pjx.first_add")}</Button>
          {files.length > 0 && <Button small disabled={sending} onClick={() => setFirstPromptFiles(id, [])}>{tr("pjx.first_clear")}</Button>}
        </>
      )}
      <Button small variant="primary" disabled={sending || load || !reachable} onClick={() => void send()}>
        {tr(other ? "pjx.first_replace" : waiting ? "pjx.first_send" : "pjx.first_again")}
      </Button>
    </div>
  );
}
