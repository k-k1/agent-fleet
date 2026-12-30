// The first prompt of a session started from a project is stored on the Agent, which sends it once
// its files are there (ADR 0158 decision 6). This holds the files of a launch whose upload did not
// finish, so that the band in the session can send them. They live in this tab only: after a
// reload the member picks them again, and the task itself is still on the Agent.
import { create } from "zustand";
import { uploadLaunchFiles, type LaunchFile } from "../repos/launchDelivery.ts";
import { errText } from "../../core/api/client.ts";
import { t } from "../../lib/i18n/index.ts";
import type { useToast } from "../../ui/ToastProvider.tsx";
import { deliverProjectPrompt } from "./api.ts";

interface FirstPrompts {
  files: Record<string, LaunchFile[]>;
  /** Sessions whose prompt this tab is sending: the band must not offer a second send. */
  sending: Record<string, boolean>;
}
export const useFirstPrompts = create<FirstPrompts>(() => ({ files: {}, sending: {} }));

export const setFirstPromptFiles = (session: string, files: LaunchFile[]) =>
  useFirstPrompts.setState((s) => ({ files: { ...s.files, [session]: files } }));

const setSending = (session: string, on: boolean) => useFirstPrompts.setState((s) => ({ sending: { ...s.sending, [session]: on } }));

/** Uploads what is still missing and has the Agent send the prompt. False when it was not sent, or
 *  nobody knows: the session's row then says which, and the files are kept. */
export async function sendFirstPrompt(session: string, prompt: string, files: LaunchFile[], opts: { again?: boolean; mayDuplicate?: boolean; toast: ReturnType<typeof useToast>; current: () => boolean }): Promise<boolean> {
  const { again, mayDuplicate, toast, current } = opts;
  if (useFirstPrompts.getState().sending[session]) return false;
  setSending(session, true);
  try {
    const uploaded = await uploadLaunchFiles(session, files, toast, current);
    setFirstPromptFiles(session, uploaded);
    if (!current() || uploaded.some((f) => !f.path)) return false;
    const res = await deliverProjectPrompt(session, prompt, again ? { again, mayDuplicate } : { files: uploaded.map((f) => f.path) });
    if (res.error) {
      if (current()) toast(res.error === "unclear" ? t("pjx.first_unclear") : t("rp.first_prompt_failed", { err: errText(res.error) }), { kind: "error" });
      return false;
    }
    setFirstPromptFiles(session, []);
    return true;
  } finally {
    setSending(session, false);
  }
}
