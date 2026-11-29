import { useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { errText } from "../../core/api/client.ts";
import { useT } from "../../lib/i18n/index.ts";
import { Trans } from "../../lib/i18n/Trans.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { SessionLink } from "../awsconfirm/AwsConfirmCard.tsx";
import { indentJSON, optionTexts, visible } from "./format.ts";
import { TranslateToggle } from "../mirror/transcript/blocks.tsx";
import { useElicitView } from "./translate.ts";
import { argTable } from "./argsTable.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { live, ownerKey, useMcpElicitStore, type McpElicitChoices, type McpElicitation } from "./store.ts";
import "./mcpElicit.css";

/** Chosen is the card's answer so far: input key → field name → value. Maps, because the keys
 *  are the server's and a plain object would read "constructor" or "__proto__" off its prototype. */
export type Chosen = Map<string, Map<string, string>>;

/** complete reports whether chosen answers every required field of e. */
export function complete(e: McpElicitation, chosen: Chosen): boolean {
  return e.inputs.every((input) => input.fields.every((f) => !f.required || !!chosen.get(input.key)?.has(f.name)));
}

/** toChoices is the answer as the route takes it: every input named, even one whose fields are
 *  all optional and left unchosen. Object.fromEntries defines own members, so no key reaches a
 *  prototype. */
export function toChoices(e: McpElicitation, chosen: Chosen): McpElicitChoices {
  return Object.fromEntries(e.inputs.map((input) => [input.key, Object.fromEntries(chosen.get(input.key) ?? [])]));
}

const NO_CALLS: McpElicitation[] = [];

/** useHeld is the list as the member signed in now may see it: nothing while the tenant is not
 *  settled yet, or while the list was read for another tenant or member. It re-renders on a
 *  switch of either, before anything resets the list, so a card never shows one member's call
 *  to another. */
export function useHeld(): McpElicitation[] {
  useTenantStore((s) => s.tenant);
  useTenantStore((s) => s.identityRev);
  const resolved = useTenantStore((s) => s.resolved);
  const items = useMcpElicitStore((s) => s.items);
  const owner = useMcpElicitStore((s) => s.owner);
  return resolved && owner === ownerKey() ? items : NO_CALLS;
}

const TICK_MS = 5000;

/** useNow is performance.now(), renewed every few seconds while active, so a card goes once its
 *  time is up (live). */
export function useNow(active: boolean): number {
  const [now, setNow] = useState(() => performance.now());
  useEffect(() => {
    if (!active) return;
    setNow(performance.now());
    const t = window.setInterval(() => setNow(performance.now()), TICK_MS);
    return () => clearInterval(t);
  }, [active]);
  return now;
}

/** McpElicitCard asks the member to confirm a tool call an MCP server holds for a person (ADR
 *  0146 decision 6). Everything it shows comes from the Agent's list, with hidden characters
 *  marked; the tool and server names go in as elements, never into the catalogue line, so no
 *  name can pass for the line's markup. A card whose call has left the list shows nothing. */
export function McpElicitCard({ id, showSession }: { id: string; showSession?: boolean }) {
  const e = useHeld().find((x) => x.id === id);
  if (!e) return null;
  return <CardBody e={e} showSession={showSession} />;
}

function CardBody({ e, showSession }: { e: McpElicitation; showSession?: boolean }) {
  const tr = useT();
  const toast = useToast();
  const answer = useMcpElicitStore((s) => s.answer);
  const busy = useMcpElicitStore((s) => Object.hasOwn(s.answering, e.id));
  const until = useMcpElicitStore((s) => s.until.get(e.id));
  const [chosen, setChosen] = useState<Chosen>(() => new Map());
  // The server's words in the reader's language, for the eye only: choices are kept and sent by
  // option value, whatever label is on screen (translate.ts).
  const view = useElicitView(e);
  const table = argTable(e);
  // Radio groups are document-wide outside a form: each field gets its own group, by position,
  // and two cards of one call (a split pane) get different prefixes.
  const group = useId();
  const pick = (key: string, field: string, value: string | undefined) =>
    setChosen((c) => {
      const next = new Map(c);
      const fields = new Map(c.get(key) ?? []);
      if (value === undefined) fields.delete(field);
      else fields.set(field, value);
      next.set(key, fields);
      return next;
    });
  const go = async (accept: boolean) => {
    const who = ownerKey();
    const err = await answer(e, accept ? toChoices(e, chosen) : null);
    if (ownerKey() !== who) return;
    // busy and stale: an answer is already on its way, or the card is a leftover; nothing new.
    if (err && err.code !== "busy" && err.code !== "stale") toast(tr("mcpelicit.answer_failed", { reason: errText(err) }));
  };
  // The time on this browser's clock: the Agent's own deadline may be on a clock far from it.
  // An Agent from before the list carried the arguments as text sends them as JSON (and no
  // expiresInMs, which came with the text): shown that way they could not be told from what the
  // server runs (a member written twice, a long number, a string that reads as an object), so
  // such a call can only be declined here.
  const argsUnreadable = e.arguments !== undefined && (typeof e.arguments !== "string" || typeof e.expiresInMs !== "number");
  const deadline = until === undefined ? new Date(NaN) : new Date(Date.now() + until - performance.now());
  const tool = <b className="mcp-elicit-name">{visible(e.tool)}</b>;
  const host = (
    <b className="mcp-elicit-name">
      {visible(e.serverLabel || e.server)}
      {e.origin ? <span className="mcp-elicit-origin"> ({visible(e.origin)})</span> : null}
    </b>
  );
  return (
    <div className="mcp-elicit" role="alert">
      <div className="mcp-elicit-head">
        <Icon name="shield" />
        <span>
          {showSession && e.session ? (
            <Trans k="mcpelicit.title_session" vars={{ session: e.session }} components={[<SessionLink name={e.session} />, tool, host]} />
          ) : (
            <Trans k={showSession ? "mcpelicit.title_unattributed" : "mcpelicit.title"} components={[tool, host]} />
          )}
        </span>
      </div>
      {view.translate ? (
        <div className="mcp-elicit-translate">
          {view.translate.shown ? <span className="mcp-elicit-sub">{tr("mcpelicit.machine_translated")}</span> : null}
          <TranslateToggle view={view.translate} />
        </div>
      ) : null}
{argsUnreadable ? (
        <div className="mcp-elicit-sub">{tr("mcpelicit.arguments_unreadable")}</div>
      ) : e.arguments ? (
        <div className="mcp-elicit-section">
          <div className="mcp-elicit-sub">{tr("mcpelicit.arguments")}</div>
          {table ? (
            <div className="mcp-elicit-args-scroll">
            <table className="mcp-elicit-args-table">
              <tbody>
                {table.map((row, ai) => {
                  const said = view.description(ai);
                  return (
                    <tr key={row.name}>
                      <th scope="row" title={row.title ?? row.name}>
                        {visible(row.title ?? row.name)}
                        {/* The exact key, whenever the words above could stand for another: a title, or
                            a name with anything but plain characters (spaces, controls, look-alikes). */}
                        {row.title || !/^[A-Za-z0-9_.-]+$/.test(row.name) ? <div className="mcp-elicit-sub">{row.key}</div> : null}
                      </th>
                      <td>
                        <code className="mcp-elicit-value">{row.value}</code>
                        {row.description ? <ArgDescription text={row.description} said={said} /> : null}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
            </div>
          ) : null}
          {/* The exact text the server will run stays one disclosure away. With no table that
              could stand for it, it is the card's only view of the call, so it opens. */}
          <details open={!table}>
            <summary>{tr("mcpelicit.show_json")}</summary>
            <pre className="mcp-elicit-args">{indentJSON(e.arguments)}</pre>
          </details>
        </div>
      ) : null}
      {e.inputs.map((input, ii) => (
        <div key={input.key} className="mcp-elicit-section">
          {input.message ? (
            <div className="mcp-elicit-message">
              {visible(view.message(ii) ?? input.message)}
              {view.message(ii) !== undefined ? (
                <div className="mcp-elicit-orig">{tr("mcpelicit.original_text", { text: visible(input.message) })}</div>
              ) : null}
            </div>
          ) : null}
          {input.fields.map((f, fi) => {
            const opts = view.options(e, ii, fi);
            const texts = optionTexts({ ...f, options: opts });
            const titled = view.title(ii, fi);
            const chosenValue = chosen.get(input.key)?.get(f.name);
            const name = `${group}-${ii}-${fi}`;
            return (
              <fieldset key={f.name} className="mcp-elicit-field" disabled={busy}>
                <legend>
                  {visible(titled || f.title || f.name)}
                  {titled !== undefined && f.title ? (
                    <span className="mcp-elicit-orig"> {tr("mcpelicit.original_text", { text: visible(f.title) })}</span>
                  ) : null}
                  {f.required ? null : <span className="mcp-elicit-sub"> {tr("mcpelicit.optional")}</span>}
                  {/* Taking back an optional choice is a button, not one more option: an option
                      could carry any label, this one's included. A legend's controls are outside
                      its fieldset's disabled state, so it is disabled on its own. */}
                  {!f.required && chosenValue !== undefined ? (
                    <button
                      type="button"
                      className="linklike mcp-elicit-clear"
                      disabled={busy}
                      onClick={() => pick(input.key, f.name, undefined)}
                    >
                      {tr("mcpelicit.clear_choice")}
                    </button>
                  ) : null}
                </legend>
                {f.options.map((o, i) => (
                  <label key={o.value}>
                    <input type="radio" name={name} checked={chosenValue === o.value} onChange={() => pick(input.key, f.name, o.value)} />
                    {texts[i]}
                    {/* What is shown is not what the server wrote: the server's label and the value
                        that will be sent stay on the row, readable without hover or a pointer. */}
                    {opts[i].kind !== "server" && opts[i].label !== o.label ? (
                      <span className="mcp-elicit-orig">
                        {" "}
                        {tr("mcpelicit.original_choice", { label: visible(o.label), value: visible(o.value) })}
                      </span>
                    ) : null}
                  </label>
                ))}
              </fieldset>
            );
          })}
        </div>
      ))}
      <div className="mcp-elicit-sub">
        {tr("mcpelicit.deadline", { time: isNaN(deadline.getTime()) ? "" : deadline.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) })}
      </div>
      <div className="mcp-elicit-actions">
        <button type="button" className="primary" disabled={busy || argsUnreadable || !complete(e, chosen)} onClick={() => void go(true)}>
          {tr("mcpelicit.send")}
        </button>
        <button type="button" className="ghost" disabled={busy} onClick={() => void go(false)}>
          {tr("mcpelicit.decline")}
        </button>
      </div>
    </div>
  );
}

/** A description this long is offered a "more" toggle even where nothing can be measured (no
 *  layout), so a long text is never clipped without a way to read it. */
const CLAMP_CHARS = 120;

/** ArgDescription is one argument's description, and the server's original under a translation,
 *  each held to a few lines until one "more" toggle opens both. The text is never cut in the
 *  DOM: only the lines shown are limited, so the whole of it is one click away. */
function ArgDescription({ text, said }: { text: string; said: string | undefined }) {
  const tr = useT();
  const [open, setOpen] = useState(false);
  const [clipped, setClipped] = useState(false);
  const main = useRef<HTMLDivElement>(null);
  const orig = useRef<HTMLDivElement>(null);
  const long = text.length > CLAMP_CHARS || (said?.length ?? 0) > CLAMP_CHARS;
  // What is on screen, language included: the original's prefix changes with the display
  // language, so the lines it takes do too. Measuring follows these strings, not the raw inputs.
  const shown = visible(said ?? text);
  const origShown = said !== undefined ? tr("mcpelicit.original_text", { text: visible(text) }) : undefined;
  useLayoutEffect(() => {
    if (open) return;
    const measure = () => setClipped([main.current, orig.current].some((el) => !!el && el.scrollHeight > el.clientHeight + 1));
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    for (const el of [main.current, orig.current]) if (el) ro.observe(el);
    return () => ro.disconnect();
  }, [open, shown, origShown]);
  const cls = open ? "mcp-elicit-clamp" : "mcp-elicit-clamp mcp-elicit-clamped";
  return (
    <div className="mcp-elicit-sub mcp-elicit-desc">
      <div ref={main} className={cls}>
        {shown}
      </div>
      {origShown !== undefined ? (
        <div ref={orig} className={`${cls} mcp-elicit-orig`}>
          {origShown}
        </div>
      ) : null}
      {long || clipped || open ? (
        <button type="button" className="linklike mcp-elicit-more" aria-expanded={open} onClick={() => setOpen(!open)}>
          {tr(open ? "mcpelicit.less" : "mcpelicit.more")}
        </button>
      ) : null}
    </div>
  );
}

/** MirrorElicitCards shows the held calls attributed to the session whose mirror this is, above
 *  the composer. A call being answered stays, disabled, so a failed answer keeps the choices. */
export function MirrorElicitCards({ session }: { session: string }) {
  const items = useHeld();
  const until = useMcpElicitStore((s) => s.until);
  const now = useNow(items.length > 0);
  const mine = items.filter((e) => e.session === session && live(until, e, now));
  if (!mine.length) return null;
  return (
    <div className="mcp-elicit-mirror">
      {mine.map((e) => (
        <McpElicitCard key={e.id} id={e.id} />
      ))}
    </div>
  );
}
