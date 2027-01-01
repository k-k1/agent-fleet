import { useEffect, useRef, useState } from "react";
import type { FormEvent } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useT } from "../../lib/i18n/index.ts";
import { errText } from "../../core/api/client.ts";
import type { Repo } from "../repos/store.ts";
import { createProject, listProjects, PROJECT_INSTRUCTIONS_MAX, PROJECT_NAME_MAX, updateProject } from "./api.ts";
import type { Project, ProjectDraft, ProjectRepoState } from "./api.ts";
import type { SharingCheck } from "./shared.ts";

const STATE_TEXT = {
  missing: "pjx.state_missing",
  replaced: "pjx.state_replaced",
  unconfirmed: "pjx.state_unconfirmed",
} as const satisfies Record<Exclude<ProjectRepoState, "ok">, string>;

interface Entry {
  folder: string;
  relink: boolean;
}

/** The project a draft became, when a save whose answer was lost did happen. */
function landed(list: Project[], project: Project | null, others: string[], d: ProjectDraft): boolean {
  return list.some(
    (p) =>
      (project ? p.id === project.id && p.revision > project.revision : !others.includes(p.id)) &&
      p.name === d.name &&
      p.instructions === d.instructions &&
      !!p.sessionsMayMerge === !!d.sessionsMayMerge &&
      p.repos.map((r) => r.folder).join("\n") === d.repos.map((r) => r.folder).join("\n") &&
      // Another save can have the same folders and still the old link.
      d.repos.every((r, i) => !r.relink || p.repos[i]!.state === "ok"),
  );
}

export function ProjectForm({
  project,
  others,
  repos,
  shared,
  sharing,
  onCheckSharing,
  moved,
  onDone,
}: {
  /** null makes a new one. */
  project: Project | null;
  /** The ids that existed when the form was opened. */
  others: string[];
  repos: Repo[];
  shared: Set<string>;
  sharing: SharingCheck;
  onCheckSharing: () => void;
  /** True once another workspace, or another member, is on screen. */
  moved: () => boolean;
  onDone: () => void;
}) {
  const tr = useT();
  const askConfirm = useConfirm();
  const [name, setName] = useState(project?.name ?? "");
  const [instructions, setInstructions] = useState(project?.instructions ?? "");
  const [entries, setEntries] = useState<Entry[]>((project?.repos ?? []).map((r) => ({ folder: r.folder, relink: false })));
  const [mayMerge, setMayMerge] = useState(!!project?.sessionsMayMerge);
  const [saving, setSaving] = useState(false);
  const [err, setErr] = useState("");
  // A save without a clear answer: sending a new project again could make a second one.
  const [unclear, setUnclear] = useState(false);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const stateOf = (folder: string) => project?.repos.find((r) => r.folder === folder)?.state;
  // The entries first, in their order, whether or not their folder is still there; then the base
  // working copies that could be added.
  const listed = entries.map((e) => e.folder);
  const known = (project?.repos ?? []).map((r) => r.folder);
  const bases = repos.filter((r) => !r.worktree).map((r) => r.name);
  const rows = [...known, ...bases.filter((n) => !known.includes(n))];

  // Characters, not UTF-16 units, and bytes: what the Agent counts.
  const nameTooLong = [...name.trim()].length > PROJECT_NAME_MAX;
  const bytes = new TextEncoder().encode(instructions).length;
  const textTooLong = bytes > PROJECT_INSTRUCTIONS_MAX;
  const dirty =
    name !== (project?.name ?? "") ||
    instructions !== (project?.instructions ?? "") ||
    mayMerge !== !!project?.sessionsMayMerge ||
    listed.join("\n") !== known.join("\n") ||
    entries.some((e) => e.relink);
  const warn = listed.filter((f) => shared.has(f));
  // The member must have seen the warning, so a save waits for it. A failed check does not hold it.
  const waiting = listed.length > 0 && sharing === "checking";
  const blocked = saving || waiting || !name.trim() || nameTooLong || textTooLong;

  const toggle = (folder: string, on: boolean) =>
    setEntries((es) => (on ? [...es, { folder, relink: false }] : es.filter((e) => e.folder !== folder)));
  const relink = (folder: string, on: boolean) =>
    setEntries((es) => es.map((e) => (e.folder === folder ? { ...e, relink: on } : e)));

  const leave = async () => {
    if (dirty) {
      const ok = await askConfirm({ title: tr("pjx.discard_title"), body: tr("pjx.discard_body"), confirmLabel: tr("pjx.discard"), danger: true });
      if (!ok || !live.current) return;
    }
    onDone();
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (blocked) return;
    // The draft stays on screen to be copied: it cannot be saved from here any more.
    if (moved()) return setErr(tr("pjx.moved"));
    setSaving(true);
    setErr("");
    const draft = { name: name.trim(), instructions, sessionsMayMerge: mayMerge, repos: entries.map((x) => (x.relink ? x : { folder: x.folder })) };
    const saved = async () => {
      const now = await listProjects();
      return !moved() && !now.error && landed(now.projects, project, others, draft);
    };
    if (unclear && !project) {
      const done = await saved();
      if (!live.current) return;
      if (done) return onDone();
      const ok = await askConfirm({ title: tr("pjx.again_title"), body: tr("pjx.again_body"), confirmLabel: tr("pjx.again") });
      if (!live.current) return;
      if (!ok || moved()) {
        setSaving(false);
        setErr(tr(ok ? "pjx.moved" : "pjx.unknown_result"));
        return;
      }
    }
    const res = await (project ? updateProject(project, draft) : createProject(draft));
    if (!live.current) return;
    if (res.error === "unclear") {
      const done = await saved();
      if (!live.current) return;
      if (done) return onDone();
      setSaving(false);
      setUnclear(true);
      setErr(tr("pjx.unknown_result"));
      return;
    }
    setSaving(false);
    if (res.error) {
      const text = errText(res.error);
      setErr(res.error.folder ? res.error.folder + ": " + text : text);
      return;
    }
    onDone();
  };

  return (
    <Modal
      title={project ? tr("pjx.edit_title") : tr("pjx.new_title")}
      onClose={() => void leave()}
      as="form"
      onSubmit={(e) => void submit(e)}
      lockClose={saving}
      holdKeys
      className="pjx-modal"
    >
      <div className="ui-modal-body">
        <label className="ui-field">
          <span className="ui-field-label">{tr("pjx.name")}</span>
          <input {...NO_AUTOFILL} type="text" value={name} onChange={(e) => setName(e.target.value)} data-autofocus aria-invalid={nameTooLong || undefined} />
          {nameTooLong && <span className="pjx-warn">{tr("pjx.name_too_long", { max: PROJECT_NAME_MAX })}</span>}
        </label>
        <label className="ui-field">
          <span className="ui-field-label">{tr("pjx.instructions")}</span>
          <textarea {...NO_AUTOFILL} rows={8} value={instructions} onChange={(e) => setInstructions(e.target.value)} aria-invalid={textTooLong || undefined} />
          <span className="ui-field-hint">{tr("pjx.instructions_hint")}</span>
          {textTooLong && <span className="pjx-warn">{tr("pjx.instructions_too_long", { kib: (bytes / 1024).toFixed(1) })}</span>}
        </label>
        <fieldset className="ui-field pjx-repos">
          <legend className="ui-field-label">{tr("pjx.repos")}</legend>
          <span className="ui-field-hint">{tr("pjx.repos_hint")}</span>
          {rows.length === 0 && <span className="muted">{tr("pjx.repos_none")}</span>}
          {rows.map((folder) => {
            const entry = entries.find((e) => e.folder === folder);
            const state = stateOf(folder);
            const broken = entry && state && state !== "ok" ? state : null;
            return (
              <div key={folder} className="pjx-repo">
                <label className="ssm-check">
                  <input type="checkbox" checked={!!entry} disabled={saving} onChange={(e) => toggle(folder, e.target.checked)} />
                  {folder}
                </label>
                {broken && <span className="pjx-warn">{tr(STATE_TEXT[broken])}</span>}
                {broken && broken !== "missing" && (
                  <label className="ssm-check">
                    <input type="checkbox" checked={entry!.relink} disabled={saving} onChange={(e) => relink(folder, e.target.checked)} />
                    {tr("pjx.relink", { folder })}
                  </label>
                )}
              </div>
            );
          })}
        </fieldset>
        <div className="ui-field">
          <label className="ssm-check">
            <input type="checkbox" checked={mayMerge} disabled={saving} onChange={(e) => setMayMerge(e.target.checked)} />
            {tr("pjx.may_merge")}
          </label>
          <span className="ui-field-hint">{tr("pjx.may_merge_hint")}</span>
        </div>
        {waiting && <p className="muted" role="status">{tr("pjx.sharing_checking")}</p>}
        {listed.length > 0 && sharing === "failed" && (
          <p className="pjx-warn" role="status">
            {tr("pjx.sharing_failed")} <Button small onClick={onCheckSharing}>{tr("pjx.retry")}</Button>
          </p>
        )}
        {warn.length > 0 && (
          <p className="pjx-warn" role="status">
            {tr("pjx.shared_warning", { folders: warn.join(", ") })}
          </p>
        )}
        {err && (
          <p className="pjx-error" role="alert">
            {err}
          </p>
        )}
      </div>
      <footer className="ui-modal-foot">
        <Button variant="ghost" disabled={saving} onClick={() => void leave()}>
          {tr("common.cancel")}
        </Button>
        <Button variant="primary" type="submit" disabled={blocked}>
          {tr("common.save")}
        </Button>
      </footer>
    </Modal>
  );
}
