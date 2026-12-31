// The first prompt of a session started from a project is stored on the Agent, which sends it once
// its files are there (ADR 0158 decision 6). This holds the files of a launch whose upload did not
// finish, so that the band in the session can send them. They are kept in this browser too: a
// pasted screenshot has no file on disk to choose again after a reload.
import { create } from "zustand";
import { uploadLaunchFiles, type LaunchFile } from "../repos/launchDelivery.ts";
import { errText } from "../../core/api/client.ts";
import { readAttachDraft, restoreAttachDraftFile, settleAttachDraft, writeAttachDraft, type AttachDraftRec } from "../../lib/attachDraft.ts";
import { t } from "../../lib/i18n/index.ts";
import type { useToast } from "../../ui/ToastProvider.tsx";
import { deliverProjectPrompt } from "./api.ts";

/** Both by the prompt's id, which no other session or workspace has. */
interface FirstPrompts {
  /** Absent until they were read back. */
  files: Record<string, LaunchFile[]>;
  /** Prompts this tab is sending: the band must not offer a second send. */
  sending: Record<string, boolean>;
  /** Only this page has the files: the band says that leaving it loses them. */
  unkept: Record<string, boolean>;
}
export const useFirstPrompts = create<FirstPrompts>(() => ({ files: {}, sending: {}, unkept: {} }));

const storeKey = (prompt: string) => "af.project-prompt." + prompt;

export function setFirstPromptFiles(prompt: string, files: LaunchFile[]): void {
  useFirstPrompts.setState((s) => ({ files: { ...s.files, [prompt]: files } }));
  void writeAttachDraft(
    storeKey(prompt),
    files.map(({ file, path }) => ({ name: file.name, type: file.type, image: file.type.startsWith("image/"), path, file })),
  );
  void checkKept(prompt);
}

// The check of each prompt that started last. An older one can end later, with what it read before.
const lastCheck = new Map<string, symbol>();

/** Notes whether the browser holds the files of this page, once the write has landed: it can be
 *  refused (quota, a private window) without a word, and another tab can put its own there. */
export async function checkKept(prompt: string): Promise<void> {
  const me = Symbol();
  lastCheck.set(prompt, me);
  await settleAttachDraft(storeKey(prompt));
  if (lastCheck.get(prompt) !== me) return;
  const files = useFirstPrompts.getState().files[prompt] ?? [];
  const recs = files.length ? await readAttachDraft(storeKey(prompt)) : [];
  const same = await Promise.all(files.map((f, i) => sameFile(f, recs[i])));
  if (lastCheck.get(prompt) !== me) return;
  const unkept = recs.length !== files.length || same.includes(false);
  useFirstPrompts.setState((s) => ({ unkept: { ...s.unkept, [prompt]: unkept } }));
}

async function sameFile({ file, path }: LaunchFile, rec?: AttachDraftRec): Promise<boolean> {
  if (!rec || rec.path !== path || rec.name !== file.name) return false;
  if (path) return true; // no other upload has this path
  // Every pasted screenshot has the same name.
  if (rec.bytes?.byteLength !== file.size) return false;
  const stored = new Uint8Array(rec.bytes);
  const own = await file.arrayBuffer().then((b) => new Uint8Array(b), () => null);
  return !!own && own.every((b, i) => b === stored[i]);
}

/** Reads back what an earlier page kept. What this page already holds is newer. */
export async function loadFirstPromptFiles(prompt: string): Promise<void> {
  const files = (await readAttachDraft(storeKey(prompt))).flatMap((rec) => {
    const file = restoreAttachDraftFile(rec);
    return file ? [{ file, path: rec.path }] : [];
  });
  useFirstPrompts.setState((s) => (s.files[prompt] ? s : { files: { ...s.files, [prompt]: files } }));
}

const setSending = (prompt: string, on: boolean) => useFirstPrompts.setState((s) => ({ sending: { ...s.sending, [prompt]: on } }));

/** Uploads what is still missing and has the Agent send the prompt. False when it was not sent, or
 *  nobody knows: the session's row then says which, and the files are kept. */
export async function sendFirstPrompt(session: string, prompt: string, files: LaunchFile[], opts: { again?: boolean; mayDuplicate?: boolean; replaces?: string; toast: ReturnType<typeof useToast>; current: () => boolean }): Promise<boolean> {
  const { again, mayDuplicate, replaces, toast, current } = opts;
  if (useFirstPrompts.getState().sending[prompt]) return false;
  setSending(prompt, true);
  const unsent = async () => {
    if (!again) await checkKept(prompt); // the launch form forgets its own draft next
    return false;
  };
  try {
    if (!again) setFirstPromptFiles(prompt, files); // before the upload, which a reload can end
    const uploaded = await uploadLaunchFiles(session, files, toast, current);
    if (!again) setFirstPromptFiles(prompt, uploaded);
    if (!current() || uploaded.some((f) => !f.path)) return await unsent();
    const res = await deliverProjectPrompt(session, prompt, { ...(again ? { again, mayDuplicate } : { files: uploaded.map((f) => f.path) }), replaces });
    if (res.error) {
      if (current()) toast(res.error === "unclear" ? t("pjx.first_unclear") : t("rp.first_prompt_failed", { err: errText(res.error) }), { kind: "error" });
      return await unsent();
    }
    setFirstPromptFiles(prompt, []);
    return true;
  } finally {
    setSending(prompt, false);
  }
}
