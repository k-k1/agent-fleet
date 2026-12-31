import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useEffect, useRef, useState } from "react";
import { errDetail, raw } from "../../../core/api/client.ts";
import { putOpencodeKey, restartOpencodeServe, putOpencodeWorkspace, startOpencodeOauth, pollOpencodeOauth, cancelOpencodeOauth } from "./credentialsApi.ts";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { DATETIME_LOCALE_DEFAULT, fmtDateTime } from "../../../lib/intl.ts";
import { useSettings, setSettings } from "../../../lib/settings.ts";
import { useOpencodeAppliedRoute } from "../../../lib/agentModels.ts";
import { kindDisplayName } from "../../../lib/sessionkind.ts";
import { Choice } from "../parts/controls.tsx";
import { ProviderCard, StatusPill, Hint, DeviceSteps, DisconnectButton, IssueLink } from "../parts/providerCard.tsx";
import { usePolling } from "../parts/usePolling.ts";
import { useConnections } from "../parts/useConnections.ts";
import { SettingRow, ConnPaused, type DeviceFlow } from "../agents/AgentCardParts.tsx";
import type { ProviderConn } from "../../../types/session.ts";
import { useReportDirty } from "../parts/dirtyScope.tsx";

// opencode: two independent auth paths that coexist (docs/log/54) —
//   1. opencode account: OAuth device flow through `opencode serve`'s integration
//      API. Approval happens entirely in the browser (mode="auto", opencode polls the
//      token itself), so like Cursor there is no code to paste; we show the URL and
//      poll api/connections/opencode/oauth/poll.
//   2. provider API keys: stored and injected as env at launch (unchanged).
// "Connected" = either path is set up. The RTK toggle is on the Agents page.
// [presetId, label, envVar, issueUrl]. issueUrl is the provider's fixed API-key page
// (empty = none / handled elsewhere — "go" keeps its own opencode.ai/auth hint below).
// The first entry's label is resolved via i18n (agents.oc_preset_opencode) at render: ONE
// key pays for both opencode.ai routes, and calling it "OpenCode Go" put the word Go in two
// meanings on one card — a route above, a key here — while hiding that the same key is what
// Zen bills against.
const OC_PRESETS = [
  ["go", "", "OPENCODE_API_KEY", ""],
  ["anthropic", "Anthropic", "ANTHROPIC_API_KEY", "https://console.anthropic.com/settings/keys"],
  ["openai", "OpenAI", "OPENAI_API_KEY", "https://platform.openai.com/api-keys"],
  ["openrouter", "OpenRouter", "OPENROUTER_API_KEY", "https://openrouter.ai/keys"],
  ["google", "Google Gemini", "GEMINI_API_KEY", "https://aistudio.google.com/apikey"],
  ["sakana", "Sakana AI", "SAKANA_API_KEY", "https://console.sakana.ai/api-keys"],
  ["custom", "", "", ""], // label resolved via i18n (agents.oc_custom) at render
];

// One OPENCODE_API_KEY opens both opencode.ai billing routes, so `opencode models`
// returns the Go subscription's ids (opencode-go/…) alongside Zen's metered ones
// (opencode/…) — with 10 of the 16 Go models colliding by name. A Go subscriber rarely
// wants the metered twins in the list at all, so this shapes it. The Agent reads the
// same preference from ui-prefs, which is what makes it apply to the MCP list_models an
// assistant picks from — the path that actually caused a launch on the wrong route.
// It only shapes the MENU: an explicitly requested model id is still honored verbatim.
//
// ⚠️ TWO controls over ONE stored value (settings.opencodeCatalog), because they are two
// different decisions and the single 4-way control said otherwise:
//
//   - the switch is about the KIND. "off" ignores every stored key and the account login,
//     for good, which is a workspace-policy decision;
//   - the route list is about opencode.ai ONLY. None of its values can take another vendor's
//     key away (`keepForUsage` passes anthropic/… through on all of them), yet sitting at the
//     top of the card as "which allowance to use" they read as if they governed everything.
//
// The routes are a vertical list rather than a segmented control so all four are readable at
// once: this is a choice about money, and the old shape showed the note for the selected one
// only — you had to click a route to find out what it meant.
const OC_ROUTES = ["own", "free", "go", "zen"] as const;

// The model routes (ADR 0138) each control here runs on, so the card offers only what the policy
// allows (D10a): a forbidden route's choice, key preset or sign-in is not named at all. The Agent
// refuses to store a credential for a forbidden route anyway (CredentialEntryRefusal).
const DIRECT_KEY_ROUTES = ["anthropic-api", "openai-api", "openrouter-api", "gemini-api", "sakana-api", "custom-api"];
// Zen is the one choice the opencode.ai account sign-in pays for by itself (its note: "an account
// sign-in or an API key"), so under an account-only policy it is the choice offered. Go is tied
// to the Go key, and free runs with no credential on Zen's endpoint.
const USAGE_ROUTES: Record<(typeof OC_ROUTES)[number], string[]> = {
  own: DIRECT_KEY_ROUTES,
  free: ["opencode-zen"],
  go: ["opencode-go"],
  zen: ["opencode-zen", "opencode-account"],
};
// OPENCODE_API_KEY opens both opencode.ai billing routes (the Agent's keyEnvRoutes).
const PRESET_ROUTES: Record<string, string[]> = {
  go: ["opencode-go", "opencode-zen"],
  anthropic: ["anthropic-api"],
  openai: ["openai-api"],
  openrouter: ["openrouter-api"],
  google: ["gemini-api"],
  sakana: ["sakana-api"],
  custom: ["custom-api"],
};
const ACCOUNT_ROUTE = "opencode-account";
const anyAllowed = (allowed: Set<string>, rs: string[]) => rs.some((r) => allowed.has(r));
// The routes a stored key opens, by its env name.
const keyEnvRoutes = (env: string): string[] =>
  PRESET_ROUTES[String(OC_PRESETS.find((p) => p[2] === env)?.[0] ?? "custom")] ?? ["custom-api"];

function OpencodeUsageRows({ allowed }: { allowed: Set<string> }) {
  const s = useSettings();
  const tr = useT();

  const selected = s.opencodeCatalog;
  const off = selected === "off";
  // The route to return to when the switch goes back on. Kept in the component rather than
  // persisted: turning opencode off is not a reason to forget the route, and "own" is the
  // right landing place for a workspace switching it on for the first time — it is the only
  // value that reaches no opencode.ai service until the user asks for one.
  const choices = OC_ROUTES.filter((v) => anyAllowed(allowed, USAGE_ROUTES[v]));
  const [lastRoute, setLastRoute] = useState<Exclude<typeof selected, "off">>(off ? "own" : selected);
  // Switching on lands on the last route when it is still offered, else on the first one that is.
  const onRoute = choices.includes(lastRoute) ? lastRoute : (choices[0] ?? lastRoute);

  return (
    <>
      <SettingRow data-settings-item="credentials.opencode.enabled" label={tr("agents.oc_enabled")}>
        <Choice
          value={off ? "off" : "on"}
          options={[
            ["off", tr("agents.oc_enabled_off")],
            ["on", tr("agents.oc_enabled_on")],
          ]}
          onChange={(v) => setSettings({ opencodeCatalog: v === "off" ? "off" : onRoute })}
        />
      </SettingRow>
      <p className="ps-note">{tr(off ? "agents.oc_enabled_note_off" : "agents.oc_enabled_note_on")}</p>
      {!off && (
        <>
          <p className="ps-title">{tr("agents.oc_usage")}</p>
          <div className="p-opts p-opts-col" role="radiogroup" aria-label={tr("agents.oc_usage")} data-settings-item="credentials.opencode.usage">
            {choices.map((v) => (
              <button
                key={v}
                type="button"
                role="radio"
                data-route={v}
                aria-checked={v === selected}
                className={"p-opt" + (v === selected ? " is-on" : "")}
                onClick={() => {
                  setLastRoute(v);
                  setSettings({ opencodeCatalog: v });
                }}
              >
                <span className="p-opt-t">{tr(`agents.oc_usage_${v}`)}</span>
                <span className="p-opt-s">
                  {tr(v === "zen" && !allowed.has("opencode-zen") ? "cred.oc_usage_note_zen_account" : `agents.oc_usage_note_${v}`)}
                </span>
              </button>
            ))}
          </div>
        </>
      )}
    </>
  );
}

// The empty-menu rescue, said out loud. `Catalog` re-shapes with Zen when the selected route
// would leave the picker empty — an account with no Go contract that selects Go is shown the
// METERED twins — and until now the card went on claiming the selected route while the launch
// list disagreed with it. The Agent reports what it applied (GET /agents/opencode/models
// `route`); anything else is not a mismatch worth a warning.
// A lookup rather than a template literal: `applied` comes off the wire, and an Agent newer
// than this Console could name a route whose label does not exist here.
const ROUTE_LABEL = {
  off: "agents.oc_usage_off",
  own: "agents.oc_usage_own",
  free: "agents.oc_usage_free",
  go: "agents.oc_usage_go",
  zen: "agents.oc_usage_zen",
} as const;

// The same routes as a status chip. Separate strings because the chip has room for a word,
// not a sentence: the list's "None (my own keys)" reads as a description where it belongs and
// as a riddle next to a green dot.
const PILL_LABEL = {
  off: "agents.oc_usage_off",
  own: "agents.oc_pill_own",
  free: "agents.oc_pill_free",
  go: "agents.oc_pill_go",
  zen: "agents.oc_pill_zen",
} as const;

function OpencodeRouteFallback() {
  const tr = useT();
  const selected = useSettings().opencodeCatalog;
  const applied = useOpencodeAppliedRoute();
  const label = ROUTE_LABEL[applied as keyof typeof ROUTE_LABEL];
  if (!label || applied === selected || selected === "off") return null;
  return (
    <p className="ps-note ps-note-warn">
      {tr("agents.oc_route_fallback", { chosen: tr(ROUTE_LABEL[selected]), applied: tr(label) })}
    </p>
  );
}

// Keys reach `opencode serve` as environment and the engine block as a config file, both
// read once at start, so a change made here does nothing to the daemon already running.
// Taking the restart automatically is what this replaced: it drains, and a session still
// answering when the drain times out loses that turn. Whoever just changed a setting is the
// one who can judge whether now is the moment, so it is offered rather than taken.
function OpencodeRestartRow({ st, restart }: { st: ProviderConn | undefined; restart: ServeRestart }) {
  const tr = useT();
  const pending = st?.restart_required;
  if (!pending) return null;

  return (
    <div className="p-body">
      <Hint>{tr("agents.oc_restart_pending", { count: (pending.reasons || []).length })}</Hint>
      <div className="flow">
        <button type="button" disabled={restart.busy} onClick={() => void restart.apply()}>
          {tr("agents.oc_restart_apply")}
        </button>
      </div>
      <p className="ps-note">{tr("agents.oc_restart_note")}</p>
    </div>
  );
}

type ServeRestart = { busy: boolean; apply: () => Promise<void> };

// useServeRestart asks the Agent to replace the serve daemon and reports the outcome. The card
// holds one for both rows that offer it, so a row swapped while a request is out (a pending
// change appearing during the drain) cannot send a second one. A request that never got an
// answer is reported like a refused one, and busy always ends, so the button can be pressed again.
function useServeRestart(reload: () => void, onRestarted: () => void): ServeRestart {
  const tr = useT();
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const apply = async () => {
    if (busy) return;
    setBusy(true);
    try {
      const res = await restartOpencodeServe();
      if (res && res.error) {
        toast(tr("agents.oc_restart_failed", { msg: errDetail(res.error) }));
        return;
      }
      toast(tr("agents.oc_restart_done"), { kind: "success" });
      onRestarted();
      reload();
    } catch (e) {
      toast(tr("agents.oc_restart_failed", { msg: errDetail(e instanceof Error ? e.message : String(e)) }));
    } finally {
      setBusy(false);
    }
  };
  return { busy, apply };
}

// The running serve offers no model on this route (launch_ready === false). opencode reads its
// configuration once at start and the Agent does not watch that file, so a model added there
// reaches the serve only through a restart, which is offered here. Not while a pending restart
// is shown: that row already offers the same button.
function OpencodeNoModelRow({ st, restart }: { st: ProviderConn | undefined; restart: ServeRestart }) {
  const tr = useT();
  return (
    <div className="p-body">
      <Hint>{tr("agents.oc_no_model")}</Hint>
      {!st?.restart_required && (
        <>
          <div className="flow">
            <button type="button" disabled={restart.busy} onClick={() => void restart.apply()}>
              {tr("agents.oc_no_model_restart")}
            </button>
          </div>
          <p className="ps-note">{tr("agents.oc_restart_note")}</p>
        </>
      )}
    </div>
  );
}

// LAUNCH_READY_RETRY_MS are the waits before each time the card asks again while the answer it
// needs is still to come, per reason (chasePhase): the Agent reads a live serve's listing in the
// background (up to 15 s per request, and a serve still settling answers on a later read), a
// serve started after a restart is not live at once (up to 20 s), and a route chosen here
// reaches the Agent with the next settings save. About half a minute per reason, and a new
// reason starts its own count; LAUNCH_READY_MAX_ASKS bounds them together.
const LAUNCH_READY_RETRY_MS = [2000, 4000, 8000, 16000];
const LAUNCH_READY_MAX_ASKS = 12;

// The quota affordance (docs/log/54 §54.7). opencode.ai's quota page assumes a browser session
// and there is no API to pull the numbers from (measured: the page 302s to /auth/authorize, and
// the console-side API has no usage endpoint). So all the Console can hold is the workspace ID,
// a link to that page, and whatever quota information an error carried when a limit was hit.
// The ID can be typed in or learned automatically from a failure; learning never overwrites a
// hand-entered value.
function OpencodeWorkspaceRow({ st, reload }: { st: ProviderConn | undefined; reload: () => void }) {
  const tr = useT();
  const toast = useToast();
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState("");
  const id = st?.workspace_id || "";
  useReportDirty(editing && draft !== id);
  const url = st?.workspace_url || "";
  const limit = st?.last_limit;

  const save = async (value: string) => {
    const res = await putOpencodeWorkspace(value);
    if (res && res.error) {
      toast(tr("common.save_failed_msg", { msg: errDetail(res.error) }));
      return;
    }
    setEditing(false);
    setDraft("");
    reload();
  };

  return (
    <div className="p-body">
      {id && url ? (
        <>
          <div className="p-who p-who-flush">
            <a href={url} target="_blank" rel="noopener" className="flow-link">
              {tr("agents.oc_ws_open")}
            </a>
            <button className="ghost" onClick={() => { setDraft(id); setEditing(true); }}>
              {tr("agents.oc_ws_edit")}
            </button>
          </div>
          {limit && (limit.name || limit.reset_at) && (
            <Hint>
              {tr("agents.oc_ws_limit", {
                name: limit.name || tr("agents.oc_ws_limit_unknown"),
                at: limit.reset_at ? fmtDateTime(limit.reset_at, DATETIME_LOCALE_DEFAULT) : "-",
              })}
            </Hint>
          )}
        </>
      ) : (
        <div className="p-desc">{tr("agents.oc_ws_desc")}</div>
      )}
      {(editing || !id) && (
        <div className="flow">
          <input {...NO_AUTOFILL}
            className="cinput"
            placeholder={tr("agents.oc_ws_placeholder")}
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
          />
          <button disabled={!draft.trim()} onClick={() => void save(draft.trim())}>
            {tr("common.save")}
          </button>
          {id && (
            <button className="ghost" onClick={() => { setEditing(false); setDraft(""); }}>
              {tr("common.cancel")}
            </button>
          )}
        </div>
      )}
    </div>
  );
}

const OAUTH_DEADLINE_MS = 10 * 60 * 1000;

export function OpencodeCard({
  running,
  st,
  reload,
  allowed,
  directKeys = [],
  engine = false,
}: {
  running: boolean;
  st: ProviderConn | undefined;
  reload: () => void;
  /** The routes the policy allows opencode (the live kind catalogue's routes and fixedRoutes). */
  allowed: Set<string>;
  /** Stored direct provider keys (by name) whose route the policy allows opencode: they are listed
   *  on the provider cards, not here, so the page hands them over. A policy-hidden key is never in it. */
  directKeys?: string[];
  /** A chat engine of the fleet is visible and the policy lets opencode run on it. */
  engine?: boolean;
}) {
  const tr = useT();
  const toast = useToast();
  const poll = usePolling();
  const s = useSettings();
  const [preset, setPreset] = useState("go");
  const [customEnv, setCustomEnv] = useState("");
  const [key, setKey] = useState("");
  useReportDirty(key !== "");
  const [busy, setBusy] = useState(false);
  const [flow, setFlow] = useState<DeviceFlow | null>(null);
  const [oauthBusy, setOauthBusy] = useState(false);
  const checkLogin = useRef<(() => Promise<boolean>) | null>(null);
  const activeAttempt = useRef<string | null>(null);
  useEffect(
    () => () => {
      activeAttempt.current = null;
    },
    [],
  );
  // Coming back from the approval tab: look at the attempt at once rather than at the next timer
  // tick (a background tab throttles timers, so the tick can be a minute late).
  const waiting = !!flow?.flow_id;
  useEffect(() => {
    if (!waiting) return;
    const onBack = () => {
      if (document.visibilityState === "visible") void checkLogin.current?.();
    };
    document.addEventListener("visibilitychange", onBack);
    window.addEventListener("focus", onBack);
    return () => {
      document.removeEventListener("visibilitychange", onBack);
      window.removeEventListener("focus", onBack);
    };
  }, [waiting]);
  // Only the opencode.ai key is this card's: the provider API keys have their providers' cards
  // (ProviderKeyCard, ADR 0138 D16). A stored key whose route the policy forbids is kept but not
  // listed (D14a).
  const envs = (st?.envs || []).filter((e: string) => e === "OPENCODE_API_KEY" && anyAllowed(allowed, keyEnvRoutes(e)));
  const account = !!st?.oauth;
  const accountOff = !!st?.oauth_disabled;
  const usage = s.opencodeCatalog; // off | own | free | go | zen — see OpencodeUsageRows
  const off = usage === "off";
  const usesOpencodeAI = !off && usage !== "own";
  // On "own" the opencode.ai key is not injected at all (auth.go's env()), so offering to
  // store one here would be a form whose result does nothing. The preset falls back to the
  // first remaining entry rather than sticking on a hidden one.
  const presets = (usesOpencodeAI ? OC_PRESETS.filter((p) => p[0] === "go") : []).filter((p) =>
    anyAllowed(allowed, PRESET_ROUTES[String(p[0])] ?? []),
  );
  const active = presets.some((p) => p[0] === preset) ? preset : String(presets[0]?.[0] ?? "");
  const accountAllowed = allowed.has(ACCOUNT_ROUTE);
  const envName =
    active === "custom" ? customEnv.trim().toUpperCase() : presets.find((p) => p[0] === active)?.[2] || "";
  const issueUrl = presets.find((p) => p[0] === active)?.[3] || "";

  const add = async () => {
    if (!envName || !key.trim()) return;
    setBusy(true);
    try {
      const res = await putOpencodeKey(envName, key.trim());
      if (res && res.error) {
        toast(tr("common.save_failed_msg", { msg: errDetail(res.error) }));
        return;
      }
      setKey("");
      setCustomEnv("");
      reload();
    } finally {
      setBusy(false);
    }
  };
  const remove = async (env: string) => {
    await raw(`api/connections/opencode/${encodeURIComponent(env)}`, { method: "DELETE" });
    reload();
  };

  const startAccountLogin = async () => {
    setOauthBusy(true);
    try {
      const res = await startOpencodeOauth();
      if (!res || res.error || !res.url) {
        toast(tr("agents.oc_account_failed", { msg: res?.error ? `: ${errDetail(res.error)}` : "" }));
        return;
      }
      setFlow({
        url: res.url,
        flow_id: res.flow_id,
        code: res.user_code || "",
        instructions: res.instructions || "",
        status: tr("git.oauth_waiting"),
      });
      // One look at the attempt, shared by the timer and the focus handler below. Returns true when
      // the flow ended (connected / failed / expired).
      // The attempt is live until it ends, is cancelled or replaced, expires, or the card unmounts.
      // Every await re-checks it, so a response that lands late never touches a newer attempt.
      const deadline = Date.now() + OAUTH_DEADLINE_MS;
      activeAttempt.current = res.flow_id;
      const current = () => activeAttempt.current === res.flow_id;
      // The one place an attempt expires: timer, focus and a response that lands past the deadline
      // all end here, and only the attempt that is still current may show it.
      const expire = () => {
        if (!current()) return;
        activeAttempt.current = null;
        setFlow((f) => (f ? { ...f, status: tr("git.oauth_expired") } : f));
      };
      // true = this attempt must not act any more (replaced, cancelled, ended, or expired now).
      const over = () => {
        if (!current()) return true;
        if (Date.now() >= deadline) {
          expire();
          return true;
        }
        return false;
      };
      let errs = 0;
      let inflight: Promise<boolean> | null = null;
      const run = async (): Promise<boolean> => {
        if (over()) return true;
        let p;
        try {
          p = await pollOpencodeOauth(res.flow_id);
        } catch {
          p = null;
        }
        if (over()) return true;
        if (p && p.connected) {
          activeAttempt.current = null;
          setFlow(null);
          reload();
          return true;
        }
        // failed / expired are terminal states decided by opencode — waiting changes nothing.
        if (p && (p.status === "failed" || p.status === "expired")) {
          activeAttempt.current = null;
          setFlow(null);
          toast(tr("agents.oc_account_denied", { msg: p.message ? `: ${p.message}` : "" }), { kind: "error" });
          return true;
        }
        // A poll that fails is not "still pending": after a few in a row say so, instead of
        // waiting silently on a sign-in whose outcome this card can no longer see.
        if (!p || p.error) {
          errs += 1;
          if (errs === 4) setFlow((f) => (f ? { ...f, status: tr("agents.oc_account_poll_error") } : f));
        } else if (errs > 0) {
          errs = 0;
          setFlow((f) => (f ? { ...f, status: tr("git.oauth_waiting") } : f));
        }
        return false;
      };
      // The timer and both focus events share one request in flight, so a stale failure cannot
      // arrive after a newer success and count as "in a row".
      const check = (): Promise<boolean> => {
        // Past the deadline an in-flight request must not keep "waiting" on screen.
        if (over()) return Promise.resolve(true);
        return (inflight ??= run().finally(() => (inflight = null)));
      };
      checkLogin.current = check;
      poll({
        deadlineMs: OAUTH_DEADLINE_MS,
        firstDelayMs: 3000,
        onExpire: expire,
        step: async () => ((await check()) ? { stop: true } : { stop: false, nextMs: 2500 }),
      });
    } finally {
      setOauthBusy(false);
    }
  };
  const cancelAccountLogin = async () => {
    const id = flow?.flow_id;
    activeAttempt.current = null;
    setFlow(null);
    if (id) await cancelOpencodeOauth(id).catch(() => {});
  };
  const disconnectAccount = async () => {
    await raw("api/connections/opencode/oauth", { method: "DELETE" });
    activeAttempt.current = null;
    setFlow(null);
    reload();
  };

  // The route is ALWAYS named, not just on the two values that used to name themselves: with
  // Go and Zen reduced to "2 keys" the card could not say which of the two bills for the next
  // turn, which is the question this card exists to answer.
  const pill = [
    tr(PILL_LABEL[usage]),
    !off && envs.length > 0 ? tr("agents.oc_key_count", { count: envs.length }) : "",
    usesOpencodeAI && account ? tr("agents.oc_account_only") : "",
  ]
    .filter(Boolean)
    .join(" / ");
  // Mirrors the Agent's usability rule (auth.go's servable): free needs nothing, "own" needs a key
  // that is NOT the opencode.ai one (directKeys, from the provider cards), a fleet engine or the
  // approved custom endpoint (custom_servable, which only the Agent can judge), anything else takes
  // a key or the account. It summarises; registry.ts asks the Agent. The Agent's own `connected`
  // is not used for "own": it counts stored keys the policy hides from this page.
  // The Agent's connected only says the serve may start; launch_ready === false is the live
  // serve reporting that the launch menu has no model, so the pill does not read connected then.
  // Both answer for the route the Agent had when asked: a route picked here since then is not
  // judged by them until the next answer.
  const sameRoute = st?.usage === usage;
  const noModel = !off && sameRoute && !!st?.connected && st.launch_ready === false;
  const live =
    !off &&
    !noModel &&
    (usage === "free"
      ? true
      : usage === "own"
        ? directKeys.length > 0 || engine || st?.custom_servable === true
        : envs.length > 0 || account);
  // After a restart the new serve is not live at once, so for a while no answer is expected rather
  // than final: chase it like a listing being read. restartedOn is the answer on screen when the
  // restart came back; only a later answer can end the chase, since that one still describes the
  // serve that was replaced.
  const stNow = useRef(st);
  stNow.current = st;
  const [restartedOn, setRestartedOn] = useState<{ st: ProviderConn | undefined } | null>(null);
  const restart = useServeRestart(reload, () => setRestartedOn({ st: stNow.current }));
  // Asking again uses refresh: GET /connections alone, quiet, and a failure of it changes nothing
  // on the page. reload would also refetch the member catalogue and count a failure against the
  // whole page, either of which takes the other cards down.
  const { refresh } = useConnections();
  // Why the card is waiting for another answer, if it is: the answer is for another route than the
  // one shown (a choice made here, not yet saved or not yet asked), the live serve's listing is
  // being read, the Agent's serve supervisor is busy (a start, or a health check), or a restart's
  // new serve is not live yet. Each has its own count, so a serve still starting does not use up
  // the asks that wait for its listing.
  const chasePhase = !running || off
    ? ""
    : !sameRoute
      ? "route"
      : !st?.connected || st.launch_ready !== undefined
        ? ""
        : st.launch_ready_pending === true
          ? "listing"
          : st.launch_ready_busy === true
            ? "busy"
            : restartedOn
              ? "restart"
              : "";
  // A route chosen here is its own reason: picking another one starts its count afresh, and so
  // does the bound on asks in a row, which applies while the same choice is followed.
  const chaseKey = chasePhase === "route" ? `route:${usage}` : chasePhase;
  const [asked, setAsked] = useState(0);
  const chase = useRef({ key: "", usage: "", n: 0, total: 0 });
  useEffect(() => {
    const c = chase.current;
    if (usage !== c.usage) {
      c.usage = usage;
      c.total = 0;
    }
    if (chaseKey !== c.key) {
      c.key = chaseKey;
      c.n = 0;
    }
    if (!chaseKey) {
      c.total = 0;
      return;
    }
    if (c.n >= LAUNCH_READY_RETRY_MS.length || c.total >= LAUNCH_READY_MAX_ASKS) {
      if (chasePhase === "restart") setRestartedOn(null);
      return;
    }
    let current = true;
    const t = setTimeout(() => {
      c.n += 1;
      c.total += 1;
      // The next wait starts when this answer (or its failure) is in, even an unchanged one.
      void refresh().then(() => {
        if (current) setAsked((x) => x + 1);
      });
    }, LAUNCH_READY_RETRY_MS[c.n]);
    return () => {
      current = false;
      clearTimeout(t);
    };
  }, [chaseKey, chasePhase, usage, asked, refresh]);
  useEffect(() => {
    if (restartedOn && st !== restartedOn.st && st?.launch_ready !== undefined) setRestartedOn(null);
  }, [restartedOn, st]);

  return (
    <ProviderCard
      id="opencode"
      data-settings-item="credentials.opencode"
      name={kindDisplayName("opencode")}
      status={running ? <StatusPill on={live}>{pill || tr("conn.disconnected")}</StatusPill> : undefined}
    >
      {!running ? (
        <ConnPaused />
      ) : (
        <>
          <OpencodeRestartRow st={st} restart={restart} />
          {noModel && <OpencodeNoModelRow st={st} restart={restart} />}
          <div className="p-body">
            <OpencodeUsageRows allowed={allowed} />
            <OpencodeRouteFallback />
          </div>
          {/* Off hides the credentials entirely rather than greying them: everything below
              is ignored while it is selected, and a form that still invites a key is the
              clearest way to suggest otherwise. The switch's own note carries the
              explanation, so there is nothing else to draw here. */}
          {!off && (
          <>
          {/* Only the sign-in needs an introduction of its own. own / free used to carry one
              too, which repeated what the route they had just selected already said. */}
          {usesOpencodeAI && accountAllowed && (
            <div className="p-desc">
              {tr(presets.length > 0 ? "agents.oc_account_desc" : "cred.oc_account_desc_only")}
            </div>
          )}
          {/* The account sign-in is opencode.ai's, so it is not offered on the route that
              declines opencode.ai — showing a connect button whose result would be ignored is
              how the old card made the route look like it governed less than it does. */}
          {usesOpencodeAI && accountAllowed && (
          <div className="p-body">
            {accountOff ? (
              <div className="p-desc">{tr("agents.oc_account_disabled")}</div>
            ) : account ? (
              <div className="p-who p-who-flush">
                <span className="p-em" title={st?.oauth_label || ""}>
                  {st?.oauth_label || tr("agents.oc_account_connected")}
                </span>
                <DisconnectButton onClick={disconnectAccount} />
              </div>
            ) : flow ? (
              <>
                {/* opencode polls the token itself (mode="auto") and the verification URL
                    already carries the code, so the approval page shows it pre-filled
                    (measured) — the user compares it and approves, pasting nothing. Hence the
                    confirm shape; when the code can't be extracted the steps degrade to
                    just the link. */}
                <DeviceSteps confirm code={flow.code || undefined} url={flow.url} status={flow.status} />
                {!flow.code && flow.instructions && <Hint>{flow.instructions}</Hint>}
                <div className="flow">
                  <button type="button" onClick={cancelAccountLogin}>
                    {tr("common.cancel")}
                  </button>
                </div>
              </>
            ) : (
              <div className="p-opts">
                <button type="button" className="p-opt" disabled={oauthBusy} onClick={startAccountLogin}>
                  <span className="p-opt-t">{tr("agents.oc_account_connect")}</span>
                  <span className="p-opt-s">{tr("agents.oc_account_connect_note")}</span>
                </button>
              </div>
            )}
            <p className="ps-note">{tr("agents.oc_account_note")}</p>
          </div>
          )}
          {/* The usage page is opencode.ai's Go allowance, so it belongs to the routes that
              can spend it. */}
          {usesOpencodeAI && usage !== "free" && <OpencodeWorkspaceRow st={st} reload={reload} />}
          {(presets.length > 0 || envs.length > 0) && (
          <>
          <div className="p-desc">{tr("cred.oc_key_desc")}</div>
          <div className="p-body">
            {active === "go" && (
              <Hint>
                <a href="https://opencode.ai/auth" target="_blank" rel="noopener" className="flow-link">
                  opencode.ai/auth
                </a>
                {tr("agents.oc_hint")}
              </Hint>
            )}
            {issueUrl && <IssueLink url={issueUrl} />}
            {envs.length > 0 && (
              <ul className="oc-keys">
                {envs.map((e: string) => (
                  <li key={e}>
                    <code>{e}</code>
                    {/* Stored but not injected on free / own (auth.go's env()). Saying so
                        here is the difference between "my key is set up" and "my key is set
                        up and being used", which the list could not tell apart. */}
                    {(usage === "own" || usage === "free") && e === "OPENCODE_API_KEY" && (
                      <span className="oc-key-idle">{tr("agents.oc_key_not_injected")}</span>
                    )}
                    <button className="icon danger" title={tr("common.delete")} onClick={() => remove(e)}>
                      ✕
                    </button>
                  </li>
                ))}
              </ul>
            )}
            {presets.length > 0 && (
            <div className="flow">
              <select className="cinput" value={active} onChange={(e) => setPreset(e.target.value)}>
                {presets.map(([v, label]) => (
                  <option key={v} value={v}>
                    {v === "custom" ? tr("agents.oc_custom") : v === "go" ? tr("agents.oc_preset_opencode") : label}
                  </option>
                ))}
              </select>
              {active === "custom" && (
                <input {...NO_AUTOFILL}
                  className="cinput"
                  placeholder={tr("agents.oc_env_placeholder")}
                  value={customEnv}
                  onChange={(e) => setCustomEnv(e.target.value)}
                />
              )}
              <input {...NO_AUTOFILL}
                className="cinput"
                type="password"
                placeholder={envName ? tr("agents.oc_key_value", { env: envName }) : tr("agents.oc_key_fallback")}
                value={key}
                onChange={(e) => setKey(e.target.value)}
              />
              <button disabled={busy || !envName || !key.trim()} onClick={add}>
                {tr("conn.connect")}
              </button>
            </div>
            )}
          </div>
          </>
          )}
          </>
          )}
        </>
      )}
    </ProviderCard>
  );
}
