import { createContext } from "react";
import type { Fact, HideUntil } from "./api.ts";

/** "Later", "Not needed" and "Show again", for a fact or a record of a source. */
export const Hide = createContext<{ busy: boolean; hide(of: Pick<Fact, "key" | "version">, until: HideUntil): Promise<void> }>({ busy: false, hide: async () => {} });
