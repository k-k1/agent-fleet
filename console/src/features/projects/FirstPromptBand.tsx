// FirstPromptBand — in a session started from a project, the first task that has not arrived: it
// still waits for its files, or its delivery failed or had no known end.
import { useRef } from "react";
import { Icon } from "../../ui/Icon.tsx";
import { Button } from "../../ui/Button.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { getTenant, getUser } from "../../core/api/client.ts";
import { isManagedSession, type Session } from "../../types/session.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { sendFirstPrompt, setFirstPromptFiles, useFirstPrompts } from "./firstPrompt.ts";
import type { LaunchFile } from "../repos/launchDelivery.ts";
import "./projects.css";

const NONE: LaunchFile[] = [];

export function FirstPromptBand({ session }: { session?: Session | null }) {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const picker = useRef<HTMLInputElement>(null);
  const name = session?.name ?? "";
  const files = useFirstPrompts((s) => s.files[name] ?? NONE);
  const sending = useFirstPrompts((s) => !!s.sending[name]);
  const first = session?.projectPrompt;
  if (!session || !first || (!first.waiting && session.initialPromptState === "pending")) return null;
  const waiting = !!first.waiting;
  const unknown = !waiting && session.initialPromptState !== "failed";
  // Until its turn ends the prompt is most likely in it, or queued behind it: some runtimes confirm
  // an input only with the turn's result.
  if (unknown && session.alive && session.state !== "idle" && !sending) return null;
  // Typing needs a running terminal; a Managed session is started by the delivery.
  const reachable = session.alive || isManagedSession(session);

  const send = async () => {
    const scope = getTenant() + "\n" + getUser();
    const current = () => getTenant() + "\n" + getUser() === scope;
    if (unknown) {
      const ok = await askConfirm({ title: tr("pjx.first_again_title"), body: tr("pjx.first_again_body"), confirmLabel: tr("pjx.first_again") });
      if (!ok || !current()) return;
    } else if (waiting && !files.length) {
      // The files of the launch live in one tab, so a reload loses them, and the Agent only knows
      // that there were some.
      const ok = await askConfirm({ title: tr("pjx.first_nofiles_title"), body: tr("pjx.first_nofiles_body"), confirmLabel: tr("pjx.first_nofiles") });
      if (!ok || !current()) return;
    }
    await sendFirstPrompt(name, first.id, waiting ? files : [], { again: !waiting, mayDuplicate: unknown, toast, current });
    if (current()) void useSessionsStore.getState().refresh();
  };

  return (
    <div className="pjx-band" role="status">
      <Icon name={sending ? "loading" : "warning"} spin={sending} />
      <span className="pjx-band-txt">
        {tr(sending ? "pjx.first_sending" : waiting ? "pjx.first_waiting" : unknown ? "pjx.first_unknown" : "pjx.first_failed")}
        {waiting && files.length > 0 && <span className="muted"> {files.map((f) => f.file.name).join(", ")}</span>}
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
              setFirstPromptFiles(name, [...files, ...added]);
            }}
          />
          <Button small disabled={sending} onClick={() => picker.current?.click()}>{tr("pjx.first_add")}</Button>
          {files.length > 0 && <Button small disabled={sending} onClick={() => setFirstPromptFiles(name, [])}>{tr("pjx.first_clear")}</Button>}
        </>
      )}
      <Button small variant="primary" disabled={sending || !reachable} onClick={() => void send()}>
        {tr(waiting ? "pjx.first_send" : "pjx.first_again")}
      </Button>
    </div>
  );
}
