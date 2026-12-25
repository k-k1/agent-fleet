// WorkItemModalHost renders the work item detail and report modals for the whole app (#1659).
//
// They used to live inside WorkItemsSection, so only a rail row could open them. A ticket link in
// the mirror has to reach the same panel — with the rail collapsed, on a phone, or in a layout
// where the section never mounted — so the state moved to a store (modal.ts) and the launch
// hand-off moved here with it. Mounted once, next to StartHost.
import { useEffect } from "react";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { api, errText, raw, sessionLinkItem, sessionUnlinkItem } from "../../core/api/client.ts";
import { restoreFailText } from "../sessions/restoreError.ts";
import { t, useT } from "../../lib/i18n/index.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useReposStore, useLaunchSeed, useLaunchTarget, type Repo } from "../repos/store.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { useWorkspaceStore, wsRunning } from "../../core/store/workspace.ts";
import { getSettings, setSetting, useSettings } from "../../lib/settings.ts";
import { liveRepoMap, withRepoEntry } from "../../lib/settings/repoMap.ts";
import { openSessionChat, openSessionTerminal } from "../sessions/open.ts";
import { agentOf } from "../../agents/registry.ts";
import { useWorkItemStore } from "./store.ts";
import { useWorkItemModal } from "./modal.ts";
import { WorkItemReportModal } from "./WorkItemReportModal.tsx";
import { WorkItemDetailModal } from "./WorkItemDetailModal.tsx";
import { readShelf, resolveSessionRef, useArchivedFor, type ResolvedSessionRef } from "./sessionRefs.ts";
import { branchForItem, dedupeWorkItems, launchKind, launchRepoFor, linkChoices, promptForItem, reportSessions, reviewBranchForItem, sessionsOnItem, startedOnServer, titleForItem, type WorkItem } from "./read.ts";
import { forgeItemPage, forgePageBase, isForgeProvider } from "./pageUrl.ts";
import { displayName } from "../../lib/sessionview.ts";
import { sameWorkItem } from "../sessions/sessionLinks.ts";
import "./workitems.css";

/** Opens a session a ticket was started in. A slug that is not on the live list used to open
 * nothing at all (#1108): the shelf is read fresh at the click — the rail's started badge reaches
 * here with no modal open — and an archived session is offered back; a slug on neither list is
 * said to be gone. If the shelf cannot be read (a stopped workspace), it falls through to the
 * plain open, which is what it always did. */
export function useOpenWorkItemSession(): (name: string) => Promise<void> {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const openLive = (name: string) => {
    const s = useSessionsStore.getState().sessions.find((x) => x.name === name);
    (agentOf(s?.kind || "claude").caps.chat ? openSessionChat : openSessionTerminal)(name);
  };
  return async (name: string) => {
    if (useSessionsStore.getState().sessions.some((s) => s.name === name)) return openLive(name);
    const shelf = readShelf(await api("api/sessions/archived").catch(() => null));
    if (!shelf) return openLive(name);
    const ref = resolveSessionRef(name, [], shelf);
    if (ref.state === "gone") {
      toast(t("wi.session_gone", { name }), { kind: "error" });
      return;
    }
    const label = ref.title || name;
    // A session whose folder is gone restores all the same, as on the shelf: its conversation
    // can still be read, it just cannot resume — so the confirm says that rather than refusing.
    const ok = await askConfirm({
      title: tr("wi.restore_title"),
      body:
        tr("wi.restore_body", { name: label }) +
        (ref.session?.resumable === false ? "\n" + tr("wi.restore_folder_gone") : ""),
      confirmLabel: tr("arch.restore"),
      danger: false,
    });
    if (!ok) return;
    const res = await raw(`api/sessions/${encodeURIComponent(name)}/restore`, { method: "POST" }).catch(() => null);
    if (!res?.ok) {
      toast(await restoreFailText(res));
      return;
    }
    // Open only once the row is on the list: a chat pane draws nothing for a session the list
    // does not have, and refresh() keeps the old list when its read fails.
    await useSessionsStore.getState().refresh();
    if (!useSessionsStore.getState().sessions.some((s) => s.name === name)) {
      toast(t("wi.restored_not_listed", { name: label }), { kind: "warn", persist: true });
      return;
    }
    openLive(name);
  };
}

export function WorkItemModalHost() {
  const detail = useWorkItemModal((s) => s.detail);
  const report = useWorkItemModal((s) => s.report);
  const close = useWorkItemModal((s) => s.close);
  const openReport = useWorkItemModal((s) => s.openReport);
  const tenant = useTenantStore((s) => s.tenant);
  const payload = useWorkItemStore((s) => s.payload);
  const repos = useReposStore((s) => s.repos);
  const settings = useSettings();
  const sessions = useSessionsStore((s) => s.sessions);
  const running = useWorkspaceStore((s) => wsRunning(s.state));
  const seed = useLaunchSeed((s) => s.set);
  const openLaunch = useLaunchTarget((s) => s.open);
  const startHub = useSessionsStore((s) => s.openStart);
  const openSession = useOpenWorkItemSession();

  // A panel for the previous tenant's ticket must not survive a tenant switch.
  useEffect(() => close, [tenant, close]);

  const ledger = payload?.sessions || [];

  // The ledger names a slug; what the modals show for it is looked up here (#1108). The shelf is
  // read only while a modal lists a slug that is not on the live list.
  const shownRefs = [detail?.item, report].flatMap((i) => (i ? sessionsOnItem(ledger, sessions, i.provider, i.key) : []));
  const missing = [...new Set(shownRefs.map((r) => r.sessionName))].filter((n) => !sessions.some((s) => s.name === n));
  const archived = useArchivedFor(missing);
  const sessionRef = (name: string): ResolvedSessionRef => resolveSessionRef(name, sessions, archived);

  // reviewBranch: the PR's head branch, when the detail modal's live read resolved one and the
  // launch is landing in a fresh worktree (WorkItemDetailModal only sets it in that case).
  // headRef: set instead of it when that branch is in another repository; a new branch starts there.
  const seedFor = (item: WorkItem, reviewBranch = "", headRef = "", taken: (string | undefined)[] = []) => {
    seed(promptForItem(item, undefined, reviewBranch, headRef), titleForItem(item), "", "", "", {
      provider: item.provider,
      key: item.key,
      url: forgeItemPage(item),
      base: headRef,
      branch: headRef ? reviewBranchForItem(item, taken) : branchForItem(item, settings.workItemBranchTemplate),
      title: item.title,
      type: item.type || "",
      labels: item.labels ?? [],
      // A live read resolves a stand-in into a new item (WorkItemDetailModal's launchItem); the
      // stand-in passed through unchanged still has its guessed kind.
      kind: launchKind(item.kind, !!detail?.reference && item === detail.item),
    });
  };

  // Hand off to the existing launch stack only once the detail modal has settled WHERE
  // (docs/log/80 §80.8). A ticket knows nothing about working copies — a GitHub item names a
  // repository at most, Jira not even that — so the repository and new-worktree vs. existing-copy
  // choice are already decided by the time this runs.
  //
  // reviewBranch, when set, checks that branch out in the new worktree instead of cutting one
  // from the template (docs/log/80 §80.24) — reviewing a pull request means reading the code
  // it already has, not starting a new branch from it. It is dropped for inPlace: the user
  // picked that existing copy by hand, and launching it on a DIFFERENT branch than the one they
  // saw in the picker would be a silent switch under them.
  const pickTarget = (item: WorkItem, target: Repo, inPlace: boolean, reviewBranch: string, headRef: string) => {
    // An existing copy stays on its own branch, so the prompt names the review's only where it is that.
    seedFor(item, inPlace && target.branch !== reviewBranch ? "" : reviewBranch, inPlace ? "" : headRef, repos.filter((r) => r.name === target.name || r.parent === target.name).map((r) => r.branch));
    close();
    openLaunch(target, inPlace ? "" : reviewBranch, inPlace);
  };

  // Defer to the start hub (the clone path) only when there is no working copy at all.
  const toStartHub = (item: WorkItem) => {
    seedFor(item);
    close();
    startHub();
  };

  if (detail) {
    const opened = detail.item;
    // A cached issue has no live detail read. Use the same row the rail picks from overlapping
    // queries, with the opening row as a fallback if a refresh removes it from the inbox.
    const cached = !detail.reference && opened.provider === "github" && opened.kind === "issue" && payload
      ? dedupeWorkItems(payload.items.filter((row) => row.provider === opened.provider && row.key === opened.key))[0]
      : undefined;
    const item = cached ?? opened;
    const queryHint = payload?.queries.find((q) => q.id === item.queryId)?.repoHint || "";
    const launch = launchRepoFor(item, { link: detail.repoHint, query: queryHint, map: liveRepoMap(settings.workItemRepoMap) }, repos);
    return (
      <WorkItemDetailModal
        // A second link clicked while the panel is open re-points it; the key resets the launch
        // choices, which belong to the previous ticket. A GitLab or Gitea / Forgejo key can be two
        // servers' item, and the live read of one must not stay on the other's panel.
        key={`${item.provider}:${item.key}:${forgePageBase(item.provider, item.key, item.url)}`}
        item={item}
        reference={detail.reference}
        repos={repos}
        defaultRepo={launch.repo}
        defaultSource={launch.source}
        // Read the map at launch rather than from this render. Entries are merged per entry with
        // the server copy on save and hydrate (lib/settings/repoMap.ts), so what another tab or
        // device learned in between survives, and a forgotten entry stays forgotten.
        onRemember={(scope, repo) => setSetting("workItemRepoMap", withRepoEntry(getSettings().workItemRepoMap, scope, repo))}
        onForget={(scope) => setSetting("workItemRepoMap", withRepoEntry(getSettings().workItemRepoMap, scope, ""))}
        started={startedOnServer(sessionsOnItem(ledger, sessions, item.provider, item.key), item)}
        onClose={close}
        onPick={(target, inPlace, reviewBranch, resolved, headRef) => pickTarget(resolved, target, inPlace, reviewBranch, headRef)}
        onStartHub={(resolved) => toStartHub(resolved)}
        sessionRef={sessionRef}
        onOpenSession={(name) => {
          close();
          void openSession(name);
        }}
        // openReport closes the detail modal in the same update: never stack two modals.
        onReport={openReport}
        linkChoices={linkChoices(sessions, item.provider, item.key, displayName)}
        // Only while the Workspace runs: the Agent holds the links, and a stopped one would turn
        // every Link or Remove into an error after the confirmation.
        onLink={running ? async (name, role, resolved) => {
          // "" means success to the panel, so every failure needs a text.
          try {
            const r = await sessionLinkItem(name, {
              provider: item.provider,
              key: item.key,
              role,
              title: resolved.title,
              // A pasted pull request address may end in a slash, which the board does not
              // take for a pull request.
              url: resolved.url.replace(/\/+$/, ""),
            });
            // Session names are per workspace: a late answer must not land on another
            // tenant's list.
            if (useTenantStore.getState().tenant !== tenant) return "";
            if (r?.error) return errText(r.error) || t("err.unknown");
            if (!Array.isArray(r?.links)) return t("err.unknown");
            useSessionsStore.getState().setLinks(name, r.links);
            return r.links.some((l) => sameWorkItem(l, item.provider, item.key)) ? "" : t("wi.link_full");
          } catch (e) {
            return (e instanceof Error ? e.message : String(e)) || t("err.unknown");
          }
        } : undefined}
        onUnlink={running ? async (name) => {
          try {
            const r = await sessionUnlinkItem(name, item.provider, item.key, isForgeProvider(item.provider) ? item.url : "");
            return r?.error ? errText(r.error) : "";
          } catch (e) {
            return e instanceof Error ? e.message : String(e);
          }
        } : undefined}
      />
    );
  }
  if (report) {
    return (
      <WorkItemReportModal
        item={report}
        sessions={reportSessions(sessionsOnItem(ledger, sessions, report.provider, report.key), report)}
        sessionRef={sessionRef}
        onClose={close}
      />
    );
  }
  return null;
}
