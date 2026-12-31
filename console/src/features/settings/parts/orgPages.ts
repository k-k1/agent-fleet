// What the settings screen draws of a scope whose pages come from a hook of their own: the tenant's
// (tenant/useTenantPages.tsx) and the deployment's (admin/useAdminPages.tsx).
import type { ReactNode } from "react";
import type { SettingsPlace } from "../store.ts";
import type { ScopeGroup } from "../tenant/tenantScope.tsx";
import type { LinkMiss } from "./useSettingsItemLink.ts";

export interface OrgPages {
  /** The way out of what the rail is inside of, above its pages. */
  railHead?: ReactNode;
  groups: ScopeGroup[];
  /** What the keys of the rail are pages of: the same tenant's page has one address in both scopes. */
  pagesOf: "tenant" | "deployment";
  /** The page shown, and its name. */
  shown: string;
  label: string;
  place: SettingsPlace;
  /** Names the tenant being edited, if one is. For someone who administers several it is also how to
   *  change it. */
  name: ReactNode;
  /** Said above every page. */
  notice?: ReactNode;
  body: ReactNode;
  /** Why what a link asked for is not shown. */
  miss: LinkMiss | null;
  /** Another body than this one stands under another key. */
  bodyKey: string;
  /** Goes to a page of the rail. */
  pick: (section: string) => void;
  /** Whether the page of one member is open, and the way back from it: false = it stays for now. */
  onMember: boolean;
  closeMember: () => boolean;
  /** Forgets what a link asked for. Every way back does, as going on to another page does. */
  dropLink: () => void;
}
