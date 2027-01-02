// Settings > Assistant: the member's MCP sources (ADR 0159 decision 7), over the Agent's
// /assistant/sources routes. A server's names, schema and answers are other people's text: drawn as
// text, cut, never as a link. Arguments and results can hold secrets: they live in this component's
// state only, and go to the Agent in a request body.
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { api, apiJSON, errText } from "../../core/api/client.ts";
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
}

interface Listed {
  sources: McpSource[];
  /** Absent from an Agent that cannot say which servers a source may name. */
  servers?: Offered[];
  enabled: boolean;
}

interface Tool {
  name: string;
  declared: string;
  inputSchema?: unknown;
}

interface Ran {
  runId: string;
  args: unknown;
  keyedBy: string;
  records: { key: string; text?: string; withheld?: boolean }[];
  truncated?: boolean;
  declared: string;
  refreshOnly?: string;
}

const NAME = 200;
const TEXT = 2001;
const SCHEMA = 4000;

const cut = (s: string, n: number): string => (s.length > n ? s.slice(0, n) + "…" : s);
const json = (v: unknown, space?: number): string => JSON.stringify(v ?? {}, null, space);

/** The words for why a call, a save or a source stopped. The Agent sends a code, never a server's text. */
const why = (reason: string): string => tMaybe(`asst.src.why.${reason}`) ?? tMaybe("asst.src.why.call_failed")!;

const failure = (e: ApiError): string =>
  (e.code?.startsWith("assistant_source_") && tMaybe(`asst.src.why.${e.code.slice("assistant_source_".length)}`)) || errText(e);

/** A button that is disabled while its request runs drops the keyboard to the page; this takes it back. */
const takeLost = (el: HTMLElement | null) => {
  if (el && (document.activeElement === null || document.activeElement === document.body)) el.focus();
};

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
  const [to, setTo] = useState("");
  const [editing, setEditing] = useState<{ source?: McpSource; n: number } | null>(null);
  const [error, setError] = useState("");
  const [deleting, setDeleting] = useState("");
  const add = useRef<HTMLButtonElement>(null);
  const gone = useRef(false);

  const load = useCallback(async () => {
    const r = await api("api/assistant/sources").catch(() => null);
    if (gone.current) return;
    if (r && Array.isArray(r.sources)) setListed(r as Listed);
    else setListed(r?.error?.status === 404 ? false : null);
  }, []);
  useEffect(() => {
    gone.current = false;
    if (running) {
      void load();
      void assistantVoice()
        .catch(() => null)
        .then((v) => !gone.current && v && "to" in v && v.to && setTo(destinationName(v.to)));
    }
    return () => {
      gone.current = true;
    };
  }, [running, load]);

  const remove = async (s: McpSource) => {
    const yes = await confirm({
      title: tr("asst.src.delete_title"),
      body: tr("asst.src.delete_body", { server: cut(s.server, NAME), tool: cut(s.tool, NAME) }),
      confirmLabel: tr("asst.src.delete"),
      danger: true,
    });
    if (!yes || gone.current) return;
    setDeleting(s.id);
    setError("");
    const r = await apiJSON("api/assistant/sources/delete", "POST", { id: s.id }).catch(() => ({ error: {} as ApiError }));
    if (gone.current) return;
    // One that another tab has deleted is gone, which is what was asked.
    if (r?.error && r.error.code !== "assistant_source_not_found") setError(failure(r.error));
    if (editing?.source?.id === s.id) setEditing(null);
    await load();
    setDeleting("");
    // The row went with its button.
    setTimeout(() => takeLost(add.current), 0);
  };

  const close = () => {
    setEditing(null);
    // The form is gone: the keyboard goes on from the button that opens it.
    setTimeout(() => add.current?.focus(), 0);
  };

  if (listed === false) return null;
  return (
    <section className="ds-group asstsrc" data-settings-item="assistant.mcp-sources">
      <h4 className="ds-title">{tr("asst.src.title")}</h4>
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
                    <strong>{cut(s.server, NAME)}</strong> <code>{cut(s.tool, NAME)}</code>
                  </div>
                  <pre className="asstsrc-pre">{cut(json(s.args), TEXT)}</pre>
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
                      <Button small icon="play" onClick={() => setEditing({ source: s, n: (editing?.n ?? 0) + 1 })}>
                        {tr("asst.src.again")}
                      </Button>
                    )}
                    <Button small icon="trash" disabled={deleting === s.id} onClick={() => void remove(s)}>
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
              <p className="muted ds-note">{tr("asst.src.old_agent")}</p>
            ) : editing ? (
              <Form
                key={editing.n}
                servers={listed.servers}
                source={editing.source}
                to={to}
                onClose={close}
                onSaved={() => {
                  close();
                  void load();
                }}
              />
            ) : (
              <button type="button" ref={add} className="ui-btn ui-btn-default ui-btn-sm" onClick={() => setEditing({ n: 0 })}>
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
  to,
  onClose,
  onSaved,
}: {
  servers: Offered[];
  source?: McpSource;
  /** Who receives the results, "" when no model can be used now. */
  to: string;
  onClose(): void;
  onSaved(): void;
}) {
  const tr = useT();
  const [serverId, setServerId] = useState(() => (source && servers.some((s) => s.id === source.serverId) ? source.serverId : ""));
  const [tools, setTools] = useState<Tool[] | null>(null);
  const [tool, setTool] = useState(source?.tool ?? "");
  const [args, setArgs] = useState(() => json(source?.args, 2));
  const [readOnly, setReadOnly] = useState(false);
  const [ran, setRan] = useState<Ran | null>(null);
  const [busy, setBusy] = useState<"" | "tools" | "run" | "save">("");
  const [error, setError] = useState("");
  const call = useRef<AbortController | null>(null);
  const first = useRef<HTMLSelectElement>(null);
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
  const request = async (kind: "tools" | "run" | "save", path: string, text: string): Promise<any> => {
    stop();
    const ctl = new AbortController();
    call.current = ctl;
    setBusy(kind);
    setError("");
    const r = await post(path, text, ctl.signal).catch(() => ({ error: {} as ApiError }));
    if (call.current !== ctl) return null;
    call.current = null;
    setBusy("");
    if (!r || r.error) {
      setError(r?.error ? failure(r.error) : tr("asst.src.why.failed"));
      return null;
    }
    return r;
  };

  const loadTools = async (id: string) => {
    setTools(null);
    if (!id) return stop();
    const r = await request("tools", "api/assistant/sources/tools", JSON.stringify({ serverId: id }));
    if (r && Array.isArray(r.tools)) setTools(r.tools as Tool[]);
  };
  useEffect(() => {
    first.current?.focus();
    first.current?.scrollIntoView?.({ block: "nearest" });
    if (serverId) void loadTools(serverId);
    return () => call.current?.abort();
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
  const ready = !!server && !!picked && !writes && valid && (!undeclared || readOnly);
  const head = { serverId, tool, readOnly: undeclared && readOnly };
  const vendor = to || tr("asst.src.vendor_unknown");

  const run = async () => {
    setRan(null);
    const r = await request("run", "api/assistant/sources/run", body(head, args));
    if (r && typeof r.runId === "string") setRan(r as Ran);
  };
  const save = async () => {
    if (!ran) return;
    const r = await request("save", "api/assistant/sources/save", body({ runId: ran.runId, ...head }, args));
    if (r) onSaved();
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
              {cut(s.name, NAME)}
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
              <option key={t.name} value={t.name} disabled={t.declared === "writes"}>
                {cut(t.name, NAME) + (t.declared === "writes" ? ` — ${tr("asst.src.writes")}` : "")}
              </option>
            ))}
          </select>
        </label>
      )}
      {tools?.some((t) => t.declared === "writes") && <p className="muted ds-note">{tr("asst.src.writes_note")}</p>}
      {source && tools && !tools.some((t) => t.name === source.tool) && <p className="ds-note asstsrc-warn">{tr("asst.src.why.tool_missing")}</p>}
      {picked && !writes && (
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
              }}
            />
          </label>
          {!valid && <p className="ds-note asstsrc-warn">{tr("asst.src.args_invalid")}</p>}
          <p className="muted ds-note">{tr("asst.src.dates", { today: "{{today}}", week: "{{today-7:start}}", end: "{{today:end}}" })}</p>
          {picked.inputSchema !== undefined && (
            <details className="asstsrc-schema">
              <summary>{tr("asst.src.schema")}</summary>
              <pre className="asstsrc-pre">{cut(json(picked.inputSchema, 2), SCHEMA)}</pre>
            </details>
          )}
          <ul className="asstsrc-consent">
            <li>{tr("asst.src.to", { to: vendor })}</li>
            <li>{tr("asst.src.credentials")}</li>
          </ul>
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
          <Result ran={ran} to={vendor} />
        </div>
      )}
      <div className="asstsrc-actions">
        <Button small icon="play" disabled={!ready || !!busy} onClick={() => void run()}>
          {tr("asst.src.run")}
        </Button>
        {ran && (
          <Button small variant="primary" icon="save" disabled={!!busy} onClick={() => void save()}>
            {tr("asst.src.save")}
          </Button>
        )}
        <Button
          small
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

function Result({ ran, to }: { ran: Ran; to: string }) {
  const tr = useT();
  return (
    <div className="asstsrc-result" role="region" aria-label={tr("asst.src.result")}>
      <h5>{tr("asst.src.result")}</h5>
      <p className="muted ds-note">{tr("asst.src.result_note", { to })}</p>
      <p className="muted ds-note">{tr("asst.src.sent_args")}</p>
      <pre className="asstsrc-pre">{cut(json(ran.args), TEXT)}</pre>
      {ran.records.length === 0 && <p className="muted ds-note">{tr("asst.src.no_records")}</p>}
      {ran.records.map((r) =>
        r.withheld ? (
          <p key={r.key} className="ds-note asstsrc-warn">
            {tr("asst.src.withheld")}
          </p>
        ) : (
          <pre key={r.key} className="asstsrc-pre" tabIndex={0}>
            {cut(r.text ?? "", TEXT)}
          </pre>
        ),
      )}
      {ran.truncated && <p className="muted ds-note">{tr("asst.src.truncated")}</p>}
      {ran.keyedBy === "result" && ran.records.length > 0 && <p className="muted ds-note">{tr("asst.src.by_result")}</p>}
    </div>
  );
}
