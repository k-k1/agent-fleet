import type { ReactNode } from "react";
import { useCallback, useId, useEffect, useRef, useState } from "react";
import { isTransientErr, errText, rawJSON } from "../../../core/api/client.ts";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import { Icon } from "../../../ui/Icon.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
// The wire contract (types, masked-secret round-trip, form↔definition mapping)
// lives beside this file so its rules are unit-tested — see mcpWire.test.ts.
import { deleteMcpServer, getMcpRegistry, putMcpSecrets, refreshTenantMcp, saveMcpServer, testMcpServer } from "./mcpApi.ts";
import { assertBody } from "../workspace/workspaceApi.ts";
import { isOk } from "../api.ts";
import type { ConnectLists } from "../connect/connectLists.ts";
import { usePageReads } from "../connect/useAnswer.ts";
import { useApiSave } from "../parts/useApiSave.ts";
import { useSettingsTarget } from "../parts/useSettingsTarget.ts";
import { useSettingsUI } from "../store.ts";
import { bodyOf, emptyForm, formOf, probeOfAnswer } from "./mcpWire.ts";
import type { Form, McpServer, ProbeResult, Registry } from "./mcpWire.ts";
// Egress allowlist tie-in (docs/log/48 §9): a remote server the deployment's proxy will not
// let the workspace reach is warned about here, where it can still be acted on.
import { useEgressCheck } from "./EgressNote.tsx";
import { hostsOf } from "./egressCheck.ts";
import { fmtDateTime, DATETIME_FULL } from "../../../lib/intl.ts";
import { ServerRow } from "./mcpServerRow.tsx";
import { GroupOAuthPanel, askedOnRow } from "./mcpOAuthPanel.tsx";
import { OAuthBoardContext, groupsOf, isOAuthServer, panelServer, useOAuthBoardState } from "./mcpOAuthBoard.tsx";
import { SecretsForm, ServerForm } from "./mcpServerForm.tsx";
import { signInStillOpen, takeReturn } from "./mcpOAuth.ts";
import type { OAuthStatus } from "./mcpOAuth.ts";
import { labelByName, outcomeKind, outcomeText, signInSubject } from "./mcpOAuthSignal.ts";
import { useInterval } from "../../../lib/useInterval.ts";
import { McpCatalog, useCatalogInfo } from "./McpCatalog.tsx";
import { getCatalogStatus } from "./mcpCatalogApi.ts";
import { checkedCatalogServers } from "./mcpCatalogWire.ts";
import type { CatalogRefStatus } from "./mcpCatalogWire.ts";

// McpTab — the member's own MCP server registry (docs/log/48 P1 + ADR0031). Lists the
// EFFECTIVE registry (builtin ∪ tenant ∪ user) as one table, because that is what the
// assistants and sessions actually see; origin decides what is editable here:
//   user    … full CRUD
//   tenant  … read-only, but locally disableable (the member's escape hatch when a
//             distributed server breaks their session launches)
//   builtin … the ops integrations (PagerDuty / Grafana / CloudWatch / AWS), configured on
//             the ops monitoring tab — shown so the list isn't lying by omission.
//
// Secrets (env / header VALUES) never come back from the agent: they arrive as "***"
// and are sent back unchanged to keep the stored value (mcpreg.MergeSecrets). So the
// form can be opened, edited and saved without ever handling the real credential.
//
// Everything here lives in the workspace's encrypted store, so the tab is gated on a
// running workspace — a stopped one would otherwise render an empty registry as if the
// user had registered nothing.

const WATCH_REFRESH_MS = 30_000;

/** `lists` is what the list of connections knows: the page starts from it and tells it what it reads. It
 *  reads again when `fresh` changes. Mounted again for another tenant or member (ConnectPage.tsx). */
export function McpTab({ lists, fresh }: { lists?: Pick<ConnectLists, "mcpServers" | "mcpSignIns">; fresh?: string } = {}) {
  const tr = useT();
  const running = useWorkspaceStore((s) => s.state) === "running";
  const toast = useToast();
  // The failed sign-in the browser just came back from (set once by McpOAuthReturn), so its row
  // can offer the dynamic-registration retry.
  const [failedReturn] = useState(() => {
    const r = takeReturn();
    return r && !r.ok ? r : null;
  });

  const [reg, setReg] = useState<Registry | null>(lists?.mcpServers.value ?? null);
  const begin = usePageReads(lists?.mcpServers);
  const [form, setForm] = useState<Form | null>(null);
  // Probe results keyed by server id ("" = the unsaved form), so a test result stays
  // pinned to the row that produced it across a reload.
  const [probes, setProbes] = useState<Record<string, ProbeResult>>({});
    const { saving: refreshing, save: refresh } = useApiSave(refreshTenantMcp);
  // Which tenant user_secret row is having its values entered ("" = none).
  const [secretFor, setSecretFor] = useState<McpServer | null>(null);
  // Every remote destination on screen, including the one being typed into the open form.
  // Declared here (not after the loading guards) because it feeds a hook.
  const { check: egress, recheck: recheckEgress } = useEgressCheck(
    hostsOf([...(reg?.servers || []).map((s) => s.url), form?.url]),
  );

  // The sign-in statuses of the OAuth rows, read together so that servers sharing one grant are
  // shown as one panel and a sign-in on any of them refreshes all.
  const board = useOAuthBoardState(reg?.servers ?? [], running, reg?.tenantFetchedAt ?? 0);

  // openSettings("mcp", { target: "mcp:<server id>" }). Not before the sign-in statuses are read:
  // they move a server into the panel of its shared sign-in.
  const root = useRef<HTMLDivElement>(null);
  const settled = !!reg && reg.servers.every((s) => !isOAuthServer(s) || !!board.statuses[s.id] || !!board.errors[s.id]);
  useSettingsTarget(root, running && settled);

  const reportSignIns = lists?.mcpSignIns.set;
  useEffect(() => {
    if (!running || !settled) return;
    // The board keeps the last status of a server it could not read again. That one confirms nothing.
    const states = Object.fromEntries(Object.entries(board.statuses).filter(([id]) => !board.errors[id]));
    reportSignIns?.({ states, unread: Object.keys(board.errors).length > 0 });
  }, [running, settled, board.statuses, board.errors, reportSignIns]);

  // What a sign-in started from this tab came to, said once whichever row or panel started it (it may
  // have been rebuilt meanwhile). The board has re-read the statuses before telling us, and "Signed
  // in" is said only when the status agrees; a failure only when the Agent no longer holds the
  // started sign-in (a made-up return URL leaves it there).
  const { onNotice, clearPending } = board;
  useEffect(
    () =>
      onNotice((d, all, finished) => {
        const st = all[d.server] ?? null;
        // The name comes from this tab's own server list, never from the notice.
        const own = reg?.servers.find((x) => x.id === d.server);
        const subject = own ? signInSubject(tr, own.label || own.name, st, labelByName(reg?.servers ?? [])) : undefined;
        // Whatever the notice said: the status read after it shows the new grant (a stray failure
        // notice read after the exchange ended), and the board tells the end once.
        if (finished) {
          toast(outcomeText(tr, "ok", subject), { kind: "success" });
          return;
        }
        if (d.outcome === "ok") return;
        // An old grant still reading "connected" is a failed re-sign-in, not a made-up notice: the
        // Agent consumed the started sign-in and is no longer exchanging its code, which a made-up
        // notice never causes.
        if (!st || signInStillOpen(st)) return;
        clearPending(d.server);
        toast(outcomeText(tr, d.outcome, subject), { kind: outcomeKind(d.outcome) });
      }),
    [onNotice, clearPending, toast, tr, reg],
  );

  // A CP 502 while the agent is still booting must not render as "no servers
  // registered" — retry, and never downgrade a snapshot we already have
  // (the useConnections / ws-boot-view lesson).
  // Only the newest request may write `reg`: overlapping reloads (timer, focus, save) can answer
  // out of order, and a stale answer would re-disable a checkbox a newer one had enabled.
  const load = useCallback((why: "page" | "change" | "form") => {
    const read = begin(why === "change");
    const giveUp = () => {
      // The reads for an open form only look for its switch. Were their failure to put the list in doubt, an
      // empty one would be hidden with the form, and what is typed in it, in the middle of the work.
      if (why === "form" ? read.newest() : read.failed()) setReg((prev) => prev ?? { servers: [] });
    };
    const attempt = (left: number) => {
      getMcpRegistry()
        .then((d) => {
          if (isOk(d) && Array.isArray(d.servers)) {
            if (read.ok(d)) setReg(d);
            return;
          }
          if (left > 0 && isTransientErr(d)) setTimeout(() => attempt(left - 1), 1200);
          else giveUp();
        })
        .catch(() => {
          if (left > 0) setTimeout(() => attempt(left - 1), 1200);
          else giveUp();
        });
    };
    attempt(2);
  }, [begin]);
  const changed = useCallback(() => load("change"), [load]);
  useEffect(() => {
    if (running) load("page");
  }, [running, load, fresh]);

  // While a form is open, re-read the registry when it opens, on window focus and every
  // WATCH_REFRESH_MS, so a tenant administrator turning the watch-source switch on enables the
  // checkbox without reopening the form. It only replaces `reg`; the form's own state is
  // never touched, so what the member already typed survives.
  const formOpen = form !== null;
  const watchSwitch = useCallback(() => load("form"), [load]);
  useEffect(() => {
    if (!running || !formOpen) return;
    watchSwitch();
    window.addEventListener("focus", watchSwitch);
    return () => window.removeEventListener("focus", watchSwitch);
  }, [running, formOpen, watchSwitch]);
  useInterval(watchSwitch, running && formOpen ? WATCH_REFRESH_MS : null);

  // Definite false only; see Registry.watchSources.
  const watchBlocked = reg?.watchSources === false;

  // The MCP catalog (ADR 0150): offered only where the deployment has it on.
  const catalogInfo = useCatalogInfo(running);
  const [catalogOpen, setCatalogOpen] = useState(false);
  // The daily check of the definitions added from the catalog, keyed by definition id. Asked on every
  // registry read that holds any, so a reload shows a sign-in's issuer and a pending check as they
  // are now. The Control Plane reads the member's definitions from the Agent and renews the claims
  // on those alone, so the read that finds none left after some were shown asks once more: that is
  // what releases the claims of the last one deleted. A member who never had one is never asked.
  const [catalogStatus, setCatalogStatus] = useState<Record<string, CatalogRefStatus>>({});
  const catalogOn = catalogInfo !== null && catalogInfo !== "off";
  // hadChecked: claims may still stand. It is cleared only by a request that found none and was
  // answered, and is the newest one, so a failed release is sent again on the next read.
  const hadChecked = useRef(false);
  const statusSeq = useRef(0);
  useEffect(() => {
    if (!catalogOn || !reg) return;
    const some = checkedCatalogServers(reg.servers).length > 0;
    if (!some && !hadChecked.current) return;
    if (some) hadChecked.current = true;
    const seq = ++statusSeq.current;
    let live = true;
    void getCatalogStatus()
      .then((r) => {
        if (!isOk(r) || !Array.isArray(r.refs)) return;
        if (!some && seq === statusSeq.current) hadChecked.current = false;
        if (live) setCatalogStatus(Object.fromEntries(r.refs.map((x) => [x.id, x])));
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [catalogOn, reg]);

  const save = async (f: Form) => {
    const res = await saveMcpServer(f.id, bodyOf(f, watchBlocked));
    if (res && !isOk(res)) {
      toast(tr("mcp.save_failed", { msg: errText(res.error) }));
      return false;
    }
    setForm(null);
    changed();
    return true;
  };

  const test = async (f: Form): Promise<void> => {
    const key = f.id;
    setProbes((p) => {
      const { [key]: _drop, ...rest } = p;
      return rest;
    });
    // Unlike save, the probe keeps targets.watch: /test is not behind the CP's watch gate, and the
    // Agent narrows the probe environment for a watch source.
    const res = await testMcpServer(bodyOf(f));
    setProbes((p) => ({ ...p, [key]: probeOfAnswer(res, errText) }));
  };

  const setEnabled = async (s: McpServer, on: boolean) => {
    const res = await rawJSON(`api/mcp-servers/${encodeURIComponent(s.id)}/enabled`, "POST", { enabled: on });
    if (!res.ok) {
      const j = await res.json().catch(() => null);
      toast(tr("mcp.save_failed", { msg: errText(j?.error) || String(res.status) }));
      return;
    }
    changed();
  };

  const remove = async (s: McpServer) => {
    const r = await deleteMcpServer(s.id);
    if (r && !isOk(r)) {
      toast(tr("mcp.save_failed", { msg: errText(r.error) }));
      return;
    }
    if (form?.id === s.id) setForm(null);
    changed();
  };

  // Pull the tenant-distributed set now instead of waiting for the agent's 5-minute
  // poll (docs/log/48 §6). A failure is surfaced verbatim — a silently stale list is the
  // thing this button exists to rule out.
  const refreshTenant = async () => {
    const r = await refresh();
    if (r.status === "failed") {
      toast(tr("mcp.tenant_refresh_failed", { msg: r.error }));
      return;
    }
    if (r.status !== "ok") return;
    // A JSON null body threw on `d.servers` before; keep that failure path.
    assertBody(r.value);
    const d = r.value;
    // Not taken from this answer: a row may have been changed since it was asked for.
    changed();
    // Rows the CP could not decrypt, and rows this agent refused, are both absent from
    // the list. Saying so beats letting the member conclude the admin never added them.
    const unreadable = Number(d.fetch?.unreadable) || 0;
    const dropped = Number(d.fetch?.dropped) || 0;
    if (unreadable + dropped > 0) toast(tr("mcp.tenant_incomplete", { n: unreadable + dropped }), { kind: "warn" });
  };

  // Store the member's own header values for a tenant user_secret definition. Lands in
  // this workspace's encrypted store; the distributed definition is never modified.
  const saveSecrets = async (s: McpServer, headers: Record<string, string>) => {
    const d = await putMcpSecrets(s.id, headers);
    if (d && !isOk(d)) {
      toast(tr("mcp.save_failed", { msg: errText(d.error) }));
      return false;
    }
    setSecretFor(null);
    changed();
    return true;
  };

  // Stopped: the frame around the page says so, and offers to start it.
  if (!running) return null;
  if (!reg) return <p className="muted pad">{tr("common.loading")}</p>;

  // The list in display order: a shared sign-in's panel, then its members together; every other
  // server where it stands.
  const groups = groupsOf(reg.servers, board.statuses);
  const order: ({ kind: "group"; key: string; members: McpServer[] } | { kind: "server"; s: McpServer })[] = [];
  const emitted = new Set<string>();
  for (const s of reg.servers) {
    const g = groups.find((x) => x.ids.includes(s.id));
    if (!g) order.push({ kind: "server", s });
    else if (!emitted.has(g.key)) {
      emitted.add(g.key);
      order.push({ kind: "group", key: g.key, members: g.ids.map((id) => reg.servers.find((x) => x.id === id)!) });
    }
  }
  const row = (s: McpServer, grouped: boolean) =>
    form && form.id === s.id ? (
      <li key={s.id} className="ssm-item">
        <ServerForm
          form={form}
          setForm={setForm}
          onSave={save}
          onTest={test}
          probe={probes[s.id]}
          egress={egress}
          onProposed={recheckEgress}
          submitLabel={tr("common.save")}
          watchBlocked={watchBlocked}
        />
      </li>
    ) : secretFor && secretFor.id === s.id ? (
      <li key={s.id} className="ssm-item">
        <SecretsForm s={s} onSave={saveSecrets} onCancel={() => setSecretFor(null)} />
      </li>
    ) : (
      <ServerRow
        key={s.id}
        s={s}
        probe={probes[s.id]}
        egress={egress}
        onProposed={recheckEgress}
        onEdit={() => setForm(formOf(s))}
        onTest={() =>
          void test(formOf(s)).then(() => {
            // The test may have made or cleared the server's last refusal (an authenticated call).
            if (isOAuthServer(s)) void board.load(s.id);
          })
        }
        onToggle={(on) => void setEnabled(s, on)}
        onDelete={() => void remove(s)}
        onEnterSecrets={() => setSecretFor(s)}
        failedReturn={failedReturn}
        grouped={grouped}
        catalog={catalogStatus[s.id]}
        onChanged={changed}
      />
    );
  const shadowed = reg.shadowed || [];
  const hasTenant = reg.servers.some((s) => s.origin === "tenant") || !!reg.tenantFetchedAt;
  return (
    <OAuthBoardContext.Provider value={board}>
    <div className="mcp-tab" ref={root} data-settings-item="mcp.servers">
      <p className="muted ds-note">{tr("mcp.intro")}</p>
      {/* Project scope (a repository's .mcp.json and friends) is a separate axis (docs/log/56
          P0); this tab covers only the effective registry (user/tenant/builtin). One line of
          signposting so the tab is not a dead end (docs/log/57 §3). */}
      <p className="muted ds-note">{tr("mcp.project_scope_note")}</p>
      {shadowed.length > 0 && (
        <p className="ps-note ps-note-warn">{tr("mcp.shadowed", { names: shadowed.join(", ") })}</p>
      )}
      {/* Tenant distribution status. Shown only once a set has actually been fetched:
          on a deployment without the bridge (no CP public URL) there is nothing to say,
          and an unexplained "last fetched: never" reads as a fault. */}
      {hasTenant && (
        <div className="mcp-tenant-bar">
          <span className="muted">
            {reg.tenantFetchedAt
              ? tr("mcp.tenant_fetched_at", { when: fmtDateTime(reg.tenantFetchedAt * 1000, DATETIME_FULL) })
              : tr("mcp.tenant_never_fetched")}
          </span>
          <button className="ghost mcp-btn" disabled={refreshing} onClick={() => void refreshTenant()}>
            <Icon name="refresh" /> {refreshing ? tr("mcp.tenant_refreshing") : tr("mcp.tenant_refresh")}
          </button>
        </div>
      )}
      {reg.servers.length === 0 ? (
        <p className="muted mcp-empty">{tr("mcp.empty")}</p>
      ) : (
        <ul className="ssm-list mcp-list">
          {order.map((it) =>
            it.kind === "group" ? (
              <GroupCard key={"group:" + it.key} panel={panelServer(it.members, board.statuses)} members={it.members} statuses={board.statuses}>
                {it.members.map((m) => row(m, true))}
              </GroupCard>
            ) : (
              row(it.s, false)
            ),
          )}
        </ul>
      )}
      {catalogOn && catalogOpen && (
        <McpCatalog
          info={catalogInfo}
          servers={reg.servers}
          onAdded={changed}
          onClose={() => setCatalogOpen(false)}
        />
      )}
      {catalogOn && !catalogOpen && !form && (
        <button className="ghost ssm-add-toggle mcp-catalog-toggle" data-settings-item="mcp.catalog" onClick={() => setCatalogOpen(true)}>
          <Icon name="search" /> {tr("mcp.catalog_open")}
        </button>
      )}
      {form && form.id === "" ? (
        <div className="mcp-newform">
          <ServerForm
            form={form}
            setForm={setForm}
            onSave={save}
            onTest={test}
            probe={probes[""]}
            egress={egress}
            onProposed={recheckEgress}
            submitLabel={tr("mcp.add")}
            watchBlocked={watchBlocked}
          />
        </div>
      ) : (
        !form && (
          <button className="ghost ssm-add-toggle" onClick={() => setForm(emptyForm())}>
            <Icon name="add" /> {tr("mcp.add")}
          </button>
        )
      )}
    </div>
    </OAuthBoardContext.Provider>
  );
}

// GroupCard is one shared sign-in as one list item: the panel, then the members it covers as a nested
// list labelled by the panel's members line. Members stay rows of their own (an edit or secret form
// replaces a row in place inside this list), so nothing outside the card can read as covered by it.
function GroupCard({ panel, members, statuses, children }: { panel: ReturnType<typeof panelServer>; members: McpServer[]; statuses: Record<string, OAuthStatus>; children: ReactNode }) {
  const headingId = useId();
  // Asked for one member, the panel is the place to go: the sign-in is there and not on the row,
  // unless what that member needs is on its row.
  const asked = useSettingsUI((s) => s.settingsTarget);
  const target = members.filter((m) => !askedOnRow(statuses[m.id])).map((m) => "mcp:" + m.id).find((x) => x === asked);
  return (
    <li className="ssm-item mcp-group" data-testid="mcp-group" data-settings-target={target}>
      <GroupOAuthPanel {...panel} members={members} headingId={headingId} />
      <ul className="mcp-group-members" aria-labelledby={headingId} data-testid="mcp-group-members">
        {children}
      </ul>
    </li>
  );
}

// --- list row --------------------------------------------------------------------
