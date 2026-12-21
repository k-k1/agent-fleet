// ComparedFiles — the files a turn changed without naming them: what a shell command or a script
// wrote (TurnChange). A row of its own below the edited-file chips, because the claim is weaker.
// The label says what it is and that somebody else's edit can be in it; a tooltip alone would not
// reach a touch screen.
import { useState } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import FileIcon from "../../../ui/FileIcon.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import type { ComparedFile } from "./turnFiles.ts";

/** A generator run can write hundreds of files; past this many the rest wait behind a button. */
const SHOWN = 12;

export function ComparedFiles({
  files,
  partial,
  onOpen,
}: {
  files: ComparedFile[];
  partial: boolean;
  onOpen: (path: string) => void;
}) {
  const tr = useT();
  const [all, setAll] = useState(false);
  if (!files.length && !partial) return null;
  const shown = all ? files : files.slice(0, SHOWN);
  return (
    <div className="mirror-turn-files">
      {files.length > 0 && (
        <span className="mtf-note" title={tr("mirror.files.compared_hint")}>
          {/* Inside the label: on a narrow pane it would otherwise wrap onto a line of its own. */}
          <Icon name="git-compare" className="mtf-mark" /> {tr("mirror.files.turn_compared")}
        </span>
      )}
      {shown.map((f) => (
        <button
          type="button"
          key={f.path}
          className={"mtf-chip" + (f.verb === "delete" ? " mtf-deleted" : "")}
          title={f.path}
          disabled={f.verb === "delete"}
          onClick={() => onOpen(f.path)}
        >
          <FileIcon name={f.name} />
          <span className="mtf-name">{f.name}</span>
        </button>
      ))}
      {files.length > shown.length && (
        <button type="button" className="mtf-chip" onClick={() => setAll(true)}>
          {tr("mirror.files.turn_more", { count: files.length - shown.length })}
        </button>
      )}
      {partial && <span className="mtf-note">{tr("mirror.files.partial")}</span>}
    </div>
  );
}
