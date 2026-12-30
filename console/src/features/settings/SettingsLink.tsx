import { useEffect } from "react";
import { isAuthExpired } from "../../core/auth/authExpired.ts";
import { providerRequiredState } from "../../core/auth/providerRequired.ts";
import { openSettingsItem } from "./items/link.ts";
import { parseSettingsLink } from "./items/linkUrl.ts";

// SettingsLink opens Settings at the item `?settings=<id>` names, once. Its parameters then leave the
// URL, so a reload does not open the dialog again. It is mounted after the sign-in returns: when one
// URL holds both, the return is handled first and the item asked for is what stays open.
export function SettingsLink({ ready }: { ready: boolean }) {
  useEffect(() => {
    // Signing in again comes back to the URL as it is now, so the link stays in it until then.
    if (!ready || isAuthExpired() || providerRequiredState()) return;
    const link = parseSettingsLink(window.location.search);
    if (!link) return;
    window.history.replaceState(window.history.state, "", window.location.pathname + link.rest + window.location.hash);
    if (link.id) openSettingsItem(link.id, link.tenant);
  }, [ready]);
  return null;
}
