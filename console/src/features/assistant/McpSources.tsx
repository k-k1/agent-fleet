// Settings > Assistant: what the Assistant reads from the member's MCP servers (ADR 0159 decision 7),
// over the Agent's /assistant/servers routes. One switch and one free text a server; nothing else is
// typed. A server's names and the model's lines are other people's text: drawn as text, cut, never
// as a link.
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { api, apiJSON, errText, raw } from "../../core/api/client.ts";
import type { ApiError } from "../../core/api/client.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import { tMaybe, useT } from "../../lib/i18n/index.ts";
import { Button } from "../../ui/Button.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { OnOff } from "../settings/parts/controls.tsx";
import type { Destination } from "./api.ts";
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
  calls?: PlannedCall[];
  plan?: string;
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

const when = (seconds: number): string => new Date(seconds * 1000).toLocaleString();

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

function Of({ running }: { running: boolean }) {
  const tr = useT();
  // undefined: loading, null: not readable, false: an Agent without the routes.
  const [list, setList] = useState<Servers | null | undefined | false>(undefined);
  const [saved, setSaved] = useState<Saved[]>([]);
  const [error, setError] = useState<{ server: string; text: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const loads = useRef(0);
  const gone = useRef(false);

  const load = useCallback(async () => {
    const seq = ++loads.current;
    const [servers, sources] = await Promise.all([
      read<Servers>("api/assistant/servers"),
      read<{ sources: Saved[] }>("api/assistant/sources"),
    ]);
    // An older answer must not put back what a newer one no longer has.
    if (gone.current || seq !== loads.current) return;
    if (servers.body && Array.isArray(servers.body.servers)) setList(servers.body);
    else setList(servers.status === 404 ? false : null);
    if (sources.body && Array.isArray(sources.body.sources)) setSaved(sources.body.sources);
  }, []);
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
  }, [waiting, list, load]);

  const sendFor = (server: string): Send => async (path, body) => {
    setBusy(true);
    setError(null);
    const r = await apiJSON(path, "POST", body).catch(() => ({ error: {} as ApiError }));
    if (gone.current) return false;
    if (r?.error) setError({ server, text: failure(r.error) });
    await load();
    if (!gone.current) setBusy(false);
    return !r?.error;
  };

  if (list === false) return null;
  return (
    <section className="ds-group asstsrc" data-settings-item="assistant.mcp-sources">
      <h4 className="ds-title">{tr("asst.src.title")}</h4>
      <p className="muted ds-note">{tr("asst.src.note")}</p>
      {!running ? (
        <p className="muted ds-note">{tr("asst.src.stopped_workspace")}</p>
      ) : list === undefined ? (
        <p className="muted ds-note">{tr("common.loading")}</p>
      ) : list === null ? (
        <>
          <p className="muted ds-note">{tr("asst.src.unreadable")}</p>
          <Button small icon="refresh" onClick={() => void load()}>
            {tr("asst.src.retry")}
          </Button>
        </>
      ) : (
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
              />
            ))}
          </ul>
          <SavedSources saved={saved} busy={busy} send={sendFor("")} error={error?.server === "" ? error.text : ""} />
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
}: {
  server: Server;
  enabled: boolean;
  vendor?: Destination;
  busy: boolean;
  error: string;
  send: Send;
}) {
  const tr = useT();
  const name = isolate(s.name);
  // The text as typed, until it is saved; undefined shows the stored one.
  const [draft, setDraft] = useState<string>();
  const words = draft ?? s.words ?? "";
  const on = s.on && !s.vendorChanged;
  const turn = (to: boolean) => {
    if (to === on || busy || (to && (!vendor || !enabled))) return;
    void send("api/assistant/servers/switch", to ? { serverId: s.id, on: true, listed: s.listed, vendor } : { serverId: s.id, on: false });
  };
  const save = async () => {
    const sent = words;
    if (await send("api/assistant/servers/words", { serverId: s.id, words: sent })) setDraft((d) => (d === sent ? undefined : d));
  };
  const calls = s.calls ?? [];
  const stopped = s.stopped ?? [];
  return (
    <li className="asstsrc-item" aria-label={shown(s.name)}>
      <div className="asstsrc-head">
        <strong className="asstsrc-name">
          <bdi>{shown(s.name)}</bdi>
        </strong>
        <div role="group" aria-label={tr("asst.src.switch", { server: name })}>
          <OnOff value={on} onChange={turn} />
        </div>
      </div>
      {s.changed && <p className="ds-note asstsrc-warn">{tr("asst.src.definition_changed")}</p>}
      {s.vendorChanged && <p className="ds-note asstsrc-warn">{tr("asst.src.vendor_changed")}</p>}
      {!on && enabled && (
        <p className="muted ds-note">{vendor ? tr("asst.src.consent", { to: destinationName(vendor) }) : tr("asst.src.no_vendor")}</p>
      )}
      {s.refreshOnly && <p className="muted ds-note">{tr(`asst.src.refresh_only.${s.refreshOnly === "key_in_header" ? "header" : "local"}`)}</p>}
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
              onChange={(e) => setDraft(e.target.value)}
            />
          </label>
          {draft !== undefined && draft !== (s.words ?? "") && (
            <div className="asstsrc-actions">
              <Button small variant="primary" icon="save" disabled={busy} onClick={() => void save()}>
                {tr("common.save")}
              </Button>
              <Button small onClick={() => setDraft(undefined)}>
                {tr("common.cancel")}
              </Button>
            </div>
          )}
          {s.plan && (
            <p className={s.plan === "planning" ? "muted ds-note" : "ds-note asstsrc-warn"} role="status">
              {tMaybe(`asst.src.plan.${s.plan}`) ?? tr("asst.src.plan.failed")}
            </p>
          )}
          <h5 className="asstsrc-sub">{tr("asst.src.reads")}</h5>
          {calls.length === 0 && s.plan !== "planning" && <p className="muted ds-note">{tr("asst.src.reads_none")}</p>}
          <ul className="asstsrc-list">
            {calls.map((c, i) => (
              <li key={i} className="asstsrc-call">
                <div className="asstsrc-call-text">
                  <bdi>{c.note ? shown(c.note) : tr("asst.src.no_note", { tool: isolate(c.tool) })}</bdi>
                  <p className="muted ds-note">
                    {c.lastRun ? tr("asst.src.last_read", { time: when(c.lastRun) }) : tr("asst.src.never_read")}
                    {c.note ? ` · ${tr("asst.src.by_model")}` : ""}
                  </p>
                  {c.stopped ? (
                    <p className="ds-note asstsrc-warn">{tr("asst.src.state_stopped", { reason: why(c.stopped) })}</p>
                  ) : c.last ? (
                    <p className="ds-note asstsrc-warn">{tr("asst.src.state_failed", { reason: why(c.last) })}</p>
                  ) : c.waiting ? (
                    <p className="muted ds-note">{tr("asst.src.waiting")}</p>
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
                  aria-label={`${tr("asst.src.stop")}: ${c.note ? isolate(c.note) : isolate(c.tool)}`}
                  onClick={() => void send("api/assistant/servers/stop", { serverId: s.id, tool: c.tool, stop: true })}
                >
                  {tr("asst.src.stop")}
                </Button>
              </li>
            ))}
            {stopped.map((tool) => (
              <li key={tool} className="asstsrc-call">
                <div className="asstsrc-call-text muted">
                  {tr("asst.src.stopped_tool")} <bdi>{shown(tool)}</bdi>
                </div>
                <Button
                  small
                  icon="play"
                  disabled={busy}
                  aria-label={`${tr("asst.src.resume")}: ${isolate(tool)}`}
                  onClick={() => void send("api/assistant/servers/stop", { serverId: s.id, tool, stop: false })}
                >
                  {tr("asst.src.resume")}
                </Button>
              </li>
            ))}
          </ul>
          <Undeclared server={s} busy={busy} send={send} />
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
function Undeclared({ server: s, busy, send }: { server: Server; busy: boolean; send: Send }) {
  const tr = useT();
  const [tools, setTools] = useState<Tool[] | null>(null);
  const [error, setError] = useState("");
  const [asking, setAsking] = useState(false);
  const asks = useRef(0);
  const load = async () => {
    const n = ++asks.current;
    setAsking(true);
    setError("");
    const r = await api("api/assistant/sources/tools", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ serverId: s.id, listed: s.listed }),
    }).catch(() => ({ error: {} as ApiError }));
    if (n !== asks.current) return;
    setAsking(false);
    if (r?.error || !Array.isArray(r?.tools)) setError(r?.error ? failure(r.error) : tr("asst.src.why.failed"));
    else setTools((r.tools as Tool[]).filter((t) => t.declared === "undeclared"));
  };
  const allowed = s.allowed ?? [];
  return (
    <details
      className="asstsrc-raw"
      onToggle={(e) => {
        if (e.currentTarget.open && !tools && !asking) void load();
      }}
    >
      <summary>{tr("asst.src.undeclared")}</summary>
      <p className="muted ds-note">{tr("asst.src.undeclared_note")}</p>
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
            <code className="asstsrc-call-text">
              <bdi>{shown(t.name)}</bdi>
            </code>
            <div role="group" aria-label={tr("asst.src.allow", { tool: isolate(t.name) })}>
              <OnOff
                value={allowed.includes(t.name)}
                onChange={(allow) => {
                  if (busy || allow === allowed.includes(t.name)) return;
                  void send("api/assistant/servers/allow", { serverId: s.id, tool: t.name, allow, listed: t.listed }).then((ok) => {
                    // What was listed is not what the server has now.
                    if (!ok) void load();
                  });
                }}
              />
            </div>
          </li>
        ))}
      </ul>
    </details>
  );
}

function SavedSources({ saved, busy, send, error }: { saved: Saved[]; busy: boolean; send: Send; error: string }) {
  const tr = useT();
  const confirm = useConfirm();
  const remove = async (x: Saved) => {
    const yes = await confirm({
      title: tr("asst.src.delete_title"),
      body: tr("asst.src.delete_body", { server: isolate(x.server), tool: isolate(x.tool) }),
      confirmLabel: tr("asst.src.delete"),
      danger: true,
    });
    if (yes) await send("api/assistant/sources/delete", { id: x.id });
  };
  if (saved.length === 0) return null;
  return (
    <>
      <h5 className="asstsrc-sub">{tr("asst.src.saved")}</h5>
      <p className="muted ds-note">{tr("asst.src.saved_note")}</p>
      <ul className="asstsrc-list">
        {saved.map((x) => (
          <li key={x.id} className="asstsrc-call">
            <div className="asstsrc-call-text">
              <bdi>{shown(x.server)}</bdi>{" "}
              <code>
                <bdi>{shown(x.tool)}</bdi>
              </code>
              <p className="muted ds-note">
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
    </>
  );
}
