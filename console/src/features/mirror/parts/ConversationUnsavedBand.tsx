// ConversationUnsavedBand — the Agent could not write down which conversation claude is in: the
// mirror may be going by what it holds in memory only, or show the one from before (ADR 0158).
import { Icon } from "../../../ui/Icon.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import type { Session } from "../../../types/session.ts";
import { useSessionListIsCurrent } from "../../sessions/store.ts";
import "../../projects/projects.css";

export function ConversationUnsavedBand({ session }: { session?: Session | null }) {
  const tr = useT();
  // After a switch of member or tenant the row is the previous one's, whose session can share its name.
  const current = useSessionListIsCurrent();
  const state = current ? session?.conversationUnsaved : undefined;
  if (!state) return null;
  return (
    <div className="pjx-band" role="status">
      <Icon name="warning" />
      <span className="pjx-band-txt">{tr(state === "lost" ? "mirror.conversation_lost" : "mirror.conversation_pending")}</span>
    </div>
  );
}
