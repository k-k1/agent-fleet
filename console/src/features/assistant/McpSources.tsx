// Settings > Assistant: the member's MCP sources (ADR 0159 decision 7), over the Agent's
// /assistant/sources routes. A server's names, schema and answers are other people's text: drawn as
// text, cut, never as a link. Arguments and results can hold secrets: they live in this component's
// state only, and go to the Agent in a request body.
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { api, apiJSON, errText, raw } from "../../core/api/client.ts";
import type { ApiError } from "../../core/api/client.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import { tMaybe, useT } from "../../lib/i18n/index.ts";
import { Button } from "../../ui/Button.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { assistantVoice } from "./api.ts";
import { destinationName } from "./FirstMessage.tsx";
import "./McpSources.css";

export interface McpSource {
  id: string;
  serverId: string;
  server: string;
  tool: string;
  args?: unknown;
  /** args as the Agent wrote it: parsing rounds a long number. */
  argsText?: string;
  readOnly?: boolean;
  stopped?: string;
  last?: string;
  lastRun?: number;
  refreshOnly?: string;
}

interface Offered {
  id: string;
  name: string;
  refreshOnly?: string;
  /** Goes back when the tools are asked for: they come only from the server as named here. */
  listed?: string;
}

interface Listed {
  sources: McpSource[];
  /** Absent from an Agent that cannot say which servers a source may name, and null from one that
   *  could not read them (serversUnread). */
  servers?: Offered[] | null;
  serversUnread?: boolean;
  enabled: boolean;
}

interface Tool {
  name: string;
  declared: string;
  /** Goes back with a run: the Agent sends nothing if what the list showed has changed. */
  listed?: string;
  inputSchema?: unknown;
}

interface Ran {
  runId: string;
  args: unknown;
  argsText?: string;
  keyedBy: string;
  records: { key: string; text?: string; withheld?: boolean }[];
  truncated?: boolean;
  declared: string;
  refreshOnly?: string;
}

/** Who receives the results: not known (yet, or it could not be asked), nobody now, or a name. */
interface Dest {
  state: "unknown" | "none" | "to";
  name: string;
}
const UNKNOWN: Dest = { state: "unknown", name: "" };
const destKey = (d: Dest): string => `${d.state}:${d.name}`;

async function readDest(): Promise<Dest> {
  const v = await assistantVoice().catch(() => null);
  if (!v || !("seen" in v) || v.checking) return UNKNOWN;
  return v.to ? { state: "to", name: destinationName(v.to) } : { state: "none", name: "" };
}

const NAME = 200;
const TEXT = 2001;
const SCHEMA = 4000;

/** Another party's text as it is drawn: a control or an invisible character would reorder or hide the
 *  words around it, so it is written out. A request is made with the original. */
const visible = (s: string, lines = false): string =>
  s.replace(/[\p{Cc}\p{Cf}\u2028\u2029]/gu, (c) => (lines && (c === "\n" || c === "\t") ? c : `\\u{${c.codePointAt(0)!.toString(16)}}`));

/** The first n code points. */
const cut = (s: string, n: number): string => {
  const head = Array.from(s.slice(0, 2 * n + 2));
  return head.length > n ? head.slice(0, n).join("") + "…" : s;
};

const shown = (s: string): string => cut(visible(s), NAME);
const block = (s: string, n: number): string => cut(visible(s, true), n);
/** For a name inside a sentence or an option, where no element can set it apart. */
const isolate = (s: string): string => `\u2068${shown(s)}\u2069`;

const json = (v: unknown, space?: number): string => JSON.stringify(v ?? {}, null, space);

/** The words for why a call, a save or a source stopped. The Agent sends a code, never a server's text. */
const why = (reason: string): string => tMaybe(`asst.src.why.${reason}`) ?? tMaybe("asst.src.why.call_failed")!;

const failure = (e: ApiError): string =>
  (e.code?.startsWith("assistant_source_") && tMaybe(`asst.src.why.${e.code.slice("assistant_source_".length)}`)) || errText(e);

/** A button that is disabled while its request runs drops the keyboard to the page; this takes it back. */
const takeLost = (el: HTMLElement | null) => {
  if (el && (document.activeElement === null || document.activeElement === document.body)) el.focus();
};

const argsOf = (x: { args?: unknown; argsText?: string }): string => x.argsText ?? json(x.args);

/** The Agent refuses a longer tool name. */
const tooLong = (name: string): boolean => new TextEncoder().encode(name).length > 200;

/** The request's body with the arguments as typed, so that a long number is not rounded on the way. */
const body = (head: object, args: string): string => `${JSON.stringify(head).slice(0, -1)},"args":${args.trim() || "{}"}}`;

const post = (path: string, text: string, signal: AbortSignal) =>
  api(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: text, signal });

function argsObject(text: string): boolean {
  try {
    const v: unknown = JSON.parse(text.trim() || "{}");
    return typeof v === "object" && v !== null && !Array.isArray(v);
  } catch {
    return false;
  }
}

export function McpSources() {
  const rev = useSyncExternalStore(subscribeFoldScope, getFoldScopeRev);
  const running = useWorkspaceStore((s) => s.state === "running");
  return <Of key={`${rev} ${running}`} running={running} />;
}

function Of({ running }: { running: boolean }) {
  const tr = useT();
  const confirm = useConfirm();
  // undefined: loading, null: not readable, false: an Agent without the routes.
  const [listed, setListed] = useState<Listed | null | undefined | false>(undefined);
  const [dest, setDest] = useState<Dest | null>(null); // null: being asked
  const [saving, setSaving] = useState(false);
  const [editing, setEditing] = useState<{ source?: McpSource; n: number } | null>(null);
  const [error, setError] = useState("");
  const [deleting, setDeleting] = useState(false);
  const add = useRef<HTMLButtonElement>(null);
  const section = useRef<HTMLElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const opener = useRef<HTMLElement | null>(null);
  const loads = useRef(0);
  const asks = useRef(0);
  // One delete, from its question on, or one save at a time: never both.
  const deletes = useRef(false);
  const saves = useRef(false);
  const gone = useRef(false);

  // Not through api(): it keeps a tagged answer for the whole tab, and the list holds arguments.
  const load = useCallback(async () => {
    const seq = ++loads.current;
    const res = await raw("api/assistant/sources", { cache: "no-store" }).catch(() => null);
    const r: unknown = res?.ok ? await res.json().catch(() => null) : null;
    // An older answer must not put back what a newer one no longer has.
    if (gone.current || seq !== loads.current) return;
    if (r && Array.isArray((r as Listed).sources)) setListed(r as Listed);
    else setListed(res?.status === 404 ? false : null);
  }, []);
  // wanted: whether what asked is still on screen. Only the latest question is shown.
  const askDest = useCallback(async (wanted: () => boolean = () => true) => {
    const n = ++asks.current;
    const d = await readDest();
    if (!gone.current && n === asks.current && wanted()) setDest(d);
    return d;
  }, []);
  useEffect(() => {
    gone.current = false;
    if (running) {
      void load();
      void askDest();
    }
    return () => {
      gone.current = true;
    };
  }, [running, load, askDest]);

  const onSaving = useCallback((on: boolean) => {
    saves.current = on;
    setSaving(on);
  }, []);
  const deletePending = useCallback(() => deletes.current, []);
  const remove = async (s: McpSource) => {
    if (deletes.current || saves.current) return;
    deletes.current = true;
    setDeleting(true);
    const done = () => {
      deletes.current = false;
      setDeleting(false);
    };
    const yes = await confirm({
      title: tr("asst.src.delete_title"),
      body: tr("asst.src.delete_body", { server: isolate(s.server), tool: isolate(s.tool) }),
      confirmLabel: tr("asst.src.delete"),
      danger: true,
    });
    if (!yes || gone.current) return done();
    const at = (listed || null)?.sources.findIndex((x) => x.id === s.id) ?? 0;
    setError("");
    const r = await apiJSON("api/assistant/sources/delete", "POST", { id: s.id }).catch(() => ({ error: {} as ApiError }));
    if (gone.current) return;
    // One that another tab has deleted is gone, which is what was asked.
    if (r?.error && r.error.code !== "assistant_source_not_found") setError(failure(r.error));
    setEditing((cur) => (cur?.source?.id === s.id ? null : cur));
    await load();
    done();
    // The row went with its button: the next one's, else the one before it.
    setTimeout(() => {
      const rows = section.current?.querySelectorAll<HTMLElement>("[data-delete]");
      takeLost(rows?.[Math.min(at, rows.length - 1)] ?? add.current ?? heading.current);
    }, 0);
  };

  const open = (source: McpSource | undefined, from: HTMLElement) => {
    opener.current = from;
    setEditing({ source, n: (editing?.n ?? 0) + 1 });
  };
  const close = () => {
    setEditing(null);
    setSaving(false);
    // The form is gone: the keyboard goes on from the button that opened it.
    setTimeout(() => takeLost(opener.current?.isConnected ? opener.current : (add.current ?? heading.current)), 0);
  };

  if (listed === false) return null;
  return (
    <section ref={section} className="ds-group asstsrc" data-settings-item="assistant.mcp-sources">
      <h4 ref={heading} tabIndex={-1} className="ds-title">{tr("asst.src.title")}</h4>
      <p className="muted ds-note">{tr("asst.src.note")}</p>
      {!running ? (
        <p className="muted ds-note">{tr("asst.src.stopped_workspace")}</p>
      ) : listed === undefined ? (
        <p className="muted ds-note">{tr("common.loading")}</p>
      ) : listed === null ? (
        <>
          <p className="muted ds-note">{tr("asst.src.unreadable")}</p>
          <Button small icon="refresh" onClick={() => void load()}>
            {tr("asst.src.retry")}
          </Button>
        </>
      ) : (
        <>
          {!listed.enabled && <p className="ds-note asstsrc-warn">{tr("asst.src.tenant_off")}</p>}
          {listed.sources.length === 0 && listed.enabled && <p className="muted ds-note">{tr("asst.src.none")}</p>}
          {listed.sources.length > 0 && (
            <ul className="asstsrc-list">
              {listed.sources.map((s) => (
                <li key={s.id} className="asstsrc-item">
                  <div className="asstsrc-name">
                    <strong>
                      <bdi>{shown(s.server)}</bdi>
                    </strong>{" "}
                    <code>
                      <bdi>{shown(s.tool)}</bdi>
                    </code>
                  </div>
                  <pre className="asstsrc-pre">{block(argsOf(s), TEXT)}</pre>
                  <p className="muted ds-note">
                    {s.lastRun ? tr("asst.src.last_read", { time: new Date(s.lastRun * 1000).toLocaleString() }) : tr("asst.src.never_read")}
                  </p>
                  {s.stopped ? (
                    <p className="ds-note asstsrc-warn">{tr("asst.src.state_stopped", { reason: why(s.stopped) })}</p>
                  ) : s.last ? (
                    <p className="ds-note asstsrc-warn">{tr("asst.src.state_failed", { reason: why(s.last) })}</p>
                  ) : (
                    <p className="muted ds-note">{tr("asst.src.state_ok")}</p>
                  )}
                  {s.refreshOnly && <p className="muted ds-note">{tr(`asst.src.refresh_only.${s.refreshOnly === "key_in_header" ? "header" : "local"}`)}</p>}
                  <div className="asstsrc-actions">
                    {listed.enabled && listed.servers && (
                      <Button
                        small
                        icon="play"
                        disabled={saving}
                        aria-label={`${tr("asst.src.again")}: ${isolate(s.server)} ${isolate(s.tool)}`}
                        onClick={(e) => open(s, e.currentTarget)}
                      >
                        {tr("asst.src.again")}
                      </Button>
                    )}
                    <Button
                      small
                      icon="trash"
                      data-delete=""
                      disabled={saving || deleting}
                      aria-label={`${tr("asst.src.delete")}: ${isolate(s.server)} ${isolate(s.tool)}`}
                      onClick={() => void remove(s)}
                    >
                      {tr("asst.src.delete")}
                    </Button>
                  </div>
                </li>
              ))}
            </ul>
          )}
          {error && (
            <p className="ds-note asstsrc-warn" role="alert">
              {error}
            </p>
          )}
          {listed.enabled &&
            (!listed.servers ? (
              listed.serversUnread ? (
                <>
                  <p className="ds-note asstsrc-warn">{tr("asst.src.servers_unread")}</p>
                  <Button small icon="refresh" onClick={() => void load()}>
                    {tr("asst.src.retry")}
                  </Button>
                </>
              ) : (
                <p className="muted ds-note">{tr("asst.src.old_agent")}</p>
              )
            ) : editing ? (
              <Form
                key={editing.n}
                servers={listed.servers}
                source={editing.source}
                dest={dest}
                askDest={askDest}
                onSaving={onSaving}
                deleting={deleting}
                deletePending={deletePending}
                reload={load}
                onClose={close}
                onSaved={() => {
                  close();
                  void load();
                }}
              />
            ) : (
              <button type="button" ref={add} className="ui-btn ui-btn-default ui-btn-sm" onClick={(e) => open(undefined, e.currentTarget)}>
                <span className="codicon codicon-add" aria-hidden="true" />
                {tr("asst.src.add")}
              </button>
            ))}
        </>
      )}
    </section>
  );
}

function Form({
  servers,
  source,
  dest,
  askDest,
  onSaving,
  deleting,
  deletePending,
  reload,
  onClose,
  onSaved,
}: {
  servers: Offered[];
  source?: McpSource;
  dest: Dest | null;
  askDest(wanted?: () => boolean): Promise<Dest>;
  onSaving(on: boolean): void;
  /** A delete is under way: nothing is saved beside it. */
  deleting: boolean;
  deletePending(): boolean;
  /** Reads the list again: the servers it names have changed. */
  reload(): Promise<void>;
  onClose(): void;
  onSaved(): void;
}) {
  const tr = useT();
  const [serverId, setServerId] = useState(() => (source && servers.some((s) => s.id === source.serverId) ? source.serverId : ""));
  const [tools, setTools] = useState<Tool[] | null>(null);
  const [tool, setTool] = useState(source?.tool ?? "");
  const [args, setArgs] = useState(() => (source ? argsOf(source) : "{}"));
  const [readOnly, setReadOnly] = useState(false);
  // to: the destination that was on screen when the run was made.
  const [ran, setRan] = useState<(Ran & { to: string }) | null>(null);
  const [busy, setBusy] = useState<"" | "tools" | "run" | "save">("");
  const [error, setError] = useState("");
  const call = useRef<AbortController | null>(null);
  const first = useRef<HTMLSelectElement>(null);
  const alive = useRef(true);
  const result = useRef<HTMLDivElement>(null);
  const alert = useRef<HTMLParagraphElement>(null);
  useEffect(() => takeLost(result.current), [ran]);
  useEffect(() => takeLost(alert.current), [error]);

  // A request whose answer no longer belongs to what is on screen is dropped.
  const stop = useCallback(() => {
    call.current?.abort();
    call.current = null;
    setBusy("");
  }, []);
  const start = (kind: "tools" | "run" | "save"): AbortController => {
    stop();
    const ctl = new AbortController();
    call.current = ctl;
    setBusy(kind);
    setError("");
    return ctl;
  };
  /** The answer, or the failure it was, or null when it is no longer wanted. */
  const send = async (ctl: AbortController, path: string, text: string): Promise<{ ok: any } | { failed: ApiError } | null> => {
    const r = await post(path, text, ctl.signal).catch(() => ({ error: {} as ApiError }));
    if (call.current !== ctl) return null;
    call.current = null;
    setBusy("");
    return r && !r.error ? { ok: r } : { failed: (r?.error ?? {}) as ApiError };
  };
  const fail = (e: ApiError) => setError(e.code || e.message ? failure(e) : tr("asst.src.why.failed"));

  const loadTools = async (id: string) => {
    setTools(null);
    if (!id) return stop();
    const listed = servers.find((s) => s.id === id)?.listed;
    const r = await send(start("tools"), "api/assistant/sources/tools", JSON.stringify({ serverId: id, listed }));
    if (r && "failed" in r) {
      const code = r.failed.code?.replace("assistant_source_", "");
      if (code !== "server_changed" && code !== "signin_changed") return fail(r.failed);
      // The name on screen may be another server's by now: read it again and have it chosen again.
      setServerId("");
      setTool("");
      setReadOnly(false);
      await reload();
      setError(failure(r.failed));
    } else if (r && Array.isArray(r.ok.tools)) setTools(r.ok.tools as Tool[]);
  };
  useEffect(() => {
    first.current?.focus();
    first.current?.scrollIntoView?.({ block: "nearest" });
    if (serverId) void loadTools(serverId);
    alive.current = true;
    return () => {
      alive.current = false;
      call.current?.abort();
      call.current = null;
      // A form taken away while it saved must not leave the rows disabled.
      onSaving(false);
    };
    // Once, for the server a saved source names.
  }, []);

  /** Anything the run was made from has changed: it can no longer be saved. */
  const edited = () => {
    if (busy === "run" || busy === "save") stop();
    setRan(null);
    setError("");
  };

  const server = servers.find((s) => s.id === serverId);
  const picked = tools?.find((t) => t.name === tool);
  const writes = picked?.declared === "writes";
  const undeclared = picked?.declared === "undeclared";
  const valid = argsObject(args);
  const usable = !!picked && !writes && !tooLong(picked.name);
  const known = !!dest && dest.state !== "unknown";
  const ready = !!server && usable && valid && known && (!undeclared || readOnly);
  const head = { serverId, tool, readOnly: undeclared && readOnly };
  // A preview made for one destination is not one for another.
  useEffect(() => {
    if (ran && dest && destKey(dest) !== ran.to) {
      setRan(null);
      setError(tr("asst.src.to_changed"));
    }
  }, [dest, ran, tr]);

  /** Asks for the tools again: what is shown is not what the Agent calls now. */
  const relist = async (message: string) => {
    setRan(null);
    setReadOnly(false);
    await loadTools(serverId);
    setError(message);
  };
  const run = async () => {
    if (!dest) return;
    setRan(null);
    const ctl = start("run");
    const now = await askDest(() => call.current === ctl);
    if (call.current !== ctl) return;
    if (destKey(now) !== destKey(dest)) {
      stop();
      setError(tr("asst.src.to_changed"));
      return;
    }
    const r = await send(ctl, "api/assistant/sources/run", body({ ...head, listed: picked?.listed }, args));
    if (!r) return;
    if ("failed" in r) {
      const code = r.failed.code?.replace("assistant_source_", "");
      if (code === "server_changed" || code === "signin_changed" || code === "tool_changed" || code === "tool_missing" || code === "tool_writes" || code === "read_only_not_stated") return relist(failure(r.failed));
      return fail(r.failed);
    }
    const got = r.ok as Ran;
    if (typeof got.runId === "string") setRan({ ...got, to: destKey(now) });
  };
  const save = async () => {
    if (!ran || deletePending()) return;
    const ctl = start("save");
    onSaving(true);
    const now = await askDest(() => call.current === ctl);
    if (call.current !== ctl) return;
    if (destKey(now) !== ran.to) {
      stop();
      onSaving(false);
      setRan(null);
      setError(tr("asst.src.to_changed"));
      return;
    }
    const r = await send(ctl, "api/assistant/sources/save", body({ runId: ran.runId, ...head }, args));
    if (!r) return;
    onSaving(false);
    if ("failed" in r) fail(r.failed);
    else onSaved();
  };

  return (
    <div className="asstsrc-form" role="group" aria-label={tr(source ? "asst.src.again_title" : "asst.src.add")}>
      {source && !servers.some((s) => s.id === source.serverId) && <p className="ds-note asstsrc-warn">{tr("asst.src.why.server_unavailable")}</p>}
      <label className="asstsrc-field">
        <span>{tr("asst.src.server")}</span>
        <select
          ref={first}
          value={serverId}
          disabled={busy === "save"}
          onChange={(e) => {
            edited();
            setServerId(e.target.value);
            setTool("");
            setReadOnly(false);
            void loadTools(e.target.value);
          }}
        >
          <option value="">{tr("asst.src.pick_server")}</option>
          {servers.map((s) => (
            <option key={s.id} value={s.id}>
              {isolate(s.name)}
            </option>
          ))}
        </select>
      </label>
      {servers.length === 0 && <p className="muted ds-note">{tr("asst.src.no_servers")}</p>}
      {server?.refreshOnly && <p className="muted ds-note">{tr(`asst.src.refresh_only.${server.refreshOnly === "key_in_header" ? "header" : "local"}`)}</p>}
      {server && !tools && busy !== "tools" && (
        <Button small icon="refresh" onClick={() => void loadTools(serverId)}>
          {tr("asst.src.retry")}
        </Button>
      )}
      {tools && (
        <label className="asstsrc-field">
          <span>{tr("asst.src.tool")}</span>
          <select
            value={picked ? tool : ""}
            disabled={busy === "save"}
            onChange={(e) => {
              edited();
              setTool(e.target.value);
              setReadOnly(false);
            }}
          >
            <option value="">{tr("asst.src.pick_tool")}</option>
            {tools.map((t) => (
              <option key={t.name} value={t.name} disabled={t.declared === "writes" || tooLong(t.name)}>
                {isolate(t.name) + (t.declared === "writes" ? ` — ${tr("asst.src.writes")}` : tooLong(t.name) ? ` — ${tr("asst.src.name_long")}` : "")}
              </option>
            ))}
          </select>
        </label>
      )}
      {tools?.some((t) => t.declared === "writes") && <p className="muted ds-note">{tr("asst.src.writes_note")}</p>}
      {source && tools && !tools.some((t) => t.name === source.tool) && <p className="ds-note asstsrc-warn">{tr("asst.src.why.tool_missing")}</p>}
      {picked && usable && (
        <>
          <label className="asstsrc-field">
            <span>{tr("asst.src.args")}</span>
            <textarea
              {...NO_AUTOFILL}
              value={args}
              rows={6}
              spellCheck={false}
              autoCapitalize="off"
              disabled={busy === "save"}
              aria-invalid={!valid}
              onChange={(e) => {
                edited();
                setArgs(e.target.value);
                // The statement was about the call as it stood.
                setReadOnly(false);
              }}
            />
          </label>
          {!valid && <p className="ds-note asstsrc-warn">{tr("asst.src.args_invalid")}</p>}
          <p className="muted ds-note">{tr("asst.src.dates", { today: "{{today}}", week: "{{today-7:start}}", end: "{{today:end}}" })}</p>
          {picked.inputSchema !== undefined && (
            <details className="asstsrc-schema">
              <summary>{tr("asst.src.schema")}</summary>
              <pre className="asstsrc-pre">{block(json(picked.inputSchema, 2), SCHEMA)}</pre>
            </details>
          )}
          <ul className="asstsrc-consent">
            <li>{dest?.state === "to" ? tr("asst.src.to", { to: dest.name }) : tr(dest?.state === "none" ? "asst.src.to_none" : dest ? "asst.src.to_unknown" : "common.loading")}</li>
            <li>{tr("asst.src.credentials")}</li>
          </ul>
          {dest?.state === "unknown" && (
            <Button small icon="refresh" onClick={() => void askDest(() => alive.current)}>
              {tr("asst.src.retry")}
            </Button>
          )}
          {undeclared && (
            <label className="asstsrc-check">
              <input
                type="checkbox"
                checked={readOnly}
                disabled={busy === "save"}
                onChange={(e) => {
                  edited();
                  setReadOnly(e.target.checked);
                }}
              />
              <span>{tr("asst.src.statement")}</span>
            </label>
          )}
        </>
      )}
      {busy && (
        <p className="muted ds-note" role="status">
          {tr(busy === "tools" ? "asst.src.loading_tools" : busy === "run" ? "asst.src.running" : "asst.src.saving")}
        </p>
      )}
      {error && (
        <p ref={alert} tabIndex={-1} className="ds-note asstsrc-warn" role="alert">
          {error}
        </p>
      )}
      {ran && (
        <div ref={result} tabIndex={-1}>
          <Result ran={ran} />
        </div>
      )}
      <div className="asstsrc-actions">
        <Button small icon="play" disabled={!ready || !!busy} onClick={() => void run()}>
          {tr("asst.src.run")}
        </Button>
        {ran && (
          <Button small variant="primary" icon="save" disabled={!!busy || deleting} onClick={() => void save()}>
            {tr("asst.src.save")}
          </Button>
        )}
        <Button
          small
          // The Agent may have saved it already: dropping the answer would look like taking it back.
          disabled={busy === "save"}
          onClick={() => {
            stop();
            onClose();
          }}
        >
          {tr("common.cancel")}
        </Button>
      </div>
    </div>
  );
}

function Result({ ran }: { ran: Ran }) {
  const tr = useT();
  return (
    <div className="asstsrc-result" role="region" aria-label={tr("asst.src.result")}>
      <h5>{tr("asst.src.result")}</h5>
      <p className="muted ds-note">{tr("asst.src.result_note")}</p>
      <p className="muted ds-note">{tr("asst.src.sent_args")}</p>
      <pre className="asstsrc-pre">{block(argsOf(ran), TEXT)}</pre>
      {ran.records.length === 0 && <p className="muted ds-note">{tr("asst.src.no_records")}</p>}
      {ran.records.map((r) =>
        r.withheld ? (
          <p key={r.key} className="ds-note asstsrc-warn">
            {tr("asst.src.withheld")}
          </p>
        ) : (
          <pre key={r.key} className="asstsrc-pre" tabIndex={0}>
            {block(r.text ?? "", TEXT)}
          </pre>
        ),
      )}
      {ran.truncated && <p className="muted ds-note">{tr("asst.src.truncated")}</p>}
      {ran.keyedBy === "result" && ran.records.length > 0 && <p className="muted ds-note">{tr("asst.src.by_result")}</p>}
    </div>
  );
}
