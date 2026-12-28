// Whose unsaved text a buffer holds. The signed-in user can change while the buffer stays on screen
// (the member keeps it by cancelling the layout reload), and a save carries the session of the
// moment: without the owner, one member's text would be stored as another's.
import { getTenant, getUser } from "../../core/api/client.ts";
import { t } from "../../lib/i18n/index.ts";

export interface BufferOwner {
  /** "" while nobody is named: before whoami has answered, or in an auth mode without users. */
  user: string;
  /** "" while the tenant is not known. */
  tenant: string;
}

export const currentBufferOwner = (): BufferOwner => ({ user: getUser(), tenant: getTenant() });

/** Text typed before the member or the tenant was known belongs to the first one named. Bound when
 *  the name arrives: left open, it would fit whoever signs in after that one too. */
export const nameBufferOwner = (o: BufferOwner): BufferOwner => ({ user: o.user || getUser(), tenant: o.tenant || getTenant() });

/** Why a buffer of `o` cannot be saved now, for the member; "" when it can. */
export function foreignBufferText(o: BufferOwner | null): string {
  if (o?.user && o.user !== getUser()) return t("editor.other_user", { user: o.user });
  if (o?.tenant && o.tenant !== getTenant()) return t("editor.other_tenant", { tenant: o.tenant });
  return "";
}
