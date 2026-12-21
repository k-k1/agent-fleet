import { useEffect, useState } from "react";
import { Button } from "../../../ui/Button.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { useSettingsUI } from "../store.ts";
import { announceTeams, parseTeamsReturn, stripTeamsReturn, type TeamsOutcome } from "./teamsReturn.ts";

// TeamsOAuthReturn is what the tab Microsoft sends back shows: how the sign-in went, and that the
// account still has to be confirmed. The tab the member started in finds the sign-in by polling.
export function TeamsOAuthReturn({ booted }: { booted: boolean }) {
  const tr = useT();
  const [shown, setShown] = useState<TeamsOutcome | null>(null);
  useEffect(() => {
    if (!booted) return;
    const r = parseTeamsReturn(window.location.search);
    if (!r) return;
    window.history.replaceState(
      window.history.state,
      "",
      window.location.pathname + stripTeamsReturn(window.location.search) + window.location.hash,
    );
    announceTeams(r);
    setShown(r);
  }, [booted]);
  if (!shown) return null;
  return (
    <div className="mcp-oauth-return" role="dialog" aria-modal="true" data-testid="teams-oauth-return">
      <div className="mcp-oauth-return-card">
        <strong>{shown === "ok" ? tr("teams.return_ok") : tr(`teams.return_${shown}`)}</strong>
        <div className="mcp-actions">
          <Button
            variant="primary"
            onClick={() => {
              setShown(null);
              useSettingsUI.getState().openSettings("chat");
            }}
          >
            {tr("teams.return_open")}
          </Button>
        </div>
      </div>
    </div>
  );
}
