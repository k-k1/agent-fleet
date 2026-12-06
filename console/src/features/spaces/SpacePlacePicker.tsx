// SpacePlacePicker — the Start hub's place chip (ADR 0142 decisions 2 and 7): a new space, one of
// the recently used spaces, or any space at all. It only chooses; the launch form decides what to
// send. The chip shows the choice, and the list under it opens on a click or a key. The list is
// plain buttons in tab order (no listbox, whose arrow-key contract it would have to keep); Escape
// closes the list alone, and a pick or a close puts the focus back on the chip.
import { useEffect, useMemo, useRef, useState } from "react";
import { Icon } from "../../ui/Icon.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { useEscLayer } from "../../lib/escLayer.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { RECENT_SPACES, rankSpaces } from "./recent.ts";
import { busySpaces } from "./running.ts";
import { spaceLabel, spacesFor, spacesOwner, useSpacesStore } from "./store.ts";
import { useSpaceGone } from "./useSpaceGone.ts";
import { SpaceRenameModal } from "./SpaceRenameModal.tsx";
import { SpaceDeleteModal } from "./SpaceDeleteModal.tsx";

interface Props {
  /** The folder of the chosen space; "" is a new one. */
  folder: string;
  onChange: (folder: string) => void;
  disabled?: boolean;
  /** The form refuses this pick (the Agent said it does not exist) whatever the list holds. */
  gone?: boolean;
}

export function SpacePlacePicker({ folder, onChange, disabled = false, gone: refused = false }: Props) {
  const tr = useT();
  const [open, setOpen] = useState(false);
  const [all, setAll] = useState(false);
  // The rename dialog that is open: the space, and the workspace it was opened in (as in the Sessions
  // view's Spaces section). This list reaches spaces that have no row there (no session, no
  // shell), so it is where such a space can still be renamed or deleted.
  const [renaming, setRenaming] = useState<{ folder: string; owner: string } | null>(null);
  // The same for the delete dialog.
  const [deleting, setDeleting] = useState<{ folder: string; owner: string } | null>(null);
  const chipRef = useRef<HTMLButtonElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const owner = spacesOwner();
  const spaces = useSpacesStore((s) => spacesFor(s, owner));
  const sessions = useSessionsStore((s) => s.sessions);
  const gone = useSpaceGone(folder) || (!!folder && refused);
  useEffect(() => {
    setRenaming((cur) => (cur && cur.owner !== owner ? null : cur));
    setDeleting((cur) => (cur && cur.owner !== owner ? null : cur));
  }, [owner]);
  // When a dialog closes, the focus goes back to the button that opened it. The shared focus trap
  // restores the element it saw, which is gone when the ranking moved the space to another part of
  // the list meanwhile (another tab started a session in a different space) or when the space was
  // deleted; then the chip takes it.
  const openedRef = useRef<{ folder: string; cls: string } | null>(null);
  useEffect(() => {
    if (renaming || deleting) {
      openedRef.current = renaming
        ? { folder: renaming.folder, cls: ".start-place-rename" }
        : { folder: deleting!.folder, cls: ".start-place-delete" };
      return;
    }
    const opened = openedRef.current;
    if (!opened) return;
    openedRef.current = null;
    const btn = [...(listRef.current?.querySelectorAll<HTMLElement>(opened.cls) ?? [])].find((el) => el.dataset.folder === opened.folder);
    (btn ?? chipRef.current)?.focus();
  }, [renaming, deleting]);
  const ranked = useMemo(() => rankSpaces(spaces, sessions), [spaces, sessions]);
  // Spaces an agent is working in right now: a launch there shares its files (#5230).
  const busy = useMemo(() => busySpaces(sessions), [sessions]);
  const running = <span className="start-place-busy">{tr("start.place_running")}</span>;
  const recent = ranked.slice(0, RECENT_SPACES);
  const rest = ranked.slice(RECENT_SPACES);

  const close = () => {
    setOpen(false);
    chipRef.current?.focus();
  };
  // The hub's Escape layer is below this one, so the list closes first and the dialog stays.
  useEscLayer(close, open);
  const pick = (f: string) => {
    onChange(f);
    close();
  };
  // The "All spaces" button is gone once pressed; the first space it revealed takes the focus.
  useEffect(() => {
    if (all) listRef.current?.querySelector<HTMLButtonElement>("[data-rest]")?.focus();
  }, [all]);

  const row = (f: string, label: string, icon: string, isRest = false) => {
    const choose = (
      <button
        key={f || "new"}
        type="button"
        aria-pressed={f === folder}
        data-rest={isRest ? "" : undefined}
        className={"start-place-opt" + (f === folder ? " start-place-opt--on" : "")}
        onClick={() => pick(f)}
      >
        <Icon name={icon} />
        <span className="start-place-opt-label">{label}</span>
        {f && busy.has(f) && running}
        {f === folder && <Icon name="check" className="start-place-opt-tick" />}
      </button>
    );
    if (!f) return choose;
    // The pencil and the trash can are siblings of the pick button (a button cannot hold another),
    // in one row.
    return (
      <div key={f} className="start-place-row">
        {choose}
        <button
          type="button"
          className="start-place-rename"
          data-folder={f}
          title={tr("pj.space_rename")}
          aria-label={tr("pj.space_rename_aria", { name: label })}
          onClick={() => setRenaming({ folder: f, owner })}
        >
          <Icon name="edit" />
        </button>
        <button
          type="button"
          className="start-place-delete"
          data-folder={f}
          title={tr("pj.space_delete")}
          aria-label={tr("pj.space_delete_aria", { name: label })}
          onClick={() => setDeleting({ folder: f, owner })}
        >
          <Icon name="trash" />
        </button>
      </div>
    );
  };

  return (
    <div className="start-place-pick">
      <button
        ref={chipRef}
        type="button"
        className={"start-place-chip start-place-chip--btn" + (gone ? " start-place-chip--gone" : "")}
        aria-expanded={open}
        disabled={disabled}
        title={folder ? spaceLabel(folder, spaces) : undefined}
        onClick={() => setOpen((o) => !o)}
      >
        <Icon name={gone ? "warning" : folder ? "folder" : "new-folder"} />
        <span className="start-place-chip-label">{folder ? spaceLabel(folder, spaces) : tr("start.place_new_space")}</span>
        {folder && !gone && busy.has(folder) && running}
        <Icon name={open ? "chevron-up" : "chevron-down"} />
      </button>
      {open && (
        <div className="start-place-list" ref={listRef} role="group" aria-label={tr("start.place")}>
          {row("", tr("start.place_new_space"), "new-folder")}
          {recent.length > 0 && <span className="start-place-head">{tr("start.place_recent")}</span>}
          {recent.map((s) => row(s.folder, spaceLabel(s.folder, spaces), "folder"))}
          {rest.length > 0 && !all && (
            <button type="button" className="start-place-more linklike" onClick={() => setAll(true)}>
              {tr("start.place_all", { n: String(ranked.length) })}
            </button>
          )}
          {all && rest.length > 0 && <span className="start-place-head">{tr("start.place_all_head")}</span>}
          {all && rest.map((s) => row(s.folder, spaceLabel(s.folder, spaces), "folder", true))}
        </div>
      )}
      {renaming !== null && renaming.owner === owner && (
        <SpaceRenameModal
          space={{ folder: renaming.folder, name: spaces.find((x) => x.folder === renaming.folder)?.name ?? "" }}
          owner={renaming.owner}
          // Only this dialog's own close: a late one must not take down a newer dialog.
          onClose={() => setRenaming((cur) => (cur === renaming ? null : cur))}
        />
      )}
      {deleting !== null && deleting.owner === owner && (
        <SpaceDeleteModal
          folder={deleting.folder}
          label={spaceLabel(deleting.folder, spaces)}
          owner={deleting.owner}
          onClose={() => setDeleting((cur) => (cur === deleting ? null : cur))}
        />
      )}
    </div>
  );
}
