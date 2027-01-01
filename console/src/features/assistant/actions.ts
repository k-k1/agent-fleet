// Where a fact leads. Every destination is one the Console builds from the fact's own reference.
// None of them starts, answers or changes anything by itself.
import { openSessionByName } from "../sessions/open.ts";
import { openWorkItemRef } from "../workitems/openUrl.ts";
import { openChanges } from "../scm/open.ts";
import type { Repo } from "../repos/store.ts";
import { workItemPageURL } from "../workitems/pageUrl.ts";
import { getFoldScopeRev } from "../../lib/foldStore.ts";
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
  /** The part of the full Console that shows what it opens: a view of the left pane, or the
   *  dialogs of the cloud sign-ins. Without that part it would lead nowhere. */
  needs?: "schedules" | "memo" | "logins";
  run(): void;
}

/** The actions of a fact, the main one first. `repos` are the working copies the Console can open,
 *  `opens` tells whether a session is one it can open. */
export function factActions(f: Fact, repos: Repo[], opens: (session: string) => boolean): FactAction[] {
  const out: FactAction[] = [];
  const add = (label: MsgKey, icon: string, run: () => void, needs?: FactAction["needs"]) => out.push({ label, icon, run, needs });
  const session = f.sessions?.find((s) => opens(s.name))?.name;
  const item = f.item ?? "";
  switch (f.kind) {
    case "sign_in":
      if (f.provider === "mcp") add("asst.main.do.reconnect", "key", () => useSettingsUI.getState().openSettings("mcp", { target: "mcp:" + item }));
      if (f.provider === "agent") add("asst.main.do.sign_in", "key", () => useSettingsUI.getState().openSettings("credentials", { target: item }));
      if (f.provider === "aws" || f.provider === "gcp") add("asst.main.do.sign_in", "key", () => void openCloudSignIn(f.provider as "aws" | "gcp", item), "logins");
      return out;
    case "pull_request":
    case "work_item":
      if (f.provider && item) {
        const ref = { provider: f.provider, key: item };
        // The fact's URL can name any page. Only the item's own page goes on, rebuilt from its parts.
        const page = workItemPageURL(f.provider, item, f.url ?? "");
        add(f.kind === "work_item" ? "asst.main.do.open_item" : "asst.main.do.open_pr", "link-external", () => openWorkItemRef(ref, page));
      }
      break;
    case "working_copy": {
      // By the whole path: a copy elsewhere can have the folder name of one the Console lists.
      const repo = repos.find((r) => !!r.path && f.key === "copy:" + r.path);
      if (repo) add("asst.main.do.open_changes", "diff", () => openChanges(repo.name));
      break;
    }
    case "schedule":
      if (item) add("asst.main.do.open_schedule", "calendar", () => useSchedulesStore.getState().revealSchedule(item), "schedules");
      return out;
    case "queue":
      if (item) add("asst.main.do.open_queue", "list-ordered", () => useMemoStore.getState().revealCategory(item, false), "memo");
      return out;
  }
  if (session) add("asst.main.do.open_session", "comment-discussion", () => openSessionByName(session));
  return out;
}

/** The sign-in a run waits for, as its own notice opens it. When it is no longer asked for, the
 *  profiles in Settings. */
async function openCloudSignIn(provider: "aws" | "gcp", profile: string): Promise<void> {
  const rev = getFoldScopeRev();
  const store = provider === "aws" ? useAwsLoginStore : useGcpLoginStore;
  await store.getState().refresh();
  if (getFoldScopeRev() !== rev) return; // the profile was another user's or tenant's
  const { requests, open } = store.getState();
  const req = (requests as { id: string; profile: string }[]).find((r) => r.profile === profile);
  if (req) open(req.id);
  else useSettingsUI.getState().openSettings(provider === "aws" ? "awsprofiles" : "gcp");
}
