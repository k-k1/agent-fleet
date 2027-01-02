// Settings > Assistant: what the Assistant reads from the member's MCP servers (ADR 0159 decision 7),
// over the Agent's /assistant/servers routes. One switch and one free text a server; nothing else is
// typed. A server's names and the model's lines are other people's text: drawn as text, cut, never
// as a link.
import { useCallback, useEffect, useId, useRef, useState, useSyncExternalStore } from "react";
import { api, apiJSON, errText, raw } from "../../core/api/client.ts";
import type { ApiError } from "../../core/api/client.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import { tMaybe, useT } from "../../lib/i18n/index.ts";
import { fmtDateTime } from "../../lib/intl.ts";
import { Button } from "../../ui/Button.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { assistantMain, assistantMessage, type Destination, type Found, type SourceProblem } from "./api.ts";
import { destinationName } from "./FirstMessage.tsx";
import "./McpSources.css";

interface PlannedCall {
  tool: string;
  argsText: string;
  /** The model's one line about the call. */
  note?: string;
  lastRun?: number;
  last?: string;
  stopped?: string;
  waiting?: boolean;
}

interface Server {
  id: string;
  name: string;
  refreshOnly?: string;
  /** Goes back when the server is turned on: the consent is for the server as named here. */
  listed?: string;
  on: boolean;
  changed?: boolean;
  vendorChanged?: boolean;
  words?: string;
  allowed?: string[];
  stopped?: string[];
  /** What the plan said of a stopped tool's call. */
  stoppedNotes?: Record<string, string>;
  calls?: PlannedCall[];
  plan?: string;
  /** Why the present choice reads nothing: "chose_none", "no_read_tool" or "unusable". */
  planEmpty?: "chose_none" | "no_read_tool" | "unusable";
  /** Reading tools the model could not be given, and choices of its own that are not made. */
  planUnusable?: number;
  planRejected?: number;
}

interface Servers {
  servers: Server[];
  enabled: boolean;
  /** Absent while it cannot be told whose model would be called. */
  vendor?: Destination;
}

/** A source saved by hand with the earlier form; it can only be deleted here. */
interface Saved {
  id: string;
  server: string;
  tool: string;
  lastRun?: number;
  stopped?: string;
}

interface Tool {
  name: string;
  declared: string;
  listed?: string;
  /** The allowance is of this very definition, or of an earlier one that counts for nothing. */
  allowed?: boolean;
  outdated?: boolean;
}

/** How often the list is read again while a plan is being made. */
const POLL = 3000;
const WORDS = 500;

/** Another party's text as it is drawn: a control or an invisible character would reorder or hide the
 *  words around it, so it is written out. A request is made with the original. */
const visible = (s: string, lines = false): string =>
  s.replace(/[\p{Cc}\p{Cf}\u2028\u2029]/gu, (c) => (lines && (c === "\n" || c === "\t") ? c : `\\u{${c.codePointAt(0)!.toString(16)}}`));

/** The first n code points. */
const cut = (s: string, n: number): string => {
  const head = Array.from(s.slice(0, 2 * n + 2));
  return head.length > n ? head.slice(0, n).join("") + "…" : s;
};

const shown = (s: string): string => cut(visible(s), 200);
/** For a name inside a sentence, where no element can set it apart. */
const isolate = (s: string): string => `\u2068${shown(s)}\u2069`;

const when = (seconds: number): string => fmtDateTime(seconds * 1000);

const why = (reason: string): string => tMaybe(`asst.src.why.${reason}`) ?? tMaybe("asst.src.why.call_failed")!;

const failure = (e: ApiError): string =>
  (e.code && tMaybe(`asst.src.why.${e.code.replace(/^assistant_(source|server)_/, "")}`)) || errText(e);

/** Not through api(): it keeps a tagged answer for the whole tab, and these hold the member's words. */
async function read<T>(path: string): Promise<{ status: number; body: T | null }> {
  const res = await raw(path, { cache: "no-store" }).catch(() => null);
  return { status: res?.status ?? 0, body: res?.ok ? ((await res.json().catch(() => null)) as T | null) : null };
}

export function McpSources() {
  const rev = useSyncExternalStore(subscribeFoldScope, getFoldScopeRev);
  const running = useWorkspaceStore((s) => s.state === "running");
  return <Of key={`${rev} ${running}`} running={running} />;
}

type Send = (path: string, body: object) => Promise<boolean>;

/** A server as a change the Agent took leaves it. */
function accepted(s: Server, path: string, body: { words?: string; on?: boolean }): Server {
  if (path.endsWith("/words")) return { ...s, words: (body.words ?? "").trim() };
  if (path.endsWith("/switch") && body.on === false) return { ...s, on: false, changed: false, vendorChanged: false };
  return s;
}

/** A switch whose sides can be unavailable, which is then said to whoever cannot see it. */
function Toggle({ on, canOn, canOff, label, describedBy, turn }: { on: boolean; canOn: boolean; canOff: boolean; label: string; describedBy?: string; turn(to: boolean): void }) {
  const tr = useT();
  return (
    <div className="seg choice-seg" role="group" aria-label={label} aria-describedby={describedBy}>
      {[true, false].map((to) => (
        <button
          key={String(to)}
          type="button"
          className={"seg-btn" + (to === on ? " seg-btn--active" : "")}
          aria-pressed={to === on}
          aria-describedby={describedBy}
          disabled={to !== on && !(to ? canOn : canOff)}
          onClick={() => {
            if (to !== on) turn(to);
          }}
        >
          {tr(to ? "common.on" : "common.off")}
        </button>
      ))}
    </div>
  );
}

function Of({ running }: { running: boolean }) {
  const tr = useT();
  // Whose list this is: nothing is sent once another user or tenant is signed in.
  const [scope] = useState(getFoldScopeRev);
  // undefined: loading, null: not readable, false: an Agent without the routes.
  const [list, setList] = useState<Servers | null | undefined | false>(undefined);
  // The latest reading failed: what is shown is from an earlier one.
  const [stale, setStale] = useState(false);
  const [saved, setSaved] = useState<Saved[] | null | undefined>(undefined);
  const [savedStale, setSavedStale] = useState(false);
  const [error, setError] = useState<{ server: string; text: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const loads = useRef(0);
  const gone = useRef(false);
  const live = useCallback(() => !gone.current && scope === getFoldScopeRev(), [scope]);

  // Each of the two is shown as soon as it answers, whatever becomes of the other.
  const load = useCallback(async () => {
    if (!live()) return;
    const seq = ++loads.current;
    // An older answer must not put back what a newer one no longer has.
    const current = () => live() && seq === loads.current;
    const servers = async () => {
      const r = await read<Servers>("api/assistant/servers");
      if (!current()) return;
      if (r.body && Array.isArray(r.body.servers)) setList(r.body);
      else if (r.status === 404) setList(false);
      // What was read before stays, with the text being typed in it.
      else setList((had) => had || null);
      setStale(!(r.body && Array.isArray(r.body.servers)) && r.status !== 404);
    };
    const sources = async () => {
      const r = await read<{ sources: Saved[] }>("api/assistant/sources");
      if (!current()) return;
      const ok = !!r.body && Array.isArray(r.body.sources);
      if (ok) setSaved(r.body!.sources);
      else if (r.status === 404) setSaved([]);
      else setSaved((had) => had || null);
      setSavedStale(!ok && r.status !== 404);
    };
    await Promise.all([servers(), sources()]);
  }, [live]);
  useEffect(() => {
    gone.current = false;
    if (running) void load();
    return () => {
      gone.current = true;
    };
  }, [running, load]);

  // Read again while a plan is being made, or while the vendor is not known yet.
  const waiting = !!list && (list.servers.some((s) => s.plan === "planning") || (!list.vendor && list.enabled && list.servers.length > 0));
  useEffect(() => {
    if (!waiting) return;
    const t = setTimeout(() => void load(), POLL);
    return () => clearTimeout(t);
  }, [waiting, list, stale, load]);

  const sendFor = (server: string): Send => async (path, body) => {
    // Asked before every request: a question can have been open while the sign-in changed.
    if (!live()) return false;
    setBusy(true);
    setError(null);
    const r = await apiJSON(path, "POST", body).catch(() => ({ error: {} as ApiError }));
    if (!live()) return false;
    if (r?.error) setError({ server, text: failure(r.error) });
    // What was accepted is put into the list there is, so that it is the one latest picture; the
    // reading that confirms it is not waited for, and it holds no button.
    else setList((had) => had && { ...had, servers: had.servers.map((x) => (x.id === server ? accepted(x, path, body) : x)) });
    setBusy(false);
    void load();
    return !r?.error;
  };

  const retry = (
    <Button small icon="refresh" onClick={() => void load()}>
      {tr("asst.src.retry")}
    </Button>
  );
  const old = !!saved?.length || saved === null;
  // An Agent without the switches still lists what was saved, to be deleted.
  if (list === false && !old) return null;
  return (
    <section className="ds-group asstsrc" data-settings-item="assistant.mcp-sources">
      <h4 className="ds-title">{tr("asst.src.title")}</h4>
      {list !== false && <p className="muted ds-note">{tr("asst.src.note")}</p>}
      {!running ? (
        <p className="muted ds-note">{tr("asst.src.stopped_workspace")}</p>
      ) : (
        <>
          {list === undefined && <p className="muted ds-note">{tr("common.loading")}</p>}
          {stale && (
            <>
              <p className="ds-note asstsrc-warn" role="alert">
                {tr("asst.src.unreadable")}
              </p>
              {retry}
            </>
          )}
          {list && (
            <>
              {!list.enabled && <p className="ds-note asstsrc-warn">{tr("asst.src.tenant_off")}</p>}
              {list.servers.length === 0 && <p className="muted ds-note">{tr("asst.src.no_servers")}</p>}
              <ul className="asstsrc-list">
                {list.servers.map((s) => (
                  <Card
                    key={s.id}
                    server={s}
                    enabled={list.enabled}
                    vendor={list.vendor}
                    busy={busy}
                    error={error?.server === s.id ? error.text : ""}
                    send={sendFor(s.id)}
                    live={live}
                  />
                ))}
              </ul>
              {list.servers.some((s) => s.on && !s.vendorChanged) && list.enabled && list.vendor && (
                <ReadNow servers={list.servers} planning={list.servers.some((s) => s.plan === "planning")} reload={load} live={live} />
              )}
            </>
          )}
          {savedStale && (
            <>
              <p className="ds-note asstsrc-warn">{tr("asst.src.saved_unread")}</p>
              {!stale && retry}
            </>
          )}
          <SavedSources saved={saved ?? []} busy={busy} send={sendFor("")} error={error?.server === "" ? error.text : ""} />
        </>
      )}
    </section>
  );
}

function Card({
  server: s,
  enabled,
  vendor,
  busy,
  error,
  send,
  live,
}: {
  server: Server;
  enabled: boolean;
  vendor?: Destination;
  busy: boolean;
  error: string;
  send: Send;
  live(): boolean;
}) {
  const tr = useT();
  const about = useId();
  const card = useRef<HTMLLIElement>(null);
  // The tool whose row is to take the keyboard once it is drawn.
  const focus = useRef("");
  useEffect(() => {
    if (!focus.current) return;
    const el = card.current?.querySelector<HTMLElement>(`[data-resume="${CSS.escape(focus.current)}"]`);
    if (el) {
      el.focus();
      focus.current = "";
    }
  });
  const name = isolate(s.name);
  // The text as typed, until it is saved; undefined shows the stored one.
  const [draft, setDraft] = useState<string>();
  const [kept, setKept] = useState(false);
  const stored = s.words ?? "";
  const words = draft ?? stored;
  // A consent that is stored stays shown and can be taken back, also while nothing is read under it:
  // the vendor or the definition has changed.
  const consented = s.on || !!s.changed;
  // Read now only while the vendor is known and is the one agreed to.
  const on = s.on && !s.vendorChanged && !!vendor;
  const differs = !!s.changed || !!s.vendorChanged;
  const consent = () => void send("api/assistant/servers/switch", { serverId: s.id, on: true, listed: s.listed, vendor });
  const turn = (to: boolean) => {
    if (to) consent();
    else void send("api/assistant/servers/switch", { serverId: s.id, on: false });
  };
  const save = async () => {
    const sent = words;
    if (!(await send("api/assistant/servers/words", { serverId: s.id, words: sent }))) return;
    setDraft((d) => (d === sent ? undefined : d));
    setKept(true);
  };
  const calls = s.calls ?? [];
  const stopped = s.stopped ?? [];
  return (
    <li ref={card} className="asstsrc-item" aria-label={shown(s.name)}>
      <strong className="asstsrc-name">
        <bdi>{shown(s.name)}</bdi>
      </strong>
      {/* Said before the switch, and tied to it. */}
      <div id={about}>
        {s.changed && <p className="ds-note asstsrc-warn">{tr("asst.src.definition_changed")}</p>}
        {s.vendorChanged && <p className="ds-note asstsrc-warn">{tr("asst.src.vendor_changed")}</p>}
        {s.on && !s.vendorChanged && !vendor && <p className="ds-note asstsrc-warn">{tr("asst.src.vendor_unknown")}</p>}
        {!on && enabled && !(consented && !vendor) && (
          <p className="muted ds-note">{vendor ? tr("asst.src.consent", { to: destinationName(vendor) }) : tr("asst.src.no_vendor")}</p>
        )}
        {s.refreshOnly && <p className="muted ds-note">{tr(`asst.src.refresh_only.${s.refreshOnly === "key_in_header" ? "header" : "local"}`)}</p>}
      </div>
      <div className="asstsrc-actions">
        <Toggle
          on={consented}
          canOn={!busy && enabled && !!vendor}
          canOff={!busy}
          label={tr("asst.src.switch", { server: name })}
          describedBy={about}
          turn={turn}
        />
        {differs && (
          <Button small variant="primary" disabled={busy || !enabled || !vendor} onClick={consent}>
            {tr("asst.src.agree_again")}
          </Button>
        )}
      </div>
      {on && (
        <>
          <label className="asstsrc-field">
            <span>{tr("asst.src.words")}</span>
            <textarea
              {...NO_AUTOFILL}
              value={words}
              rows={2}
              maxLength={WORDS}
              placeholder={tr("asst.src.words_example")}
              onChange={(e) => {
                setKept(false);
                setDraft(e.target.value);
              }}
            />
          </label>
          {draft !== undefined && draft !== stored && (
            <div className="asstsrc-actions">
              <Button small variant="primary" icon="save" disabled={busy} onClick={() => void save()}>
                {tr("common.save")}
              </Button>
              <Button small onClick={() => setDraft(undefined)}>
                {tr("common.cancel")}
              </Button>
            </div>
          )}
          {kept && draft === undefined && (
            <p className="muted ds-note" role="status">
              <span className="codicon codicon-check" aria-hidden="true" /> {tr("asst.src.words_saved")}
            </p>
          )}
          {s.plan && (
            <p className={s.plan === "planning" ? "muted ds-note" : "ds-note asstsrc-warn"} role="status">
              {tMaybe(`asst.src.plan.${s.plan}`) ?? tr("asst.src.plan.failed")}
            </p>
          )}
          {(s.plan === "failed" || s.plan === "done_today" || s.plan === "unfit" || (!!s.planEmpty && s.plan !== "planning")) && (
            <div className="asstsrc-actions">
              {/* The same text stored again asks for a new choice. */}
              <Button small icon="refresh" disabled={busy || !enabled} onClick={() => void send("api/assistant/servers/words", { serverId: s.id, words: stored })}>
                {tr("asst.src.choose_again")}
              </Button>
            </div>
          )}
          {/* Not a heading over nothing: a choice being made, or one that failed, is said above. */}
          {(calls.length > 0 || stopped.length > 0 || !(s.plan === "planning" || (s.plan && s.planEmpty))) && <h5 className="asstsrc-sub">{tr("asst.src.reads")}</h5>}
          {calls.some((c) => c.note) && <p className="muted ds-note">{tr("asst.src.by_model")}</p>}
          {calls.length === 0 && s.plan !== "planning" && !(s.plan && s.planEmpty) && (
            <p className={s.planEmpty ? "ds-note asstsrc-warn" : "muted ds-note"}>
              {s.planEmpty ? tr(`asst.src.empty.${s.planEmpty}`, { n: s.planUnusable ?? 0 }) : tr("asst.src.reads_none")}
            </p>
          )}
          {!!s.planUnusable && s.planEmpty !== "unusable" && s.plan !== "planning" && (
            <p className="ds-note asstsrc-warn">{tr("asst.src.unusable", { n: s.planUnusable })}</p>
          )}
          {!!s.planRejected && s.plan !== "planning" && <p className="ds-note asstsrc-warn">{tr("asst.src.rejected", { n: s.planRejected })}</p>}
          <ul className="asstsrc-list">
            {calls.map((c) => (
              <li key={`${c.tool} ${c.argsText}`} className="asstsrc-call">
                <div className="asstsrc-call-text">
                  <bdi>{c.note ? shown(c.note) : tr("asst.src.no_note", { tool: isolate(c.tool) })}</bdi>
                  <p className="muted ds-note asstsrc-line">
                    {c.lastRun ? tr("asst.src.last_read", { time: when(c.lastRun) }) : tr("asst.src.never_read")}
                  </p>
                  {c.stopped ? (
                    <p className="ds-note asstsrc-warn asstsrc-line">{tr("asst.src.state_stopped", { reason: why(c.stopped) })}</p>
                  ) : c.last ? (
                    <p className="ds-note asstsrc-warn asstsrc-line">{tr("asst.src.state_failed", { reason: why(c.last) })}</p>
                  ) : c.waiting ? (
                    <p className="muted ds-note asstsrc-line">{tr("asst.src.waiting")}</p>
                  ) : null}
                  <details className="asstsrc-raw">
                    <summary>{tr("asst.src.details")}</summary>
                    <code>
                      <bdi>{shown(c.tool)}</bdi>
                    </code>
                    <pre className="asstsrc-pre">{cut(visible(c.argsText, true), 2000)}</pre>
                  </details>
                </div>
                <Button
                  small
                  icon="debug-stop"
                  disabled={busy}
                  aria-label={`${tr("asst.src.stop")}: ${c.note ? `${isolate(c.note)} (${isolate(c.tool)})` : isolate(c.tool)}`}
                  onClick={() => {
                    focus.current = c.tool;
                    void send("api/assistant/servers/stop", { serverId: s.id, tool: c.tool, stop: true });
                  }}
                >
                  {tr("asst.src.stop")}
                </Button>
              </li>
            ))}
            {stopped.map((tool) => {
              const note = s.stoppedNotes?.[tool];
              return (
                <li key={tool} className="asstsrc-call">
                  <div className="asstsrc-call-text muted">
                    <bdi>{note ? shown(note) : tr("asst.src.stopped_one")}</bdi>
                    <p className="muted ds-note asstsrc-line">{tr("asst.src.stopped_by_you")}</p>
                    <details className="asstsrc-raw">
                      <summary>{tr("asst.src.details")}</summary>
                      <code>
                        <bdi>{shown(tool)}</bdi>
                      </code>
                    </details>
                  </div>
                  <Button
                    small
                    icon="play"
                    data-resume={tool}
                    disabled={busy || !enabled}
                    aria-label={`${tr("asst.src.resume")}: ${note ? `${isolate(note)} (${isolate(tool)})` : isolate(tool)}`}
                    onClick={() => void send("api/assistant/servers/stop", { serverId: s.id, tool, stop: false })}
                  >
                    {tr("asst.src.resume")}
                  </Button>
                </li>
              );
            })}
          </ul>
          <Undeclared server={s} enabled={enabled} busy={busy} send={send} live={live} />
        </>
      )}
      {error && (
        <p className="ds-note asstsrc-warn" role="alert">
          {error}
        </p>
      )}
    </li>
  );
}

/** The tools that do not say whether they only read: off until the member allows each. Listing them
 *  starts the server, so it is asked only when the member opens this. */
function Undeclared({ server: s, enabled, busy, send, live }: { server: Server; enabled: boolean; busy: boolean; send: Send; live(): boolean }) {
  const tr = useT();
  const note = useId();
  const [open, setOpen] = useState(false);
  const [tools, setTools] = useState<Tool[] | null>(null);
  const [error, setError] = useState("");
  const [asking, setAsking] = useState(false);
  // Counts the changes tried here: after each the list is read again, refused or not.
  const [tried, setTried] = useState(0);
  const asks = useRef(0);
  const shut = useRef(false);
  const load = useCallback(async () => {
    if (shut.current || !live()) return;
    const n = ++asks.current;
    setAsking(true);
    setError("");
    const r = await api("api/assistant/sources/tools", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ serverId: s.id, listed: s.listed }),
    }).catch(() => ({ error: {} as ApiError }));
    if (shut.current || !live() || n !== asks.current) return;
    setAsking(false);
    if (r?.error || !Array.isArray(r?.tools)) {
      setTools(null);
      setError(r?.error ? failure(r.error) : tr("asst.src.why.failed"));
    } else setTools((r.tools as Tool[]).filter((t) => t.declared === "undeclared"));
  }, [s.id, s.listed, live, tr]);
  const allowed = (s.allowed ?? []).join("\n");
  useEffect(() => {
    shut.current = false;
    if (open) void load();
    return () => {
      shut.current = true;
    };
    // Again when the server or the allowances are no longer what the list was made with.
  }, [open, s.listed, allowed, tried]);
  const set = (t: Tool, allow: boolean) =>
    void send("api/assistant/servers/allow", { serverId: s.id, tool: t.name, allow, listed: t.listed }).then(() => setTried((n) => n + 1));
  return (
    <details className="asstsrc-raw" onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary>{tr("asst.src.undeclared")}</summary>
      <p id={note} className="muted ds-note">
        {tr("asst.src.undeclared_note")}
      </p>
      {asking && (
        <p className="muted ds-note" role="status">
          {tr("common.loading")}
        </p>
      )}
      {error && (
        <>
          <p className="ds-note asstsrc-warn" role="alert">
            {error}
          </p>
          <Button small icon="refresh" onClick={() => void load()}>
            {tr("asst.src.retry")}
          </Button>
        </>
      )}
      {tools?.length === 0 && <p className="muted ds-note">{tr("asst.src.undeclared_none")}</p>}
      <ul className="asstsrc-list">
        {tools?.map((t) => (
          <li key={t.name} className="asstsrc-call">
            <div className="asstsrc-call-text">
              <code>
                <bdi>{shown(t.name)}</bdi>
              </code>
              {t.outdated && <p className="ds-note asstsrc-warn asstsrc-line">{tr("asst.src.outdated")}</p>}
            </div>
            {t.outdated && (
              <>
                <Button small disabled={busy || asking || !enabled} onClick={() => set(t, true)}>
                  {tr("asst.src.allow_again")}
                </Button>
                <Button small disabled={busy} aria-label={`${tr("asst.src.withdraw")}: ${isolate(t.name)}`} onClick={() => set(t, false)}>
                  {tr("asst.src.withdraw")}
                </Button>
              </>
            )}
            <Toggle
              on={!!t.allowed}
              canOn={!busy && !asking && enabled}
              canOff={!busy && !asking}
              label={tr("asst.src.allow", { tool: isolate(t.name) })}
              describedBy={note}
              turn={(allow) => set(t, allow)}
            />
          </li>
        ))}
        {/* Allowances of tools that are not in this list any more: gone, or declaring something now. */}
        {tools &&
          (s.allowed ?? [])
            .filter((name) => !tools.some((t) => t.name === name))
            .map((name) => (
              <li key={name} className="asstsrc-call">
                <div className="asstsrc-call-text">
                  <code>
                    <bdi>{shown(name)}</bdi>
                  </code>
                  <p className="muted ds-note asstsrc-line">{tr("asst.src.held")}</p>
                </div>
                <Button small disabled={busy} aria-label={`${tr("asst.src.withdraw")}: ${isolate(name)}`} onClick={() => set({ name, declared: "" }, false)}>
                  {tr("asst.src.withdraw")}
                </Button>
              </li>
            ))}
      </ul>
    </details>
  );
}

/** How many times, POLL apart, a summary being made is looked at before the button stops waiting. */
const READ_POLLS = 100;

/** Why a server that is on reads nothing, "" when it reads something or is still being looked at. */
function emptyReason(s: Server, tr: ReturnType<typeof useT>): string {
  if (!s.on || s.vendorChanged || s.plan === "planning" || (s.calls?.length ?? 0) > 0) return "";
  // What became of the latest choice goes before the stored one, which is then an older one.
  if (s.plan) return tMaybe(`asst.src.plan.${s.plan}`) ?? tr("asst.src.plan.failed");
  return s.planEmpty ? tr(`asst.src.empty.${s.planEmpty}`, { n: s.planUnusable ?? 0 }) : "";
}

// "failed" is a press that was not taken, "broke" a summary that could not be made.
type Reading = "" | "reading" | "done" | "nothing" | "slow" | "failed" | "broke";

/** "New summary" from here: what is chosen is read at once, and the Assistant writes about it. The
 *  button keeps its progress until the result or the reason is there. */
function ReadNow({ servers, planning, reload, live }: { servers: Server[]; planning: boolean; reload(): Promise<void>; live(): boolean }) {
  const tr = useT();
  const [state, setState] = useState<Reading>("");
  const [problems, setProblems] = useState<SourceProblem[]>([]);
  // The summary being made, and how often it may still be looked at.
  const [following, setFollowing] = useState<{ id: string; left: number } | null>(null);
  const finish = useCallback(
    async (found?: Found) => {
      await reload();
      if (!live()) return;
      setFollowing(null);
      setProblems(found?.problems ?? []);
      setState(!found ? "nothing" : found.state === "failed" ? "broke" : found.reads === 0 ? "nothing" : "done");
    },
    [reload, live],
  );
  useEffect(() => {
    if (!following) return;
    const t = setTimeout(async () => {
      if (!live()) return;
      // The list too: it says how far the choosing is.
      void reload();
      const m = await assistantMessage(following.id).catch(() => null);
      if (!live()) return;
      if (m && !("error" in m) && m.found?.state !== "writing") return void finish(m.found);
      if (following.left > 1) return setFollowing({ id: following.id, left: following.left - 1 });
      setFollowing(null);
      setState("slow");
    }, POLL);
    return () => clearTimeout(t);
  }, [following, reload, live, finish]);
  const ask = async () => {
    if (!live()) return;
    setState("reading");
    setProblems([]);
    // Not randomUUID: it needs a secure context.
    const press = Array.from(crypto.getRandomValues(new Uint8Array(12)), (b) => b.toString(16).padStart(2, "0")).join("");
    const r = await assistantMain(press).catch(() => null);
    if (!live()) return;
    if (!r || "error" in r || r.workspace !== "read") return setState("failed");
    const m = r.messages?.find((x) => x.press === press);
    if (m?.found?.state === "writing") return setFollowing({ id: m.id, left: READ_POLLS });
    await finish(m?.found);
  };
  const over = state !== "" && state !== "reading";
  const reasons = over ? servers.map((s) => ({ server: s, why: emptyReason(s, tr) })).filter((x) => x.why) : [];
  return (
    <div className="asstsrc-now">
      <Button small icon={state === "reading" ? "loading" : "sparkle"} disabled={planning || state === "reading"} aria-busy={state === "reading"} onClick={() => void ask()}>
        {tr(state === "reading" ? "asst.src.reading" : "asst.src.read_now")}
      </Button>
      <div role="status">
        <p className={state === "failed" || state === "broke" ? "ds-note asstsrc-warn" : "muted ds-note"}>{tr(`asst.src.read.${state || "when"}`)}</p>
        {problems.map((p, i) => (
          <p key={i} className="ds-note asstsrc-warn asstsrc-line">
            {tr("asst.src.read.problem", { server: isolate(p.server ?? ""), reason: why(p.reason ?? "") })}
          </p>
        ))}
        {reasons.map((x) => (
          <p key={x.server.id} className="ds-note asstsrc-warn asstsrc-line">
            {tr("asst.src.read.problem", { server: isolate(x.server.name), reason: x.why })}
          </p>
        ))}
      </div>
    </div>
  );
}

function SavedSources({ saved, busy, send, error }: { saved: Saved[]; busy: boolean; send: Send; error: string }) {
  const tr = useT();
  const confirm = useConfirm();
  const root = useRef<HTMLDivElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  // The row to take the keyboard after one was deleted.
  const next = useRef(-1);
  useEffect(() => {
    if (next.current < 0) return;
    const rows = root.current?.querySelectorAll<HTMLElement>("[data-delete]");
    (rows?.[Math.min(next.current, rows.length - 1)] ?? heading.current)?.focus();
    next.current = -1;
  }, [saved]);
  const remove = async (x: Saved) => {
    const yes = await confirm({
      title: tr("asst.src.delete_title"),
      body: tr("asst.src.delete_body", { server: isolate(x.server), tool: isolate(x.tool) }),
      confirmLabel: tr("asst.src.delete"),
      danger: true,
    });
    if (!yes) return;
    next.current = saved.findIndex((y) => y.id === x.id);
    await send("api/assistant/sources/delete", { id: x.id });
  };
  if (saved.length === 0 && next.current < 0) return null;
  return (
    <div ref={root}>
      <h5 ref={heading} tabIndex={-1} className="asstsrc-sub">
        {tr("asst.src.saved")}
      </h5>
      <p className="muted ds-note">{tr("asst.src.saved_note")}</p>
      <ul className="asstsrc-list">
        {saved.map((x) => (
          <li key={x.id} className="asstsrc-call">
            <div className="asstsrc-call-text">
              <bdi>{shown(x.server)}</bdi>{" "}
              <code>
                <bdi>{shown(x.tool)}</bdi>
              </code>
              <p className="muted ds-note asstsrc-line">
                {x.stopped
                  ? tr("asst.src.state_stopped", { reason: why(x.stopped) })
                  : x.lastRun
                    ? tr("asst.src.last_read", { time: when(x.lastRun) })
                    : tr("asst.src.never_read")}
              </p>
            </div>
            <Button
              small
              icon="trash"
              data-delete=""
              disabled={busy}
              aria-label={`${tr("asst.src.delete")}: ${isolate(x.server)} ${isolate(x.tool)}`}
              onClick={() => void remove(x)}
            >
              {tr("asst.src.delete")}
            </Button>
          </li>
        ))}
      </ul>
      {error && (
        <p className="ds-note asstsrc-warn" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}
