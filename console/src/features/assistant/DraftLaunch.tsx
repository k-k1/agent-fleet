// Starting from a suggestion of a source (ADR 0159 decision 7): the ordinary launch dialog, with the
// drafted first prompt in its box and the part of the record the model was given beside it. Nothing
// starts but by the member's press there.
//
// A dialog of its own rather than the Start hub seeded with the draft: the hub's seed is shared, and
// another launch could then send this text without the draft's name the Agent checks it by.
import { useEffect, useState } from "react";
import type { ReactNode } from "react";
import { agentOf } from "../../agents/registry.ts";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useT } from "../../lib/i18n/index.ts";
import { errText } from "../../core/api/client.ts";
import type { ApiError } from "../../core/api/client.ts";
import { getFoldScopeRev } from "../../lib/foldStore.ts";
import { useAttachDraft } from "../../lib/attachDraft.ts";
import { LaunchModal } from "../repos/LaunchModal.tsx";
import type { LaunchOpts, LaunchResult } from "../repos/LaunchModal.tsx";
import { openSessionByName } from "../sessions/open.ts";
import { holdUnsent, unsentOwner } from "./unsent.ts";
import type { SharedDraft } from "../repos/hubDraft.ts";
import { useReposStore } from "../repos/store.ts";
import type { Repo } from "../repos/store.ts";
import { useRepoRailContext } from "../repos/useRepoRail.ts";
import { useStartWork } from "../repos/useStartWork.ts";
import { ProjectLaunch } from "../projects/ProjectLaunch.tsx";
import { useProjects, useProjectsStore } from "../projects/store.ts";
import { useSharing } from "../projects/useSharing.ts";
import { isPaused } from "../projects/api.ts";
import type { Project } from "../projects/api.ts";
import { assistantDraft } from "./api.ts";
import type { Draft, DraftRef } from "./api.ts";
import { Quote, SourceLink } from "./Found.tsx";

// The draft may not be started from any more. The second: the summary that held it has left the record.
const GONE = ["assistant_draft_lapsed", "assistant_message_not_found"];

type Place = { at: "repo"; repo: Repo } | { at: "home" } | { at: "space" } | { at: "project"; project: Project; repo: Repo };

export function DraftLaunch({ target, rev, onClose, onStarted }: { target: DraftRef; rev: number; onClose(): void; onStarted(): void }) {
  const tr = useT();
  const [draft, setDraft] = useState<Draft | null>(null);
  const [failed, setFailed] = useState<ApiError | "no_answer" | null>(null);
  const [lapsed, setLapsed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [prompt, setPrompt] = useState("");
  // No key: the files stay for this one dialog, like the text.
  const attach = useAttachDraft(null);
  const [place, setPlace] = useState<Place | null>(null);
  // The session that was started without its prompt.
  const [unsent, setUnsent] = useState("");

  useEffect(() => {
    const ctl = new AbortController();
    setFailed(null);
    void assistantDraft(target, ctl.signal)
      .catch(() => null)
      .then((r) => {
        if (ctl.signal.aborted) return;
        if (r && "prompt" in r) {
          setDraft(r);
          setPrompt(r.prompt);
        } else if (r && "error" in r && GONE.includes(r.error.code ?? "")) setLapsed(true);
        else setFailed(r && "error" in r ? r.error : "no_answer");
      });
    return () => ctl.abort();
  }, [target, attempt]);

  const text: SharedDraft = { prompt, setPrompt, attach, loading: false, missing: 0, clearAfterLaunch: () => {} };

  if (!draft) {
    return (
      <Modal title={tr("asst.main.found.dialog")} onClose={onClose}>
        <div className="ui-modal-body">
          {lapsed ? (
            <p role="alert">{tr("asst.main.found.lapsed_open")}</p>
          ) : failed ? (
            <p role="alert">{failed === "no_answer" ? tr("asst.main.found.no_draft") : errText(failed)}</p>
          ) : (
            <p role="status">{tr("common.loading")}</p>
          )}
        </div>
        {failed && (
          <footer className="ui-modal-foot">
            <Button icon="refresh" onClick={() => setAttempt((n) => n + 1)}>
              {tr("pjx.retry")}
            </Button>
          </footer>
        )}
      </Modal>
    );
  }

  const notice = (
    <div className="asstmain-given">
      {lapsed && (
        <p className="asstmain-note asstmain-note--warn" role="alert">
          {tr("asst.main.found.lapsed_typed")}
        </p>
      )}
      {unsent && (
        <div className="asstmain-note asstmain-note--warn" role="alert">
          <span>{tr("asst.main.found.unsent_here", { name: unsent })}</span>
          <div className="asstmain-actions">
            <Button
              small
              icon="comment-discussion"
              onClick={() => {
                openSessionByName(unsent);
                onClose();
              }}
            >
              {tr("asst.main.do.open_session")}
            </Button>
          </div>
        </div>
      )}
      <p className="ui-field-hint">{tr("asst.main.found.given")}</p>
      <details className="asstmain-details">
        <summary>{tr("asst.main.found.details")}</summary>
        <Quote quote={draft.quote} cut={draft.cut} />
      </details>
      <SourceLink link={draft.link} />
    </div>
  );

  // Asked at the press, for the answer to it: the text goes to whoever pressed, and the screen is
  // touched only while it is still theirs.
  const pressed = () => {
    const owner = unsentOwner();
    return (r: LaunchResult, o: LaunchOpts) => {
      if (r.name && (r.unsent || r.pending)) holdUnsent(owner, r.name, o.prompt);
      if (owner.rev !== getFoldScopeRev()) return;
      if (r.draftLapsed) setLapsed(true);
      if (r.unsent && r.name) setUnsent(r.name);
      else if (r.ok) onStarted();
    };
  };

  return (
    <Places
      place={place}
      setPlace={setPlace}
      rev={rev}
      draft={draft}
      text={text}
      notice={notice}
      blocked={lapsed || !!unsent}
      target={target}
      pressed={pressed}
      onClose={onClose}
    />
  );
}

/** Where the session is to start, then the launch dialog there. Back keeps what was typed. */
function Places({ place, setPlace, rev, draft, text, notice, blocked, target, pressed, onClose }: {
  place: Place | null;
  setPlace(p: Place | null): void;
  rev: number;
  draft: Draft;
  text: SharedDraft;
  notice: ReactNode;
  blocked: boolean;
  target: DraftRef;
  pressed(): (r: LaunchResult, o: LaunchOpts) => void;
  onClose(): void;
}) {
  const tr = useT();
  const repos = useReposStore((s) => s.repos);
  const ctx = useRepoRailContext();
  const startWork = useStartWork({ policyInline: true });
  const known = useProjects();
  const load = useProjectsStore((s) => s.load);
  const { shared, sharing } = useSharing();
  const [filter, setFilter] = useState("");
  useEffect(() => {
    void load();
  }, [load]);
  const kinds = ctx.launchKinds.filter((k) => agentOf(k).caps.runsInDir);
  const moved = () => rev !== getFoldScopeRev();

  const launch = async (dir: string, repo: string, o: LaunchOpts) => {
    if (moved()) {
      onClose();
      return { ok: false };
    }
    const answered = pressed();
    // seedless: a memo or a handoff proposal waiting for another launch is not part of this one.
    const r = await startWork({ dir, repo, seedless: true, assistantDraft: target }, o);
    answered(r, o);
    return r;
  };
  const common = {
    kinds,
    access: ctx.access,
    claudeExpired: ctx.claudeExpired,
    settling: ctx.connsSettling,
    shared: text,
    initialTitle: draft.title,
    notice,
    launchBlocked: blocked,
    fromDraft: true,
    holdKeys: true,
    onClose,
    onBack: () => setPlace(null),
  };

  if (place?.at === "project") {
    return (
      <ProjectLaunch
        project={place.project}
        repo={place.repo}
        shared={shared.has(place.repo.name)}
        sharing={sharing}
        moved={moved}
        onBack={() => setPlace(null)}
        onLaunched={onClose}
        draft={{ text, title: draft.title, notice, blocked, ref: target, pressed }}
      />
    );
  }
  if (place?.at === "repo") {
    const repo = place.repo;
    return (
      <LaunchModal
        {...common}
        repo={repo.name}
        branch={repo.branch}
        path={repo.path}
        allowWorktree={!repo.worktree && repo.vcs !== "svn" && !repo.unborn}
        isSvn={repo.vcs === "svn"}
        isUnborn={!!repo.unborn}
        onLaunch={(o) => launch(repo.path || "", repo.name, o)}
      />
    );
  }
  if (place) {
    return <LaunchModal {...common} repo="" home={place.at === "home"} newSpace={place.at === "space"} allowWorktree={false} onLaunch={(o) => launch("", "", o)} />;
  }

  const wanted = filter.trim().toLowerCase();
  const listed = repos.filter((r) => r.name.toLowerCase().includes(wanted));
  const projects = (known.projects ?? [])
    .filter((p) => !isPaused(p))
    .flatMap((p) => p.repos.flatMap((r) => (r.state === "ok" ? repos.filter((x) => x.name === r.folder && !x.worktree).map((repo) => ({ project: p, repo })) : [])));
  return (
    <Modal title={tr("asst.main.found.dialog")} onClose={onClose} className="asstmain-places">
      <div className="ui-modal-body">
        {notice}
        <h3 className="asstmain-head">{tr("asst.main.found.where")}</h3>
        <div className="asstmain-actions">
          <Button small icon="home" onClick={() => setPlace({ at: "home" })}>
            {tr("asst.main.found.home")}
          </Button>
          <Button small icon="add" onClick={() => setPlace({ at: "space" })}>
            {tr("asst.main.found.space")}
          </Button>
        </div>
        {repos.length > 0 && (
          <>
            <input {...NO_AUTOFILL} className="asstmain-filter" value={filter} aria-label={tr("asst.main.found.filter")} placeholder={tr("asst.main.found.filter")} onChange={(e) => setFilter(e.target.value)} />
            <ul className="asstmain-repos">
              {listed.map((r) => (
                <li key={r.name}>
                  <Button small icon="repo" onClick={() => setPlace({ at: "repo", repo: r })}>
                    {r.name}
                  </Button>
                </li>
              ))}
            </ul>
          </>
        )}
        {projects.length > 0 && (
          <>
            <h3 className="asstmain-head">{tr("asst.main.found.projects")}</h3>
            <ul className="asstmain-repos">
              {projects.map(({ project, repo }) => (
                <li key={project.id + repo.name}>
                  <Button small icon="project" aria-label={tr("pjx.start_in", { name: project.name, folder: repo.name })} onClick={() => setPlace({ at: "project", project, repo })}>
                    {project.name} · {repo.name}
                  </Button>
                </li>
              ))}
            </ul>
          </>
        )}
      </div>
    </Modal>
  );
}
