// The renewed Assistant's main conversation (ADR 0159). The wire types are those of
// workspace/agent/internal/assistmain and control-plane/internal/assistfacts/main.go.
import { apiJSON } from "../../core/api/client.ts";
import type { ApiError } from "../../core/api/client.ts";

export interface FactSession {
  name: string;
  display: string;
}

/** One thing that waits for the member. `key` names its subject, `version` this occurrence. Its
 *  strings can hold text other people chose: they are drawn as text, never as markup or a link. */
export interface Fact {
  key: string;
  version: string;
  kind: string;
  reasons: string[];
  title?: string;
  sessions?: FactSession[];
  folder?: string;
  branch?: string;
  provider?: string;
  item?: string;
  url?: string;
  since: string;
  observedAt: string;
  /** "now", or "last" for an observation that may no longer hold. */
  seen: string;
  messages?: number;
}

export interface Gap {
  key?: string;
  reason: string;
  subject?: string;
}

/** `read` false: the absence of this source's facts says nothing. */
export interface Source {
  name: string;
  read: boolean;
  observedAt: string;
  gaps?: Gap[];
}

export interface Message {
  id: string;
  kind: string;
  at: string;
  day: string;
  facts: Fact[] | null;
  more?: number;
  /** The sources that did not tell everything then, with the reasons of their gaps. */
  unsure?: { source: string; reasons: string[] }[];
}

export interface MainView {
  /** "read", "stopped" (the Agent was not asked) or "failed" (it gave no usable answer). In the last
   *  two the facts are the Control Plane's alone and there are no messages. */
  workspace: string;
  collectedAt: string;
  messages?: Message[] | null;
  readTo?: string;
  facts: Fact[];
  sources: Source[];
}

export const assistantMain = (): Promise<MainView | { error: ApiError }> => apiJSON("api/assistant/main", "POST", {});
export const assistantRead = (id: string): Promise<unknown> => apiJSON("api/assistant/read", "POST", { id });
