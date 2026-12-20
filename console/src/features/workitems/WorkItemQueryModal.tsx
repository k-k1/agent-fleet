// Saved queries for the work item inbox (docs/log/80 §80.16-1). Deliberately a plain list +
// one small form: af holds the query, not a copy of the tracker, so the "filter UI" IS
// this text field. GitHub search syntax goes in as-is, JQL likewise.
//
// Bitbucket, GitLab and Gitea / Forgejo are the exceptions (§80.22, #6297): their query is not a
// dialect the member already writes but a shape af invented (the leading "where to look",
// `reviewers.uuid="@me"`), so it is assembled from the connection's own lists instead of typed.
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useEffect, useRef, useState } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button, IconButton } from "../../ui/Button.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { t, useT } from "../../lib/i18n/index.ts";
import { api, errText } from "../../core/api/client.ts";
import { forgeConns } from "../settings/connect/ForgeCards.tsx";
import { useReposStore } from "../repos/store.ts";
import { setSetting, useSettings } from "../../lib/settings.ts";
import { bitbucketRepoList, forgeRepoList, workItemQueryCreate, workItemQueryDelete, workItemQueryUpdate } from "./api.ts";
import { BB_INTENTS, bbNeedsRepo, bbQueries, bbRepoNames, bbWorkspaceOf, bbWorkspaces } from "./bitbucketQuery.ts";
import type { BbIntent } from "./bitbucketQuery.ts";
import { FORGE_INTENTS, forgeNeedsRepo, forgeQueries } from "./forgeQuery.ts";
import type { ForgeIntent, ForgeQueryProvider } from "./forgeQuery.ts";
import { isForgeProvider } from "./pageUrl.ts";
import { DEFAULT_BRANCH_TEMPLATE, PROVIDER_NAMES, branchForItem } from "./read.ts";
import type { QuerySaveOutcome, WorkItemQuery } from "./read.ts";
import { previewBranchNames } from "../repos/branchRule.ts";
import type { BranchItem } from "../repos/branchRule.ts";

// The template preview's two worked examples. The Jira one is a Bug with a Japanese title, so
// the preview shows both the kind's prefix and what an empty {slug} does.
const PREVIEW_ITEMS: BranchItem[] = [
  { provider: "github", key: "acme/web#45", title: "Fix the empty list" },
  // i18n-exempt: the non-ASCII title sample itself; translating it destroys the example (docs/log/28 §4)
  { provider: "jira", key: "PROJ-123", title: "ログイン後に一覧が空になる", type: "Bug" },
];

// The built-in template of the Agent's resolver (ADR 0103 decision 6), shown as the field's
// placeholder when the Agent answers the preview.
const RESOLVER_DEFAULT_TEMPLATE = "{prefix}{ref}-{slug}";

/** The preview rendered by the Agent's resolver for the template as typed, so it shows what a
 * launch will name the branch. null while the first answer is pending and when the Agent has
 * no resolver; the caller then renders with the Console's own branchForItem. */
function useBranchPreview(template: string): string[] | null {
  const [names, setNames] = useState<string[] | null>(null);
  useEffect(() => {
    let alive = true;
    const timer = setTimeout(() => {
      void previewBranchNames(template, PREVIEW_ITEMS).then((r) => {
        if (!alive) return;
        // An empty name falls back to temp/<random> at launch (decision 4).
        setNames(r ? r.map((n) => (n.name_empty ? "temp/…" : n.name)) : null);
      });
    }, 300);
    return () => {
      alive = false;
      clearTimeout(timer);
    };
  }, [template]);
  return names;
}

interface Props {
  queries: WorkItemQuery[];
  onClose(): void;
  /** True when the saved queries were read and applied. */
  onChanged(): Promise<boolean>;
  onSaved(): void;
}

// Default query per provider. These defaults ARE the "only my own open work" scoping
// (docs/log/80 §80.7): the initial value is where the decision not to sync everything shows.
// GitHub takes search syntax, Jira takes JQL; af only maps between them and stores each dialect
// verbatim.
//
// GitHub's default is `involves:` and not `assignee:`, because `assignee:` alone lists NO pull
// requests: GitHub does not make a PR's author its assignee (measured on a live account —
// `assignee:@me` matched 0 items over all time while `author:@me is:open` returned the open PRs),
// which read in the rail as "PRs are not shown at all".
//
// It is deliberately NOT the `(assignee:@me OR author:@me OR review-requested:@me)` form that
// would also cover reviews requested of you: the hint says to add `review-requested:@me` as a
// second saved query, or ORed into this one. (Overlapping queries are fine: the rail already
// keeps one row per provider+key.)
//
// It does name the type, `(is:issue OR is:pull-request)`: GitHub answers some accounts' searches
// with 422 "Query must include 'is:issue' or 'is:pull-request'", and without the qualifier each
// refresh of such an account costs two search requests (the Agent retries once). The union
// returns exactly the `is:issue` and `is:pull-request` results (#1715). `OR` needs the Agent's
// `advanced_search=true`, which shipped in 0.19.0; the Console cannot see the Agent's version,
// and a workspace still on an older image would show "could not parse the query" until it is
// restarted. That window was judged closed. A saved query is never rewritten: only the prefill
// of an empty form changes.
//
// Bitbucket's default is the one that cannot be used as-is (docs/log/80 §80.19.1). Measured: the
// original bet that putting the words needing replacement into the default would make the error
// explain itself did not hold (§80.22) — `workspace/repo` was saved unchanged and the resulting
// 404 was read as some other error. The assembly UI appears whenever the repository list can be
// fetched, so this default is only reached by someone who dropped to free text.
const DEFAULT_QUERY: Record<string, string> = {
  github: "is:open (is:issue OR is:pull-request) involves:@me",
  jira: "assignee = currentUser() AND statusCategory != Done",
  bitbucket: 'workspace/repo reviewers.uuid="@me"',
  // As with Bitbucket, reached only when the connected servers could not be listed.
  gitlab: "gitlab.com issues?scope=assigned_to_me",
  gitea: "gitea.example.com issues?assigned=true",
};

// Source order.
const PROVIDERS = ["github", "jira", "bitbucket", "gitlab", "gitea"];

// Bitbucket's three intents. Labels stay short (one segment line) and only the selected one gets
// a line of description: the difference between "waiting on my review" and "my own PRs" is not
// carried by the words alone, because the scope searched (repository vs. workspace) is itself
// what the answer covers.
const BB_LABEL = {
  reviewing: "wi.bb_intent_reviewing",
  repo_open: "wi.bb_intent_repo_open",
  authored: "wi.bb_intent_authored",
} as const satisfies Record<BbIntent, string>;
const BB_DESC = {
  reviewing: "wi.bb_desc_reviewing",
  repo_open: "wi.bb_desc_repo_open",
  authored: "wi.bb_desc_authored",
} as const satisfies Record<BbIntent, string>;

// GitLab says merge request where Gitea says pull request, so each has its own words.
const FORGE_LABEL = {
  gitlab: {
    assigned: "wi.forge_intent_assigned",
    reviewing: "wi.bb_intent_reviewing",
    authored: "wi.forge_intent_authored_mr",
    repo_issues: "wi.forge_intent_repo_issues",
    repo_requests: "wi.forge_intent_repo_mrs",
  },
  gitea: {
    assigned: "wi.forge_intent_assigned",
    reviewing: "wi.bb_intent_reviewing",
    authored: "wi.bb_intent_authored",
    repo_issues: "wi.forge_intent_repo_issues",
    repo_requests: "wi.bb_intent_repo_open",
  },
} as const satisfies Record<ForgeQueryProvider, Record<ForgeIntent, string>>;
const FORGE_DESC = {
  gitlab: {
    assigned: "wi.forge_desc_assigned",
    reviewing: "wi.forge_desc_reviewing_mr",
    authored: "wi.forge_desc_authored_mr",
    repo_issues: "wi.forge_desc_repo_issues",
    repo_requests: "wi.forge_desc_repo_mrs",
  },
  gitea: {
    assigned: "wi.forge_desc_assigned",
    reviewing: "wi.bb_desc_reviewing",
    authored: "wi.forge_desc_authored",
    repo_issues: "wi.forge_desc_repo_issues",
    repo_requests: "wi.bb_desc_repo_open",
  },
} as const satisfies Record<ForgeQueryProvider, Record<ForgeIntent, string>>;

const savedKey = (provider: string, query: string) => `${provider} ${query}`;

export function WorkItemQueryModal({ queries, onClose, onChanged, onSaved }: Props) {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const repos = useReposStore((s) => s.repos);
  const settings = useSettings();
  const preview = useBranchPreview(settings.workItemBranchTemplate);
  const [provider, setProvider] = useState("github");
  const [label, setLabel] = useState("");
  const [query, setQuery] = useState(queries.length ? "" : DEFAULT_QUERY.github);
  const [repoHint, setRepoHint] = useState("");
  const [busy, setBusy] = useState(false);
  const [needsRead, setNeedsRead] = useState(false);
  // An add that has not gone through yet: the settings it was pressed with, the rows there were
  // before it, and what it saved.
  const attempt = useRef<{ settings: string; before: Set<string>; saved: Set<string> } | null>(null);
  // The rows the Control Plane answered it saved, whichever press saved them. Such a row is known
  // by id, so it is never taken for a later press's lost answer, whatever its label says.
  const savedIds = useRef(new Set<string>());
  // Bitbucket assembly (docs/log/80 §80.23). `bbRepos === null` means not fetched yet; an empty
  // array means fetched but no candidates (stopped, not connected, or an error), and that falls
  // back to free text.
  // Several intents can be selected at once; they are not exclusive. Wanting both "waiting on my
  // review" and "my own PRs" is normal, and adding them one at a time would make the user pick
  // the same target twice.
  const [bbIntents, setBbIntents] = useState<BbIntent[]>(["reviewing"]);
  const [bbTarget, setBbTarget] = useState("");
  const [bbRepos, setBbRepos] = useState<string[] | null>(null);
  const [bbRaw, setBbRaw] = useState(false);
  // GitLab and Gitea / Forgejo assembly. null = the connections are not read yet; a failed read is
  // no server, and that falls back to free text as Bitbucket's empty list does.
  const [forges, setForges] = useState<ReturnType<typeof forgeConns> | null>(null);
  const [forgeIntents, setForgeIntents] = useState<ForgeIntent[]>(["assigned", "reviewing"]);
  const [forgeHostPick, setForgeHostPick] = useState("");
  // With the server it was picked on: another one can have a repository of the same path.
  const [forgeRepoPick, setForgeRepoPick] = useState({ host: "", repo: "" });
  // Per host, so a late answer of one server never fills another's list.
  const [forgeRepos, setForgeRepos] = useState<Record<string, string[]>>({});
  const [forgeRaw, setForgeRaw] = useState(false);

  // Switching provider replaces the default only in an untouched query field, so a half-written
  // JQL is never discarded.
  const pickProvider = (next: string) => {
    setProvider(next);
    setQuery((cur) => (cur === "" || Object.values(DEFAULT_QUERY).includes(cur) ? DEFAULT_QUERY[next] || "" : cur));
  };

  // Fetch the candidate targets from the connection only when Bitbucket is selected, and once.
  useEffect(() => {
    if (provider !== "bitbucket" || bbRepos) return;
    let alive = true;
    bitbucketRepoList()
      .then((d) => alive && setBbRepos(bbRepoNames(d)))
      .catch(() => alive && setBbRepos([]));
    return () => {
      alive = false;
    };
  }, [provider, bbRepos]);

  const forge: ForgeQueryProvider | null = provider === "gitlab" || provider === "gitea" ? provider : null;
  useEffect(() => {
    if (!forge || forges) return;
    let alive = true;
    api("api/connections")
      .then((c) => alive && setForges(forgeConns(c)))
      .catch(() => alive && setForges([]));
    return () => {
      alive = false;
    };
  }, [forge, forges]);
  const forgeHosts = (forges ?? []).filter((f) => f.kind === forge && f.connected).map((f) => f.host);
  // Derived, not stored: the two providers share the picks, and one server is not a question.
  const forgeHost = forgeHosts.includes(forgeHostPick) ? forgeHostPick : forgeHosts.length === 1 ? forgeHosts[0] : "";
  const forgeNeedRepo = forgeIntents.some(forgeNeedsRepo);
  const forgeRepoNames = Object.hasOwn(forgeRepos, forgeHost) ? forgeRepos[forgeHost] : undefined;
  const forgeRepo = forgeRepoPick.host === forgeHost && forgeRepoNames?.includes(forgeRepoPick.repo) ? forgeRepoPick.repo : "";
  const askForgeRepos = !!forge && forgeNeedRepo && !!forgeHost && !forgeRepoNames;
  useEffect(() => {
    if (!askForgeRepos) return;
    let alive = true;
    const put = (names: string[]) => alive && setForgeRepos((cur) => ({ ...cur, [forgeHost]: names }));
    forgeRepoList(forgeHost)
      .then((d) => put(bbRepoNames(d)))
      .catch(() => put([]));
    return () => {
      alive = false;
    };
  }, [askForgeRepos, forgeHost]);
  const toggleForgeIntent = (it: ForgeIntent) =>
    setForgeIntents((cur) => (cur.includes(it) ? cur.filter((x) => x !== it) : [...cur, it]));

  // The target granularity is decided by whether any selected intent needs a repository. With
  // nothing selected, offer the repository side, which is the default granularity.
  const bbNeedRepo = bbIntents.length === 0 || bbIntents.some(bbNeedsRepo);
  const bbOptions = bbRepos ? (bbNeedRepo ? bbRepos : bbWorkspaces(bbRepos)) : [];
  // Do not ask when there is only one candidate; a single workspace is the common case.
  useEffect(() => {
    if (bbOptions.length === 1 && !bbTarget) setBbTarget(bbOptions[0]);
  }, [bbOptions.length, bbTarget]); // eslint-disable-line react-hooks/exhaustive-deps

  // Adding or removing an intent never discards the target. A repository folds up to its
  // workspace, but the reverse cannot be inferred, so adding a repository-scoped intent while
  // only a workspace is selected asks the user to choose again.
  const toggleIntent = (it: BbIntent) => {
    const next = bbIntents.includes(it) ? bbIntents.filter((x) => x !== it) : [...bbIntents, it];
    setBbIntents(next);
    const needRepo = next.length === 0 || next.some(bbNeedsRepo);
    setBbTarget((cur) => (!cur ? cur : needRepo ? (cur.includes("/") ? cur : "") : bbWorkspaceOf(cur)));
  };

  // Assembly from the list is available only for Bitbucket, with candidates, and not after the
  // user dropped to free text.
  const bbBuild = provider === "bitbucket" && !bbRaw && !!bbRepos && bbRepos.length > 0;
  // Not read yet counts as assembling: the free-text field would otherwise be taken away from
  // under the typing when the servers arrive.
  const forgeBuild = !!forge && !forgeRaw && (!forges || forgeHosts.length > 0);
  const effQueries = bbBuild
    ? bbQueries(bbIntents, bbTarget)
    : forge && forgeBuild
      ? forgeQueries(forge, forgeHost, forgeIntents, forgeRepo)
      : query.trim()
        ? [query.trim()]
        : [];

  // Only an assembly adds several at once; every other provider still adds one.
  // The label applies only when adding one: two rows with the same name are indistinguishable, so
  // for several the CP's default (the query string itself) is used.
  const add = async () => {
    if (busy || (!needsRead && !effQueries.length)) return;
    setBusy(true);
    try {
      if (needsRead) {
        // A new add must take its baseline from a render with the refreshed rows.
        if (await onChanged()) setNeedsRead(false);
        else toast(t("wi.load_failed"), { kind: "warn" });
        return;
      }
      const one = effQueries.length === 1;
      const labelSent = one ? label.trim() : "";
      const hintSent = forge ? "" : repoHint;
      // The press that repeats a half failed add sends only what is missing: not a query this add
      // has saved, nor one that turned up in the list since, whose answer was lost. One that was
      // there before is no part of it, and is added as always (it may be switched off).
      // Only a press with the same label and working copy is that repeat: a changed one is a new
      // add, and what the old one saved stays among the rows there were before it. Skipping it
      // would report success while the saved row kept the old label.
      const settingsKey = JSON.stringify([labelSent, hintSent]);
      if (attempt.current && attempt.current.settings !== settingsKey) attempt.current = null;
      const at = (attempt.current ??= { settings: settingsKey, before: new Set(queries.map((s) => s.id)), saved: new Set() });
      // A row that turned up since is this press's own only when it also carries its working copy
      // and, if it sent a label, that label: an earlier add of the same query with other settings
      // can land late. An empty label is filled in by the server, so it is not compared; the row of
      // an add whose answer arrived is known by id instead. If an answer was lost, the list must
      // be read successfully before a new add can take its baseline.
      const mine = (s: WorkItemQuery, q: string) =>
        !at.before.has(s.id) &&
        !savedIds.current.has(s.id) &&
        s.provider === provider &&
        s.query === q &&
        s.repoHint === hintSent.trim() &&
        (!labelSent || s.label === labelSent);
      const todo = effQueries.filter((q) => !at.saved.has(savedKey(provider, q)) && !queries.some((s) => mine(s, q)));
      let failed = "";
      let unknown = false;
      for (const q of todo) {
        const res = await workItemQueryCreate({ provider, label: labelSent, query: q, repoHint: hintSent, enabled: true }).catch(
          (): QuerySaveOutcome => ({ outcome: "unknown" }),
        );
        // Keep going after a failure. When one of three is rejected, "two added and one refused"
        // tells the user what to do next; "nothing added" does not.
        if (res.outcome === "saved") {
          savedIds.current.add(res.id);
          at.saved.add(savedKey(provider, q));
          continue;
        }
        failed = (res.error && errText(res.error)) || t("wi.query_save_failed");
        unknown ||= res.outcome === "unknown";
      }
      if (failed) {
        toast(failed, { kind: "warn" });
        // A failed read leaves the old payload in place and cannot resolve a lost answer.
        const read = onChanged();
        if (unknown) {
          setNeedsRead(true);
          if (await read) setNeedsRead(false);
        }
        return;
      }
      attempt.current = null;
      setLabel("");
      setQuery("");
      setRepoHint("");
      // bbTarget and the selected intents are kept: adding again for the same target is a common
      // flow, and clearing the selection would force the user to re-count the list to see whether
      // anything was added at all.
      onSaved();
      onChanged();
    } catch {
      toast(t("wi.query_save_failed"), { kind: "warn" });
    } finally {
      setBusy(false);
    }
  };

  const toggle = async (q: WorkItemQuery) => {
    try {
      await workItemQueryUpdate(q.id, { ...q, enabled: !q.enabled });
      onChanged();
    } catch {
      toast(t("wi.query_save_failed"), { kind: "warn" });
    }
  };

  const remove = async (q: WorkItemQuery) => {
    const ok = await askConfirm({
      title: t("wi.query_delete_title"),
      body: t("wi.query_delete_confirm", { label: q.label }),
      confirmLabel: t("common.delete"),
      danger: true,
    });
    if (!ok) return;
    try {
      const r = await workItemQueryDelete(q.id);
      if (!r.ok) {
        toast(t("common.delete_failed"), { kind: "warn" });
        return;
      }
      // Not saved any more, though the list may still show it until it is read again.
      attempt.current?.saved.delete(savedKey(q.provider, q.query));
      attempt.current?.before.add(q.id);
      onChanged();
    } catch {
      toast(t("common.delete_failed"), { kind: "warn" });
    }
  };

  return (
    <Modal title={tr("wi.queries")} onClose={onClose} className="wi-qmodal">
      {/* Content must sit in ui-modal-body. ui-modal itself has no padding (the heading carries
          its own), so a child placed directly in it sticks to the frame. */}
      <div className="ui-modal-body">
        <p className="wi-qhelp">{tr("wi.queries_help")}</p>
        {queries.length > 0 && (
          <ul className="wi-qlist">
            {queries.map((q) => (
              <li className={"wi-qrow" + (q.enabled ? "" : " wi-qrow--off")} key={q.id}>
                <div className="wi-qinfo">
                  <div className="wi-qlabel">
                    <span className="wi-qprov">{q.provider}</span>
                    {q.label}
                  </div>
                  <code className="wi-qquery">{q.query}</code>
                  {q.repoHint && <span className="wi-qhint">{tr("wi.repo_hint_is", { repo: q.repoHint })}</span>}
                  {q.lastError && <div className="wi-qerr">{q.lastError}</div>}
                </div>
                <IconButton icon={q.enabled ? "eye" : "eye-closed"} label={tr(q.enabled ? "wi.query_disable" : "wi.query_enable")} onClick={() => void toggle(q)} />
                <IconButton icon="trash" label={tr("common.delete")} onClick={() => void remove(q)} />
              </li>
            ))}
          </ul>
        )}
        {/* Branch name template (docs/log/80 P2). The preview is there because one worked example
            conveys better than prose what the template does — that {slug} is empty for a Japanese
            title, and that a Bug gets the fix/ prefix. */}
        <div className="wi-qbranch">
          <label>
            <span>{tr("wi.branch_template")}</span>
            <input {...NO_AUTOFILL}
              value={settings.workItemBranchTemplate}
              placeholder={preview ? RESOLVER_DEFAULT_TEMPLATE : DEFAULT_BRANCH_TEMPLATE}
              spellCheck={false}
              onChange={(e) => setSetting("workItemBranchTemplate", e.target.value)}
            />
          </label>
          <p className="wi-qhint">
            {preview
              ? tr("wi.branch_preview_rules", { branch: preview[0] ?? "", branch2: preview[1] ?? "" })
              : tr("wi.branch_preview", {
                  branch: branchForItem(PREVIEW_ITEMS[0], settings.workItemBranchTemplate),
                  branch2: branchForItem(PREVIEW_ITEMS[1], settings.workItemBranchTemplate),
                })}
          </p>
        </div>
        <div className="wi-qform">
          {/* A segmented control (the same ui-seg as the other modals), not a select. The sources
              are few, so there is nothing to collapse, and the native dropdown its
              options unreadably in the dark theme (the background stayed transparent). */}
          <div className="wi-qfield">
            <span>{tr("wi.query_provider")}</span>
            <div className="ui-seg" role="group" aria-label={tr("wi.query_provider")}>
              {PROVIDERS.map((p) => (
                <button
                  key={p}
                  type="button"
                  className={"seg-btn" + (provider === p ? " seg-btn--active" : "")}
                  aria-pressed={provider === p}
                  onClick={() => pickProvider(p)}
                >
                  {PROVIDER_NAMES[p]}
                </button>
              ))}
            </div>
          </div>
          <label>
            <span>{tr("wi.query_label")}</span>
            <input {...NO_AUTOFILL}
              value={label}
              onChange={(e) => setLabel(e.target.value)}
              placeholder={tr("wi.query_label_ph")}
              disabled={effQueries.length > 1}
            />
          </label>
          {effQueries.length > 1 && <p className="wi-qhint">{tr("wi.bb_label_auto")}</p>}
          {/* Bitbucket and the self-hosted forges are assembled instead of being typed into a query
              field (docs/log/80 §80.23). Both the leading `<workspace>/<repo>` and
              `reviewers.uuid="@me"` are af's own inventions, not a dialect users write; the
              default `workspace/repo` was saved unreplaced and 404'd in practice (§80.23).
              GitHub search syntax and JQL are real dialects, so those keep a pass-through
              field. */}
          {bbBuild ? (
            <>
              {/* Checkboxes, not a pick-one segmented control: the three are not exclusive, and
                  wanting both "waiting on my review" and "my own PRs" is normal. */}
              <div className="wi-qfield">
                <span>{tr("wi.bb_intent")}</span>
                <div className="wi-qchecks" role="group" aria-label={tr("wi.bb_intent")}>
                  {BB_INTENTS.map((it) => (
                    <label key={it} className="ssm-check wi-qcheck">
                      <input type="checkbox" checked={bbIntents.includes(it)} onChange={() => toggleIntent(it)} />
                      <span className="wi-qcheck-name">{tr(BB_LABEL[it])}</span>
                      <span className="wi-qcheck-desc">{tr(BB_DESC[it])}</span>
                    </label>
                  ))}
                </div>
              </div>
              {/* This is a Bitbucket limitation, not af's. Said in one line, and only once the
                  intent is selected, so nobody reads it as having written the query wrong. */}
              {bbIntents.includes("authored") && <p className="wi-qhint">{tr("wi.bb_authored_note")}</p>}
              <label>
                <span>{tr(bbNeedRepo ? "wi.bb_target_repo" : "wi.bb_target_ws")}</span>
                <select value={bbTarget} onChange={(e) => setBbTarget(e.target.value)}>
                  <option value="">{tr("wi.bb_target_none")}</option>
                  {bbOptions.map((o) => (
                    <option key={o} value={o}>
                      {o}
                    </option>
                  ))}
                </select>
              </label>
              {/* What gets saved is one query string per row. It is shown so that a row error
                  read later can be matched against this exact string. */}
              {effQueries.length > 0 && (
                <div className="wi-qfield">
                  <span>{tr("wi.bb_preview")}</span>
                  {effQueries.map((q) => (
                    <code className="wi-qquery" key={q}>
                      {q}
                    </code>
                  ))}
                </div>
              )}
              <button type="button" className="linklike wi-qmode" onClick={() => setBbRaw(true)}>
                {tr("wi.bb_write_own")}
              </button>
            </>
          ) : forge && forgeBuild ? (
            <>
              {!forges && <p className="wi-qhint">{tr("wi.forge_loading")}</p>}
              {forgeHosts.length > 1 && (
                <label>
                  <span>{tr("wi.forge_server")}</span>
                  <select value={forgeHost} onChange={(e) => setForgeHostPick(e.target.value)}>
                    <option value="">{tr("wi.bb_target_none")}</option>
                    {forgeHosts.map((h) => (
                      <option key={h} value={h}>
                        {h}
                      </option>
                    ))}
                  </select>
                </label>
              )}
              <div className="wi-qfield">
                <span>{tr("wi.bb_intent")}</span>
                <div className="wi-qchecks" role="group" aria-label={tr("wi.bb_intent")}>
                  {FORGE_INTENTS.map((it) => (
                    <label key={it} className="ssm-check wi-qcheck">
                      <input type="checkbox" checked={forgeIntents.includes(it)} onChange={() => toggleForgeIntent(it)} />
                      <span className="wi-qcheck-name">{tr(FORGE_LABEL[forge][it])}</span>
                      <span className="wi-qcheck-desc">{tr(FORGE_DESC[forge][it])}</span>
                    </label>
                  ))}
                </div>
              </div>
              {forgeNeedRepo && (
                <label>
                  <span>{tr("wi.bb_target_repo")}</span>
                  <select value={forgeRepo} onChange={(e) => setForgeRepoPick({ host: forgeHost, repo: e.target.value })} disabled={!forgeRepoNames?.length}>
                    <option value="">{tr("wi.bb_target_none")}</option>
                    {(forgeRepoNames ?? []).map((r) => (
                      <option key={r} value={r}>
                        {r}
                      </option>
                    ))}
                  </select>
                </label>
              )}
              {forgeNeedRepo && forgeRepoNames?.length === 0 && (
                <p className="wi-qhint">{tr("wi.forge_repos_failed", { host: forgeHost })}</p>
              )}
              {effQueries.length > 0 && (
                <div className="wi-qfield">
                  <span>{tr("wi.bb_preview")}</span>
                  {effQueries.map((q) => (
                    <code className="wi-qquery" key={q}>
                      {q}
                    </code>
                  ))}
                </div>
              )}
              <button
                type="button"
                className="linklike wi-qmode"
                onClick={() => {
                  // The assembled query is the best starting point for one written by hand.
                  if (effQueries.length) setQuery(effQueries[0]);
                  setForgeRaw(true);
                }}
              >
                {tr("wi.bb_write_own")}
              </button>
            </>
          ) : (
            <>
              <label>
                <span>{tr("wi.query_expr")}</span>
                <input {...NO_AUTOFILL} value={query} onChange={(e) => setQuery(e.target.value)} placeholder={DEFAULT_QUERY[provider]} spellCheck={false} />
              </label>
              {/* GitHub's note is about one trap only: `assignee:` lists no pull request, because
                  GitHub does not assign a PR to its author. Left unsaid, it is learned from a rail
                  that quietly has no PRs in it — which is not read as a query that missed them. */}
              {provider === "github" && <p className="wi-qhint">{tr("wi.query_gh_hint")}</p>}
              {/* Only Bitbucket needs this note. GitHub and Jira can express where to look
                  outside the query, but the Bitbucket API has no cross-repository search, so the
                  target goes at the front (docs/log/80 §80.19.1). Without saying so, the user
                  learns it from a 404. */}
              {provider === "bitbucket" && <p className="wi-qhint">{tr("wi.query_bb_hint")}</p>}
              {/* Never stay silent about a failed candidate fetch (workspace stopped, not
                  connected). Unanswered, the free-text field looks like the intended design
                  rather than a fallback. */}
              {provider === "bitbucket" && bbRepos?.length === 0 && <p className="wi-qhint">{tr("wi.bb_list_failed")}</p>}
              {forge && <p className="wi-qhint">{tr(forge === "gitlab" ? "wi.query_gitlab_hint" : "wi.query_gitea_hint")}</p>}
              {forge && forges && forgeHosts.length === 0 && (
                <p className="wi-qhint">{tr("wi.forge_none", { name: PROVIDER_NAMES[forge] })}</p>
              )}
              {forgeRaw && forgeHosts.length > 0 && (
                <button type="button" className="linklike wi-qmode" onClick={() => setForgeRaw(false)}>
                  {tr("wi.bb_pick_list")}
                </button>
              )}
              {provider === "bitbucket" && bbRaw && !!bbRepos?.length && (
                <button type="button" className="linklike wi-qmode" onClick={() => setBbRaw(false)}>
                  {tr("wi.bb_pick_list")}
                </button>
              )}
            </>
          )}
          {/* A GitLab or Gitea / Forgejo item starts only in a working copy of its own repository, which
              is matched by server and path, so it has no use for a default. */}
          {!isForgeProvider(provider) && (
            <label>
              {/* A Jira issue is not tied to a repository, so this is the only hint for where to
                  launch — it is the project-to-working-copy mapping. */}
              <span>{provider === "jira" ? tr("wi.query_repo_hint_jira") : tr("wi.query_repo_hint")}</span>
              <select value={repoHint} onChange={(e) => setRepoHint(e.target.value)}>
                <option value="">{tr("wi.query_repo_any")}</option>
                {repos
                  .filter((r) => !r.worktree)
                  .map((r) => (
                    <option key={r.name} value={r.name}>
                      {r.name}
                    </option>
                  ))}
              </select>
            </label>
          )}
          <Button onClick={() => void add()} disabled={busy || (!needsRead && !effQueries.length)}>
            {tr(needsRead ? "wi.query_reload" : "wi.add_query")}
          </Button>
        </div>
      </div>
    </Modal>
  );
}
