// The first prompt of a session started from a project is stored on the Agent, which sends it once
// its files are there (ADR 0158 decision 6). This holds the files of a launch whose upload did not
// finish, so that the band in the session can send them. They are kept in this browser too: a
// pasted screenshot has no file on disk to choose again after a reload.
import { create } from "zustand";
import { uploadLaunchFiles, type LaunchFile } from "../repos/launchDelivery.ts";
import { errText } from "../../core/api/client.ts";
import { readAttachDraft, restoreAttachDraftFile, settleAttachDraft, writeAttachDraft } from "../../lib/attachDraft.ts";
import { t } from "../../lib/i18n/index.ts";
import type { useToast } from "../../ui/ToastProvider.tsx";
import { deliverProjectPrompt } from "./api.ts";

/** Both by the prompt's id, which no other session or workspace has. */
interface FirstPrompts {
  /** Absent until they were read back. */
  files: Record<string, LaunchFile[]>;
  /** Prompts this tab is sending: the band must not offer a second send. */
  sending: Record<string, boolean>;
}
export const useFirstPrompts = create<FirstPrompts>(() => ({ files: {}, sending: {} }));

const storeKey = (prompt: string) => "af.project-prompt." + prompt;

export function setFirstPromptFiles(prompt: string, files: LaunchFile[]): void {
  useFirstPrompts.setState((s) => ({ files: { ...s.files, [prompt]: files } }));
  void writeAttachDraft(
    storeKey(prompt),
    files.map(({ file, path }) => ({ name: file.name, type: file.type, image: file.type.startsWith("image/"), path, file })),
  );
}

/** Reads back what an earlier page kept. What this page already holds is newer. */
export async function loadFirstPromptFiles(prompt: string): Promise<void> {
  const files = (await readAttachDraft(storeKey(prompt))).flatMap((rec) => {
    const file = restoreAttachDraftFile(rec);
    return file ? [{ file, path: rec.path }] : [];
  });
  useFirstPrompts.setState((s) => (s.files[prompt] ? s : { files: { ...s.files, [prompt]: files } }));
}

/** Whether the browser holds all of them, once the write has landed: it can be refused (quota, a
 *  private window) without a word. */
async function filesKept(prompt: string, files: LaunchFile[]): Promise<boolean> {
  await settleAttachDraft(storeKey(prompt));
  return (await readAttachDraft(storeKey(prompt))).length === files.length;
}

const setSending = (prompt: string, on: boolean) => useFirstPrompts.setState((s) => ({ sending: { ...s.sending, [prompt]: on } }));

/** Uploads what is still missing and has the Agent send the prompt. False when it was not sent, or
 *  nobody knows: the session's row then says which, and the files are kept. */
export async function sendFirstPrompt(session: string, prompt: string, files: LaunchFile[], opts: { again?: boolean; mayDuplicate?: boolean; toast: ReturnType<typeof useToast>; current: () => boolean }): Promise<boolean> {
  const { again, mayDuplicate, toast, current } = opts;
  if (useFirstPrompts.getState().sending[prompt]) return false;
  setSending(prompt, true);
  // The launch form forgets its own draft next, so the files have to be kept by then, or the member
  // has to know that only this page has them.
  const unsent = async (kept: LaunchFile[]) => {
    if (!again && !(await filesKept(prompt, kept)) && current()) toast(t("pjx.first_not_kept"), { kind: "warn", persist: true });
    return false;
  };
  try {
    if (!again) setFirstPromptFiles(prompt, files); // before the upload, which a reload can end
    const uploaded = await uploadLaunchFiles(session, files, toast, current);
    if (!again) setFirstPromptFiles(prompt, uploaded);
    if (!current() || uploaded.some((f) => !f.path)) return await unsent(uploaded);
    const res = await deliverProjectPrompt(session, prompt, again ? { again, mayDuplicate } : { files: uploaded.map((f) => f.path) });
    if (res.error) {
      if (current()) toast(res.error === "unclear" ? t("pjx.first_unclear") : t("rp.first_prompt_failed", { err: errText(res.error) }), { kind: "error" });
      return await unsent(uploaded);
    }
    setFirstPromptFiles(prompt, []);
    return true;
  } finally {
    setSending(prompt, false);
  }
}
