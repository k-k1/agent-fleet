// HeldBand — in a session's conversation: messages or watches have waited for it since its project was
// paused, and go on waiting until the member takes them up (ADR 0158 decision 15).
import { useState } from "react";
import { Button } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { useT } from "../../lib/i18n/index.ts";
import type { Session } from "../../types/session.ts";
import { useSessionListIsCurrent } from "../sessions/store.ts";
import { takeUp } from "./takeUp.ts";
import "./projects.css";

export function HeldBand({ session }: { session?: Session | null }) {
  const tr = useT();
  const [busy, setBusy] = useState(false);
  // After a switch of member or tenant the row is the previous one's, whose session can share its name.
  const current = useSessionListIsCurrent();
  if (!current || !session?.heldByPause?.length) return null;
  return (
    <div className="pjx-band" role="status">
      <Icon name="debug-pause" />
      <span className="pjx-band-txt">{tr("pjx.held_note")}</span>
      <Button
        small
        variant="primary"
        disabled={busy}
        onClick={() => {
          setBusy(true);
          void takeUp(session.name).finally(() => setBusy(false));
        }}
      >
        {tr("pjx.held_take")}
      </Button>
    </div>
  );
}
