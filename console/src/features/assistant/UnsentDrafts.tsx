import { useEffect, useState } from "react";
import { Button } from "../../ui/Button.tsx";
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useT } from "../../lib/i18n/index.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { openSessionByName } from "../sessions/open.ts";
import { dropUnsent, unsentDrafts, useUnsent } from "./unsent.ts";

/** The first prompts of started suggestions that did not reach their session, to copy. */
export function UnsentDrafts() {
  const tr = useT();
  useUnsent((s) => s.rev);
  const sessions = useSessionsStore((s) => s.sessions);
  const held = unsentDrafts().map((u) => ({ ...u, state: sessions.find((s) => s.name === u.session)?.initialPromptState }));
  // Gone is what a list read after the text was noticed still lacks: a session just started is not in
  // the list this screen already has.
  const reread = useSessionsStore((s) => s.reread);
  const [gone, setGone] = useState<string[]>([]);
  const missing = held.filter((u) => !sessions.some((s) => s.name === u.session)).map((u) => u.session);
  useEffect(() => {
    if (missing.length) void reread().then((ok) => ok && setGone(missing));
  }, [missing.join()]); // eslint-disable-line react-hooks/exhaustive-deps
  const arrived = held.filter((u) => u.state === "delivered").map((u) => u.session);
  useEffect(() => {
    arrived.forEach(dropUnsent);
  }, [arrived.join()]); // eslint-disable-line react-hooks/exhaustive-deps
  return held
    .map((u) => ({ ...u, deleted: missing.includes(u.session) && gone.includes(u.session) }))
    .filter((u) => u.state === "failed" || u.deleted)
    .map((u) => (
      <div key={u.session} className="asstmain-note asstmain-note--warn" role="status">
        <span>{tr(u.deleted ? "asst.main.found.unsent_gone" : "asst.main.found.unsent", { name: u.session })}</span>
        <textarea {...NO_AUTOFILL} className="asstmain-unsent" readOnly rows={3} value={u.text} aria-label={tr("asst.main.found.unsent_text", { name: u.session })} />
        <div className="asstmain-actions">
          {!u.deleted && (
            <Button small icon="comment-discussion" onClick={() => openSessionByName(u.session)}>
              {tr("asst.main.do.open_session")}
            </Button>
          )}
          <Button small variant="ghost" onClick={() => dropUnsent(u.session)}>
            {tr("asst.main.found.discard")}
          </Button>
        </div>
      </div>
    ));
}
