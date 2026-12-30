// InsertInstructions — puts the project's instructions, as they are now, into the message box. A
// change to them reaches a running session only this way, and so do they reach a session that
// started without a task or lost its conversation (ADR 0158 decisions 6 and 7). It never sends.
import { useRef, useState } from "react";
import { Icon } from "../../ui/Icon.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { errText, getTenant, getUser } from "../../core/api/client.ts";
import { listProjects } from "./api.ts";

export function InsertInstructions({ session, projectId, disabled, onInsert }: {
  session: string;
  projectId: string;
  disabled: boolean;
  onInsert: (text: string) => void;
}) {
  const tr = useT();
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const scope = () => getTenant() + "\n" + getUser() + "\n" + session;
  const here = useRef("");
  here.current = scope();

  const insert = async () => {
    const from = here.current;
    setBusy(true);
    const res = await listProjects();
    setBusy(false);
    if (here.current !== from || scope() !== from) return; // another session's box by now
    if (res.error) {
      toast(tr("pjx.insert_failed", { err: res.error === "unclear" ? tr("pjx.insert_no_answer") : errText(res.error) }), { kind: "error" });
      return;
    }
    const project = res.projects.find((p) => p.id === projectId);
    const text = project?.instructions.trim();
    if (!project) toast(tr("pjx.insert_gone"), { kind: "error" });
    else if (!text) toast(tr("pjx.insert_none", { name: project.name }), { kind: "info" });
    else onInsert(`Instructions of the project ${JSON.stringify(project.name)}:\n${text}`);
  };

  return (
    <button type="button" className="ghost mirror-attach-btn" title={tr("pjx.insert")} aria-label={tr("pjx.insert")} disabled={disabled || busy} onClick={() => void insert()}>
      <Icon name={busy ? "loading" : "project"} spin={busy} />
    </button>
  );
}
