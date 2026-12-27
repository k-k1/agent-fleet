// Where a fact leads. Every destination is one the Console builds from the fact's own reference.
// None of them starts, answers or changes anything by itself.
import { openSessionByName } from "../sessions/open.ts";
import { openWorkItemRef } from "../workitems/openUrl.ts";
import { openChanges } from "../scm/open.ts";
import { useReposStore } from "../repos/store.ts";
import { useSchedulesStore } from "../schedules/store.ts";
import { useMemoStore } from "../memo/store.ts";
import { useSettingsUI } from "../settings/store.ts";
import { useAwsLoginStore } from "../awslogin/store.ts";
import { useGcpLoginStore } from "../gcplogin/store.ts";
import type { MsgKey } from "../../lib/i18n/index.ts";
import type { Fact } from "./api.ts";

export interface FactAction {
  label: MsgKey;
  icon: string;
  run(): void;
}

/** The actions of a fact, the main one first. */
export function factActions(f: Fact): FactAction[] {
  const out: FactAction[] = [];
  const add = (label: MsgKey, icon: string, run: () => void) => out.push({ label, icon, run });
  const session = f.sessions?.[0]?.name;
  const item = f.item ?? "";
  switch (f.kind) {
    case "sign_in":
      if (f.provider === "mcp") add("asst.main.do.reconnect", "key", () => useSettingsUI.getState().openSettings("mcp"));
      if (f.provider === "agent") add("asst.main.do.sign_in", "key", () => useSettingsUI.getState().openSettings("credentials", { target: item }));
      if (f.provider === "aws" || f.provider === "gcp") add("asst.main.do.sign_in", "key", () => void openCloudSignIn(f.provider as "aws" | "gcp", item));
      return out;
    case "pull_request":
    case "work_item":
      if (f.provider && item) {
        const ref = { provider: f.provider, key: item };
        add(f.kind === "work_item" ? "asst.main.do.open_item" : "asst.main.do.open_pr", "link-external", () => openWorkItemRef(ref, f.url));
      }
      break;
    case "working_copy":
      if (f.folder && useReposStore.getState().repos.some((r) => r.name === f.folder)) {
        const folder = f.folder;
        add("asst.main.do.open_changes", "diff", () => openChanges(folder));
      }
      break;
    case "schedule":
      if (item) add("asst.main.do.open_schedule", "calendar", () => useSchedulesStore.getState().revealSchedule(item));
      return out;
    case "queue":
      if (item) add("asst.main.do.open_queue", "list-ordered", () => useMemoStore.getState().revealCategory(item, false));
      return out;
  }
  if (session) add("asst.main.do.open_session", "comment-discussion", () => openSessionByName(session));
  return out;
}

/** The sign-in a run waits for, as its own notice opens it. When it is no longer asked for, the
 *  profiles in Settings. */
async function openCloudSignIn(provider: "aws" | "gcp", profile: string): Promise<void> {
  const store = provider === "aws" ? useAwsLoginStore : useGcpLoginStore;
  await store.getState().refresh();
  const { requests, open } = store.getState();
  const req = (requests as { id: string; profile: string }[]).find((r) => r.profile === profile);
  if (req) open(req.id);
  else useSettingsUI.getState().openSettings(provider === "aws" ? "ssm" : "gcp");
}
