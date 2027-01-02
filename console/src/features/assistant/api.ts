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
  /** Sessions once started for a work item. */
  started?: { session: string }[];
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
  day?: string;
  facts: Fact[] | null;
  more?: number;
  /** How many the member had hidden, when nothing else waited. */
  hidden?: number;
  /** The sources that did not tell everything then, with the reasons of their gaps. */
  unsure?: { source: string; reasons: string[] }[];
  /** Set for kind "thread" alone. */
  thread?: ThreadLine;
  /** What a model wrote for a summary, absent for one in fixed wording. */
  said?: Said;
  /** The press on "New summary" that asked for it. */
  press?: string;
  /** What the member's MCP sources gave this summary. Absent from an older Agent. */
  found?: Found;
}

/** Every string of a record is data of a source, and every one of a suggestion a model's: drawn as
 *  text. A link is followed only by the member, and only an http(s) one. */
export interface FoundRecord {
  sourceId: string;
  server: string;
  tool: string;
  key: string;
  version: string;
  quote: string;
  cut?: boolean;
  link?: string;
  /** "Not needed" holds only while the whole result stays the same. */
  byResult?: boolean;
  /** The Agent's readable form of the record, all that is drawn of it: `quote` is not. */
  plain?: { title?: string; who?: string; when?: string; text?: string };
  /** A model's one line about the record. */
  line?: string;
  /** Under what the member wants from the server. */
  matters?: boolean;
  /** Only the member can do what it asks. */
  you?: boolean;
}

/** What a model suggests for one record. Its only action is the launch dialog. */
export interface Suggestion extends FoundRecord {
  title: string;
  opinion?: string;
  result?: string;
  prompt?: string;
  /** Among the message's three. The others stand in "To do". */
  top?: boolean;
  lapsed?: boolean;
}

export interface SourceProblem {
  server: string;
  tool: string;
  status: string;
  reason?: string;
}

export interface Found {
  /** "writing", "done" or "failed". The view adds "dropped", as for `Said`. */
  state: string;
  problems?: SourceProblem[];
  /** How many sources gave a result, absent from an older Agent. */
  reads?: number;
  /** New records in fixed wording, when no model wrote about them. */
  listed?: FoundRecord[];
  proposals?: Suggestion[];
  others?: FoundRecord[];
}

/** What the launch dialog of a suggestion opens with. */
export interface Draft {
  title: string;
  prompt: string;
  /** The part of the record that was given to the model, as it was when the draft was made. */
  quote: string;
  cut?: boolean;
  link?: string;
  /** What is drawn of the record; `quote` is not. */
  plain?: FoundRecord["plain"];
  tool?: string;
  version: string;
}

export interface DraftRef {
  message: string;
  key: string;
}

/** Text of a model's, which can repeat what other people wrote: drawn as text, never as markup or a
 *  link. The actions come from the fact. */
export interface Said {
  /** "writing", "done" or "failed". Only a done one has more than its state. The view adds "dropped"
   *  for one that the Agent still called "writing" when the view stopped following it. */
  state: string;
  opening?: string;
  proposals?: SaidOf[];
  /** The sources it was made from, absent from an earlier Agent. */
  from?: string[];
}

export interface SaidOf {
  key: string;
  opinion?: string;
  result?: string;
  /** What it adds to the first prompt of a start. */
  prompt?: string;
}

/** Whose model writes the summaries: the agent kind and its model route. */
export interface Destination {
  kind: string;
  route: string;
}

/** When the Assistant writes, and what it may read. */
export interface Voice {
  /** Where a call would go now, absent when none can be made or while that is `checking`. */
  to?: Destination;
  checking?: boolean;
  /** The first message was shown for `to`. Nothing is sent to a model before that. */
  seen: boolean;
  off: boolean;
  extracts: boolean;
  /** The first message the Agent needs shown before it writes during the day, and the newest that was.
   *  Absent, like the next two, from an Agent that writes only summaries. */
  terms?: number;
  shown?: number;
  /** The most messages a day, and the hours without any. */
  limit?: number;
  quiet?: Quiet;
  /** What the member can turn off, absent from an older Agent. */
  sources?: SourceChoice[];
  /** The limit of the day that has begun, when that is another one. */
  today?: number;
  /** The hour the daily summary is written, absent from an Agent where it cannot be chosen (08:00). */
  hour?: number;
  /** The workspace can be started for the summary. Absent from an Agent from before that. */
  canStart?: boolean;
  /** The newest message there is. Of assistantVoice alone. */
  latest?: string;
}

/** What it may look at and pass on. */
export type May = Pick<Voice, "sources" | "extracts">;

export interface SourceChoice {
  name: string;
  off: boolean;
}

/** One occurrence of a fact that the member put out of sight. */
export interface Hidden {
  key: string;
  version: string;
  /** When "Later" ends, absent for "Not needed". */
  until?: string;
}

/** Whole hours of the member's day, `from` up to but not including `to`. The same hour twice is none. */
export interface Quiet {
  from: number;
  to: number;
}

/** The first message this Console shows (FirstMessage.tsx). It goes up when that says something new
 *  about what is sent or what it costs. */
export const TERMS = 3;

/** Whether the member was shown the first message that this Agent and this Console know, for where a
 *  call would go now. With no destination it tells of the messages in fixed wording alone. */
export const wasTold = (v: Voice): boolean => (v.seen || !v.to) && (v.shown ?? 0) >= Math.min(v.terms ?? 0, TERMS);

/** What a line says of a thread, as it was then. */
export interface ThreadLine {
  id: string;
  /** "started", "waits" or "ended". */
  event: string;
  session: string;
  display?: string;
  item: string;
  reason?: string;
  outcome?: string;
  /** The version of the wait this line tells of. */
  waits?: string;
}

/** Work the member started from a fact: an ordinary session. */
export interface Thread {
  id: string;
  key: string;
  version: string;
  item: string;
  /** "starting", "running", "ended", or "unknown" when it cannot be told whether it started. */
  state: string;
  session?: string;
  /** On the shelf: it can be restored. */
  archived?: boolean;
  gone?: boolean;
  /** The session's birth: a later one of the same name is another. */
  created?: string;
}

/** A start the Agent offers for a fact. It is sent back unchanged with the press, which the Agent
 *  refuses when anything of it no longer holds. */
export interface Offer {
  key: string;
  version: string;
  folder: string;
  branch?: string;
  /** The sessions that run in the working copy now. */
  beside?: number;
  /** false: something of the launch cannot be told, so it can only be edited. */
  whole: boolean;
  launch: {
    from: string;
    dir: string;
    subdir?: string;
    kind: string;
    model?: string;
    effort?: string;
    driver: string;
    route: string;
    connection?: string;
    /** The budget of new sessions, absent for none. */
    spendCapUsd?: number;
    asks: boolean;
  };
}

/** `audience`: who else will see the session, null when that cannot be told. */
export interface ShownOffer {
  offer: Offer;
  audience: string[] | null;
}

/** A question of a session that one press can answer. `ask` is sent back unchanged with the press. */
export interface Question {
  key: string;
  version: string;
  ask: {
    session: string;
    created: string;
    askId: string;
    header?: string;
    question: string;
    choices: { label: string; description?: string }[];
  };
}

/** What the member pressed for a question that still counts as waiting. */
export interface Given {
  key: string;
  version: string;
  label: string;
  /** "sent", or "unknown" when it cannot be told whether it arrived. */
  state: string;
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
  offers?: ShownOffer[];
  threads?: Thread[] | null;
  questions?: Question[];
  given?: Given[];
  /** Those of the facts that are hidden, absent from an older Agent and while the Agent was not asked. */
  hidden?: Hidden[];
  /** Absent from an older Agent. */
  voice?: Voice;
  /** The Control Plane relays drafts. Without it nothing of the sources is shown. */
  drafts?: boolean;
}

/** `refresh` is the id of a press on "New summary": one id writes one, however often it is sent. "look"
 *  is a view that reads again by itself, for which an Agent that knows it writes none. */
export const LOOK = "look";
export const assistantMain = (refresh?: string): Promise<MainView | { error: ApiError }> =>
  apiJSON("api/assistant/main", "POST", refresh ? { refresh } : {});
/** One message, to follow a summary that is being written. Nothing is collected. */
export const assistantMessage = (id: string, signal?: AbortSignal): Promise<Message | { error: ApiError }> =>
  apiJSON(`api/assistant/messages/${encodeURIComponent(id)}`, "GET", undefined, undefined, { signal });
export const assistantVoice = (signal?: AbortSignal): Promise<Voice | { error: ApiError }> => apiJSON("api/assistant/voice", "GET", undefined, undefined, { signal });
export const setAssistantVoice = (change: { seen?: Destination; terms?: number; off?: boolean; extracts?: boolean; limit?: number; quiet?: Quiet; source?: SourceChoice; hour?: number }): Promise<Voice | { error: ApiError }> =>
  apiJSON("api/assistant/voice", "POST", change);
/** What the Control Plane holds for the start of a stopped workspace, which can be changed while it is
 *  stopped once `held`. `available`: this deployment starts workspaces by the clock. */
export interface Wake {
  available: boolean;
  held: boolean;
  wake: boolean;
  paused: boolean;
}
export const assistantWake = (): Promise<Wake | { error: ApiError }> => apiJSON("api/assistant/wake", "GET");
export const setAssistantWake = (change: { wake: boolean } | { paused: boolean }): Promise<Wake | { error: ApiError }> =>
  apiJSON("api/assistant/wake", "POST", change);
export const assistantRead = (id: string): Promise<unknown> => apiJSON("api/assistant/read", "POST", { id });
/** "Later" ("day"), "Not needed" ("change") or "Show again" (""). It answers all that are hidden. */
export type HideUntil = "day" | "change" | "";
export const assistantHide = (f: Pick<Fact, "key" | "version">, until: HideUntil): Promise<{ hidden: Hidden[] } | { error: ApiError }> =>
  apiJSON("api/assistant/hide", "POST", { key: f.key, version: f.version, until });
export const assistantDraft = (ref: DraftRef, signal?: AbortSignal): Promise<Draft | { error: ApiError }> =>
  apiJSON(`api/assistant/drafts/${encodeURIComponent(ref.message)}/${encodeURIComponent(ref.key)}`, "GET", undefined, undefined, { signal });
/** The member's press on "Start": what stood on the screen, whole. */
export const assistantStart = (o: ShownOffer, prompt: string): Promise<{ session: string } | { error: ApiError }> =>
  apiJSON("api/assistant/start", "POST", { prompt, offer: o.offer, audience: o.audience });
/** The member's press on an option: the question as it stood on the screen, and the option's place and label. */
export const assistantAnswer = (q: Question, choice: number): Promise<{ session: string; state: string } | { error: ApiError }> =>
  apiJSON("api/assistant/answer", "POST", { ask: q.ask, choice, label: q.ask.choices[choice].label });
