import { useEffect, useState } from "react";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { useSettingsUI } from "../store.ts";
import { SignInReturnCard } from "../parts/SignInReturnCard.tsx";
import { announceTeams, parseTeamsReturn, stripTeamsReturn, takeTeamsSameTab, type TeamsOutcome } from "./teamsReturn.ts";

// TeamsOAuthReturn is what the tab Microsoft sends back shows: how the sign-in went, and whether
// the account still has to be confirmed. The tab the member started in finds the sign-in by polling. When
// the browser blocked the new tab, this is that tab, and it goes back to Settings.
export function TeamsOAuthReturn({ booted }: { booted: boolean }) {
  const tr = useT();
  const toast = useToast();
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
    if (takeTeamsSameTab()) {
      useSettingsUI.getState().openSettings("teams");
      toast(tr(`teams.return_${r}`), { kind: r === "ok" ? "success" : "warn" });
      return;
    }
    setShown(r);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [booted]);
  if (!shown) return null;
  return (
    <SignInReturnCard
      testId="teams-oauth-return"
      text={tr(`teams.return_${shown}`)}
      onStay={() => {
        setShown(null);
        // Under the card, a link in the same URL may have opened Settings at its item.
        if (!useSettingsUI.getState().settingsOpen) useSettingsUI.getState().openSettings("teams");
      }}
    />
  );
}
