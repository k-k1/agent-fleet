// StartModal — the Start hub: the WS bar's single entry point for starting anything. An
// accordion with exactly one section open (ADR 0142 decision 5): start in a new space (launched
// from here), in a repository (→ the per-repo start-work dialog), or Other (home agent, shell,
// SSM, clone, new folder). One draft is shown in every section. Entry points that already know
// the place (the repo row's launch) skip this hub.
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { usedUpKinds } from "../../agents/launchAccess.ts";
import { useEffectiveDefaults } from "../../core/store/uiState.ts";
import type { TeamCloneTarget } from "./tenantLaunchDefaults.ts";
import { teamCloneHost, teamCloneTargets, teamFirst } from "./tenantLaunchDefaults.ts";
import { useEffect, useRef, useState } from "react";
import type { ReactNode } from "react";
import { api } from "../../core/api/client.ts";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useKindCatalogVersion } from "../../agents/kindCatalog.ts";
import { autoAddToActiveWorkingSet } from "../../lib/workingSetsStore.ts";
import { groupedRepos } from "../../lib/project.ts";
import { useReposStore } from "./store.ts";
import type { Repo } from "./store.ts";
import { CloneForm } from "./CloneForm.tsx";
import type { CloneSource } from "./CloneForm.tsx";
import { NewFolderForm, newFolderNameOk } from "./NewFolderForm.tsx";
import { cloneRepo, initRepo } from "./clone.ts";
import type { ConnectionsStatus } from "../../types/session.ts";
import { useStartWork } from "./useStartWork.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { holdScope, useScopeSwitches } from "../../core/store/tenant.ts";
import { openSessionTerminal } from "../sessions/open.ts";
import { SsmStage } from "./SsmStage.tsx";
import type { SsmProfile } from "./SsmStage.tsx";
import { SsmLoginModal } from "../sessions/SsmLoginModal.tsx";
import { deriveRepoName } from "./reponame.ts";
import { useFoldValue } from "../../lib/useFold.ts";
import { HubComposer } from "./HubComposer.tsx";
import { SpaceLaunchForm } from "./LaunchModal.tsx";
import { useSpaceSupport } from "../spaces/useSpaceSupport.ts";
import { SpaceSupportHint } from "../spaces/SpaceSupportHint.tsx";
import type { LaunchAccess, LaunchOpts, LaunchResult } from "./LaunchModal.tsx";
import type { SharedDraft } from "./hubDraft.ts";

interface StartModalProps {
  /** Connection-gated coding-agent kinds (claude / codex / agy / opencode). */
  kinds: string[];
  /** The credential policy as the member sees it, for the space launch (as LaunchModal's). */
  access: LaunchAccess;
  claudeExpired?: boolean;
  settling?: boolean;
  /** The hub's one draft, shown in every section. */
  draft: SharedDraft;
  /** Starts a session in a new space from the space section. */
  onLaunchSpace: (o: LaunchOpts) => Promise<LaunchResult>;
  onClose: () => void;
  /** A working copy was picked (existing or freshly cloned) — the host closes
   * this hub and opens the per-repo start-work dialog on it. */
  onPickRepo: (r: Repo, fromRepoSection: boolean) => void;
  /** A pick is waiting on a memo restore: nothing else may start meanwhile. */
  pickPending?: boolean;
  /** "Launch an agent at home" was picked — the host opens the start-work dialog in its
   * repo-less (home) form on top of this hub. */
  onPickHome: () => void;
  /** Opens the projects, stacked on the hub. */
  onPickProjects: () => void;
  /** A launch targeted at an existing space opens on its locked space form. For a continuation,
   *  this keeps the seed's text, lineage and completion callback with the space it was written for. */
  seedSpace?: string;
  seedKind?: string;
  seedTitle?: string;
  /** Where this opening starts (the sessions store's startStage). */
  startStage?: "ssm" | "space" | null;
  /** Which opening this is. A new one can arrive while the hub is open. */
  opening?: number;
  /** Whether the opening these props were rendered for is still the one on screen. Work that
   *  answers late asks the one it started with. */
  isCurrent?: () => boolean;
}

type Stage = "place" | "clone" | "newdir" | "ssm";

type Section = "space" | "repo" | "other";
/** The open section, per user and tenant like the rail's folds; space the very first time. */
const SECTION_KEY = "af-start-section";

function HubSection({ open, icon, label, disabled, onOpen, children }: { open: boolean; icon: string; label: string; disabled: boolean; onOpen: () => void; children: ReactNode }) {
  return (
    <section className={"start-sec" + (open ? " start-sec--open" : "")}>
      <button type="button" className="start-sec-head" aria-expanded={open} disabled={disabled && !open} onClick={onOpen}>
        <Icon name={open ? "chevron-down" : "chevron-right"} className="start-sec-chev" />
        <Icon name={icon} className="start-row-ic" />
        <span className="start-sec-label">{label}</span>
      </button>
      {open && <div className="start-sec-body">{children}</div>}
    </section>
  );
}

export function StartModal(props: StartModalProps) {
  const { onClose } = props;
  const tr = useT();
  const refreshSessions = useSessionsStore((s) => s.refresh);
  // A tenant or account switch starts the hub's contents over: what they were doing belongs to the
  // previous scope. The Modal around them stays mounted, or it would come back on top of a dialog
  // stacked on the hub, on screen and for Escape and back alike.
  const run = useScopeSwitches((s) => s.n);
  const inScope = () => useScopeSwitches.getState().n === run;
  // Held here because the Modal's close lock needs it. It belongs to the scope that set it: work
  // still out from the previous one neither locks nor unlocks the new one's hub.
  const [busyOf, setBusyOf] = useState({ run, on: false });
  const busy = busyOf.on && busyOf.run === run;
  const setBusy = (on: boolean) => {
    if (inScope()) setBusyOf({ run, on });
  };
  // After creating a kind=ssm session: the created name while the SSO handshake runs, and the
  // onClose of the opening it was created in, which does nothing once a newer one has the hub.
  // Shown only in the scope it was created in: in another one it would poll, and delete on
  // cancel, a session name that means something else there.
  const [ssmLogin, setSsmLogin] = useState<{ run: number; name: string; close: () => void } | null>(null);
  const onSsmStarted = (name: string) => {
    if (inScope()) setSsmLogin({ run, name, close: onClose });
  };
  const login = ssmLogin?.run === run ? ssmLogin : null;
  // The login goes either way: a newer opening that kept the hub is in front again. Only this one:
  // a cancel answers after its session's delete, when a login of the next scope can be showing.
  const endLogin = () => {
    setSsmLogin((cur) => (cur === login ? null : cur));
    login?.close();
  };

  return (
    <>
      <Modal
        title={
          <>
            <Icon name="rocket" /> {tr("start.begin")}
          </>
        }
        onClose={onClose}
        lockClose={busy}
      >
        {/* Also started over when a seeded space is dropped: the form reads it only on mount. */}
        <StartContents key={`${run}:${props.seedSpace ?? ""}`} {...props} busy={busy} setBusy={setBusy} inScope={inScope} onSsmStarted={onSsmStarted} />
      </Modal>
      {/* The SSO handshake, stacked on the hub rather than swapped in: a hub mounted again when the
          login goes would come up over a dialog opened on top of the login meanwhile. */}
      {login && (
        <SsmLoginModal
          name={login.name}
          onReady={(n) => {
            void refreshSessions();
            openSessionTerminal(n);
            endLogin();
          }}
          onCancel={endLogin}
        />
      )}
    </>
  );
}

interface StartContentsProps extends StartModalProps {
  busy: boolean;
  setBusy: (on: boolean) => void;
  /** Whether the scope these contents were mounted for is still the active one. */
  inScope: () => boolean;
  onSsmStarted: (name: string) => void;
}

function StartContents({ busy, setBusy, inScope, onSsmStarted, kinds, access, claudeExpired, settling, draft, onLaunchSpace, onClose, onPickRepo, onPickHome, onPickProjects, pickPending = false, seedSpace = "", seedKind, seedTitle = "", startStage = null, opening = 0, isCurrent = () => true }: StartContentsProps) {
  useKindCatalogVersion(); // effort / start-mode rows and the driver sent depend on the catalog's facts
  const toast = useToast();
  const tr = useT();
  const repos = useReposStore((s) => s.repos);
  const startWork = useStartWork();

  // The Terminal view opens the hub on the SSM host picker; every other way in starts at the places.
  const [stage, setStage] = useState<Stage>(startStage === "ssm" ? "ssm" : "place");

  // --- place: the accordion (space / repository / other) ---
  const [storedSection, setSection] = useFoldValue(SECTION_KEY);
  // A space seeded by the launch (a handoff from a space session), or the Spaces section's ＋, opens
  // the space section whatever the remembered one is, until the member opens another; that choice is
  // not written over theirs.
  const [pinSpace, setPinSpace] = useState(!!seedSpace || startStage === "space");
  const section: Section = pinSpace ? "space" : storedSection === "repo" || storedSection === "other" ? storedSection : "space";
  // An opening that arrives while the hub is open moves it to the place it names, and the one after
  // it (or a tenant switch) back to the usual one. Two ordinary openings in a row leave it alone.
  const [at, setAt] = useState({ opening, startStage });
  if (at.opening !== opening || at.startStage !== startStage) {
    setAt({ opening, startStage });
    if (at.startStage || startStage) {
      setStage(startStage === "ssm" ? "ssm" : "place");
      setPinSpace(!!seedSpace || startStage === "space");
    }
  }
  const openSection = (k: Section) => {
    setPinSpace(false);
    setSection(k);
  };
  const [repoQuery, setRepoQuery] = useState("");
  const [ssmProfiles, setSsmProfiles] = useState<SsmProfile[] | null>(null);
  const { support: spaceSupport, recheck: recheckSpaces } = useSpaceSupport();
  // The composer's send key launches the space form below it.
  const spaceSubmit = useRef<(() => void) | null>(null);
  useEffect(() => {
    let alive = true;
    api("api/ssm/profiles")
      .then((rows) => alive && setSsmProfiles(Array.isArray(rows) ? rows : []))
      .catch(() => alive && setSsmProfiles([]));
    return () => {
      alive = false;
    };
  }, []);
  // Base clones only — worktrees are task copies, launched from their tree rows.
  const bases = groupedRepos(repos).map((g) => g[0]);
  // Team repositories first (ADR 0114 P3): the CP's last-known answer, so they lead even while the
  // workspace is stopped and the list is the cached one.
  const eff = useEffectiveDefaults();
  const { rows: orderedBases, team: teamBases } = teamFirst(bases, eff?.repos);
  const visibleBases = orderedBases.filter((r) => {
    const q = repoQuery.trim().toLocaleLowerCase();
    return !q || r.name.toLocaleLowerCase().includes(q) || (r.branch || "").toLocaleLowerCase().includes(q);
  });
  // Team repositories not cloned yet, as shortcuts into the same clone flow. The host comes from
  // the member's connected Git provider, so they wait for a fresh api/connections answer.
  // Only a fresh answer counts: a cached one may predate a connect / disconnect, and the host
  // decides what gets cloned.
  const [conns, setConns] = useState<ConnectionsStatus | null>(null);
  const reposLoaded = useReposStore((s) => s.loadState) === "ok";
  useEffect(() => {
    if (!eff?.repos?.length) return;
    let alive = true;
    api("api/connections")
      .then((d) => alive && setConns(d && !d.error ? (d as ConnectionsStatus) : null))
      .catch(() => alive && setConns(null));
    return () => {
      alive = false;
    };
  }, [eff?.repos]);
  const teamClones = (reposLoaded ? teamCloneTargets(bases, eff?.repos, conns) : []).filter((c) => {
    const q = repoQuery.trim().toLocaleLowerCase();
    return !q || c.path.toLocaleLowerCase().includes(q);
  });

  const baseRow = (r: Repo) => (
    <button key={r.name} type="button" className="start-row" disabled={pickPending} onClick={() => onPickRepo(r, true)}>
      <Icon name="repo" className="start-row-ic" />
      <span className="start-row-body">
        <span className="start-row-title">{r.name}</span>
        <span className="start-row-desc">
          {teamBases.has(r) ? tr("start.team_repo") + " · " : ""}
          {r.branch || ""}
          {r.dirty ? tr("start.dirty_suffix") : ""}
        </span>
      </span>
      <Icon name="chevron-right" className="start-row-chev" />
    </button>
  );

  const startShell = async () => {
    if (busy) return;
    setBusy(true);
    const r = await startWork({ dir: "", repo: "" }, { kind: "shell", driver: "", model: "", effort: "", startMode: "normal", prompt: "", title: "", images: [], worktree: false, subdir: "", base: "", newBranch: "" });
    setBusy(false);
    if (r.ok) onClose();
  };

  // --- clone: shared CloneForm; forking/folder naming stays in the worktree stage ---
  const [src, setSrc] = useState<CloneSource>({ cloneUrl: "", branch: "" });
  const derived = src.cloneUrl ? deriveRepoName(src.cloneUrl) : "";
  const already = derived ? repos.find((r) => r.name === derived) : undefined;
  // fromRepoSection: a team repository's shortcut in the repository section, which takes the draft
  // like any repository row there; the clone stage is Other's and does not.
  const doClone = async (url = src.cloneUrl, branch = src.branch, fromRepoSection = false) => {
    if (!url || busy) return;
    setBusy(true);
    const res = await cloneRepo({ remote_url: url, branch, name: "" }, toast);
    setBusy(false);
    // Stay here: the toast said why. An incomplete clone is not opened for a launch either;
    // the copy is now listed, so starting on it is the user's own pick.
    // An opening that arrived meanwhile keeps its place: no dialog opens over it.
    if (!res.ok || res.incomplete || !isCurrent()) return;
    const repo = useReposStore.getState().repos.find((r) => r.name === res.name);
    if (repo) {
      setStage("place"); // the hub stays mounted below the launch stage — leave it reset
      onPickRepo(repo, fromRepoSection);
    } else onClose(); // clone landed but the fresh list hasn't caught up — the tree has it
  };

  // Re-reads the connections right before cloning: the host was inferred from them, so a
  // provider connected since the list was drawn must stop the clone instead of redirecting it.
  // `busy` is state and still reads false in a second click's closure, so the lock is a ref taken
  // before the first await; without it two clicks start two clone jobs for one repository.
  const teamCloneLock = useRef(false);
  const cloneTeam = async (c: TeamCloneTarget) => {
    if (busy || pickPending || teamCloneLock.current) return;
    teamCloneLock.current = true;
    setBusy(true);
    try {
      const d = await api("api/connections").catch(() => null);
      // The clone would be sent to the scope switched to.
      if (!inScope()) return;
      if (!d || d.error || teamCloneHost(d as ConnectionsStatus) !== c.host) {
        setConns(d && !d.error ? (d as ConnectionsStatus) : null);
        toast(tr("start.team_clone_host_changed"), { kind: "error" });
        return;
      }
      await doClone(c.cloneUrl, "", true);
    } finally {
      setBusy(false);
      teamCloneLock.current = false;
    }
  };

  // --- newdir: start with no import source (create ~/repos/<name> and `git init`) ---
  // Feeds the same junction as a clone: the working copy just created is handed straight to
  // the start-work dialog.
  const [newName, setNewName] = useState("");
  const takenNames = new Set(repos.map((r) => r.name));
  const doInit = async () => {
    if (busy || !newFolderNameOk(newName, takenNames)) return;
    setBusy(true);
    const held = holdScope();
    const res = await initRepo(newName.trim(), toast);
    setBusy(false);
    if (!res.ok) return; // stay here; the toast said why
    // With a working set selected, put the new working copy into it (docs/log/52 §1). The set
    // selected after a tenant or account switch is not the one the folder was made under.
    if (held()) autoAddToActiveWorkingSet("repos", res.name);
    if (!isCurrent()) return; // as in doClone
    const repo = useReposStore.getState().repos.find((r) => r.name === res.name);
    if (repo) {
      setStage("place"); // the hub stays mounted below — leave it reset
      onPickRepo(repo, false);
    } else onClose(); // created, but the list hasn't caught up — the tree has it
  };

  return (
    <>
      {stage === "place" && (
        <div className="ui-modal-body start-hub">
          <HubSection open={section === "space"} disabled={pickPending} icon="folder-library" label={tr("start.sec_space")} onOpen={() => openSection("space")}>
            <HubComposer draft={draft} busy={busy} onSubmit={() => spaceSubmit.current?.()} />
            <SpaceSupportHint support={spaceSupport} onRecheck={recheckSpaces} />
            <SpaceLaunchForm
              // Asked for the space section, the form starts over on a new space: an existing one
              // picked in an earlier opening of a hub still open is not this opening's.
              key={startStage === "space" ? `space:${opening}` : "usual"}
              kinds={kinds}
              access={access}
              claudeExpired={claudeExpired}
              settling={settling}
              shared={draft}
              busy={busy}
              setBusy={setBusy}
              launchBlocked={spaceSupport !== "yes" || pickPending}
              submitRef={spaceSubmit}
              initialSpaceFolder={seedSpace || undefined}
              initialKind={seedKind}
              spaceLocked={!!seedSpace}
              initialTitle={(seedSpace && seedTitle) || undefined}
              onClose={onClose}
              onLaunch={onLaunchSpace}
            />
          </HubSection>
          <HubSection open={section === "repo"} disabled={pickPending || !!seedSpace} icon="repo" label={tr("start.sec_repo")} onOpen={() => openSection("repo")}>
            <HubComposer draft={draft} busy={busy} note={tr("start.draft_note_repo")} />
            <div className="ui-field start-repos">
              <label className="ui-field-label" htmlFor="start-repo-search">{tr("start.repo_launch_label")}</label>
              <input {...NO_AUTOFILL}
                id="start-repo-search"
                type="search"
                value={repoQuery}
                onChange={(e) => setRepoQuery(e.target.value)}
                placeholder={tr("start.repo_search_ph")}
              />
              <div className="start-list start-repo-list">
                {visibleBases.filter((r) => teamBases.has(r)).map(baseRow)}
                {teamClones.map((c) => (
                  <button key={c.path} type="button" className="start-row" disabled={busy || pickPending} onClick={() => void cloneTeam(c)}>
                    <Icon name="add" className="start-row-ic" />
                    <span className="start-row-body">
                      <span className="start-row-title">{c.path}</span>
                      <span className="start-row-desc">{tr("start.team_repo")} · {tr("start.team_clone_desc", { host: c.host })}</span>
                    </span>
                  </button>
                ))}
                {visibleBases.filter((r) => !teamBases.has(r)).map(baseRow)}
                {visibleBases.length === 0 && teamClones.length === 0 && <span className="start-empty">{tr("start.no_repos")}</span>}
              </div>
            </div>
          </HubSection>
          <HubSection open={section === "other"} disabled={pickPending || !!seedSpace} icon="ellipsis" label={tr("start.sec_other")} onOpen={() => openSection("other")}>
            <HubComposer draft={draft} busy={busy} note={tr("start.draft_note_other")} />
            <div className="start-list">
              <button type="button" className="start-row" onClick={onPickProjects}>
                <Icon name="project" className="start-row-ic" />
                <span className="start-row-body">
                  <span className="start-row-title">{tr("pjx.open")}</span>
                  <span className="start-row-desc">{tr("pjx.open_desc")}</span>
                </span>
                <Icon name="chevron-right" className="start-row-chev" />
              </button>
              {/* Also with a used-up route and nothing else: the dialog is where that is said. */}
              {(kinds.length > 0 || usedUpKinds(access.kinds).length > 0) && (
                <button type="button" className="start-row" onClick={onPickHome}>
                  <Icon name="home" className="start-row-ic" />
                  <span className="start-row-body">
                    <span className="start-row-title">{tr("start.home_title")}</span>
                    <span className="start-row-desc">{tr("start.home_desc")}</span>
                  </span>
                  <Icon name="chevron-right" className="start-row-chev" />
                </button>
              )}
              <button type="button" className="start-row" disabled={busy} onClick={() => void startShell()}>
                <Icon name="terminal" className="start-row-ic" />
                <span className="start-row-body">
                  <span className="start-row-title">shell</span>
                  <span className="start-row-desc">{tr("start.shell_desc")}</span>
                </span>
              </button>
              {ssmProfiles != null && ssmProfiles.length > 0 && (
                <button type="button" className="start-row" onClick={() => setStage("ssm")}>
                  <Icon name="vm" className="start-row-ic" />
                  <span className="start-row-body">
                    <span className="start-row-title">{tr("start.ssm_title")}</span>
                    <span className="start-row-desc">{tr("start.ssm_desc")}</span>
                  </span>
                  <Icon name="chevron-right" className="start-row-chev" />
                </button>
              )}
              <button type="button" className="start-row action" onClick={() => setStage("clone")}>
                <Icon name="add" className="start-row-ic" />
                <span className="start-row-body">
                  <span className="start-row-title">{tr("start.clone_title")}</span>
                </span>
              </button>
              {/* Starting with no import source: unlike a home launch this HAS a place, so from
                  here on it is the unit for a left-pane row, worktrees, diffs and sharing. */}
              <button type="button" className="start-row action" onClick={() => setStage("newdir")}>
                <Icon name="new-folder" className="start-row-ic" />
                <span className="start-row-body">
                  <span className="start-row-title">{tr("start.newdir_title")}</span>
                  <span className="start-row-desc">{tr("start.newdir_desc")}</span>
                </span>
              </button>
            </div>
          </HubSection>
        </div>
      )}

      {stage === "clone" && (
        <>
          <div className="ui-modal-body">
            <CloneForm onChange={setSrc} />
            {already && (
              <div className="ui-field">
                <span className="ui-field-hint">
                  {tr("start.already_cloned", { name: already.name })}
                </span>
                <Button
                  small
                  icon="repo"
                  onClick={() => {
                    setStage("place");
                    onPickRepo(already, false);
                  }}
                >
                  {tr("start.begin_from_existing", { name: already.name })}
                </Button>
              </div>
            )}
            <span className="ui-field-hint">
              {tr("start.new_branch_note")}
            </span>
          </div>
          <footer className="ui-modal-foot">
            <Button variant="ghost" className="launch-back" icon="arrow-left" onClick={() => setStage("place")} disabled={busy}>
              {tr("launch.back_to_hub")}
            </Button>
            <Button variant="ghost" onClick={onClose} disabled={busy}>
              {tr("common.cancel")}
            </Button>
            <Button variant="primary" onClick={() => void doClone()} disabled={!src.cloneUrl || !!already || busy}>
              {busy ? tr("start.cloning") : tr("start.clone_continue")}
            </Button>
          </footer>
        </>
      )}

      {stage === "newdir" && (
        <>
          <div className="ui-modal-body">
            <NewFolderForm value={newName} onChange={setNewName} taken={takenNames} onSubmit={() => void doInit()} autoFocus />
          </div>
          <footer className="ui-modal-foot">
            <Button variant="ghost" className="launch-back" icon="arrow-left" onClick={() => setStage("place")} disabled={busy}>
              {tr("launch.back_to_hub")}
            </Button>
            <Button variant="ghost" onClick={onClose} disabled={busy}>
              {tr("common.cancel")}
            </Button>
            <Button variant="primary" onClick={() => void doInit()} disabled={busy || !newFolderNameOk(newName, takenNames)}>
              {busy ? tr("start.creating_folder") : tr("start.create_and_continue")}
            </Button>
          </footer>
        </>
      )}

      {stage === "ssm" && (
        <SsmStage busy={busy} setBusy={setBusy} ssmProfiles={ssmProfiles} onStarted={(name) => {
          if (isCurrent()) setStage("place"); // the hub stays mounted below the login — leave it reset
          onSsmStarted(name);
        }} layout="modal" onBack={() => setStage("place")} onClose={onClose} />
      )}
    </>
  );
}
