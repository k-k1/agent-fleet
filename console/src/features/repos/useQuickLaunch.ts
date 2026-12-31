// useQuickLaunch — the ▼ menu's launch into a working copy or an existing space.
// The rail and Active view share the same per-agent model, effort and route rules.
import { apiJSON, errDetail } from "../../core/api/client.ts";
import { useT } from "../../lib/i18n/index.ts";
import { useToast } from "../../ui/ToastProvider.tsx";
import { agentOf } from "../../agents/registry.ts";
import { resolveEffortChoice, resolveEffortOverride, writeRepoLast, resolveModel, resolveStartMode } from "../../lib/repoLast.ts";
import { agentLaunchDefault, useSettings } from "../../lib/settings.ts";
import { requiresConcreteModel, resolveQuickLaunchModel, resolveQuickLaunchRouteModel } from "../../lib/agentModels.ts";
import { autoAddToActiveWorkingSet } from "../../lib/workingSetsStore.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { openSessionTerminal, openSessionTerminalSplit, openSessionChat, openSessionChatSplit } from "../sessions/open.ts";
import { quickLaunchRoute } from "../../agents/launchAccess.ts";
import { quickLaunchModel, routeModelFilter, routeSelectionBody } from "./bedrockProfiles.ts";
import { policyRefusalKey, policyRefusalOf } from "./launchPolicy.ts";
import { useSpacesStore } from "../spaces/store.ts";
import { runningInSpace } from "../spaces/running.ts";
import { holdScope } from "../../core/store/tenant.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import type { Repo } from "./store.ts";
import type { RepoRailContext } from "./useRepoRail.ts";

/** "dialog": the launch needs a choice such as a route or confirmation of a busy space. */
export type QuickLaunch = (target: Pick<Repo, "name" | "path"> | { space: string }, kind: string, split: boolean) => Promise<void | "dialog">;

export function useQuickLaunch(access: RepoRailContext["access"]): QuickLaunch {
  const settings = useSettings(); // default model for a claude launch
  const tr = useT();
  const toast = useToast();
  const refreshSessions = useSessionsStore((s) => s.refresh);
  return async (target, kind, split) => {
    const space = "space" in target ? target.space : "";
    const repo = "name" in target ? target.name : "";
    // The create, its retry and everything written after it belong to the scope of the click.
    const held = holdScope();
    const current = () => held() && (!space || useWorkspaceStore.getState().state === "running");
    if (!current()) return;
    if (space && agentOf(kind).caps.runsInDir && runningInSpace(useSessionsStore.getState().sessions, space)) return "dialog";
    const { model: hasModel, effort: hasEffort } = agentOf(kind).caps;
    const defaults = agentLaunchDefault(settings, kind);
    const effortChoice = hasEffort ? resolveEffortChoice(kind, repo, defaults.effort) : "";
    const effort = hasEffort ? resolveEffortOverride(kind, effortChoice, defaults.effort) : "";
    // Kinds that can start in plan mode (planMode or tuiStartMode) honour the saved
    // default, so the per-repo start mode picked in the launch modal also applies to a
    // quick launch.
    const startMode =
      agentOf(kind).caps.planMode || agentOf(kind).caps.tuiStartMode
        ? resolveStartMode(kind, repo, defaults.startMode)
        : "normal";
    // The route follows the member's saved default, the same rules as the dialog's preselect
    // (ADR 0138 D11b). A default that cannot be used, or a kind that cannot launch without a
    // route choice, opens the dialog instead of running on a route the member did not choose.
    // A space's shell needs no credential route, and the space form only offers agents.
    const plan: ReturnType<typeof quickLaunchRoute> =
      space && kind === "shell" ? {} : quickLaunchRoute(kind, access.kinds, settings.agentLaunchDefaults[kind]?.route);
    if (plan === "dialog") return "dialog";
    const route = plan.route?.route ?? "";
    const accepts = routeModelFilter(kind, route);
    const resolvedModel = hasModel ? resolveModel(kind, repo, defaults.model) : "";
    const scoped = hasModel && route && agentOf(kind).routeScopedModels
      ? await resolveQuickLaunchRouteModel(kind, route, resolvedModel, accepts)
      : undefined;
    const model = hasModel
      ? scoped?.model ?? await resolveQuickLaunchModel(kind, resolvedModel, accepts)
      : "";
    if (!current()) return;
    if (!model && requiresConcreteModel(kind)) return "dialog";
    const body: Record<string, unknown> = "space" in target ? { space: { folder: space }, kind } : { dir: target.path, kind };
    if (plan.route) {
      if (scoped?.connection && plan.route.connection && scoped.connection !== plan.route.connection) return "dialog";
      body.route = routeSelectionBody(plan.route.route, scoped?.connection || plan.route.connection);
    }
    // A quick launch defaults to managed like any new session (docs/log/27 §9.2 —
    // opencode). The CLI is reachable through the driver choice in the start-work modal.
    if (agentOf(kind).managedDriver) body.driver = "managed";
    // A remembered model that runs only on a route (a Bedrock one) is not sent with no route;
    // the dialog opens instead so a model can be chosen.
    const q = quickLaunchModel(kind, model, !!plan.route);
    if (q === "dialog") return "dialog";
    if (q.model) body.model = q.model;
    if (effort) body.effort = effort;
    body.mode = startMode;
    let res = await apiJSON("api/sessions", "POST", body);
    if (!current()) return;
    // An old Agent (the P1.5 generation) rejects managed outright; retry with tui.
    if (res?.error && body.driver === "managed" && (res.error as { code?: string }).code === "driver_unsupported") {
      delete body.driver;
      if (!agentOf(kind).caps.tuiEffort) delete body.effort;
      if (!agentOf(kind).caps.tuiStartMode) delete body.mode;
      res = await apiJSON("api/sessions", "POST", body);
      if (!current()) return;
    }
    if (res && res.error) {
      const code = typeof res.error === "object" ? res.error.code : "";
      if (space && code === "space_busy") {
        void refreshSessions();
        return "dialog";
      }
      if (space && code === "space_not_found") void useSpacesStore.getState().refresh();
      // A refusal of the credential policy is said in the Console's own words, and what the
      // menu offers is asked again.
      const policy = policyRefusalOf(res.error);
      if (policy) {
        toast(tr(policyRefusalKey(policy)), { kind: "error" });
        void access.refresh();
        return;
      }
      // errDetail: a generic code (runtime_failed and friends) carries the why in message only.
      toast(tr("rp.launch_failed", { err: errDetail(res.error) }));
      return;
    }
    // Space sessions have no repository membership to inherit.
    if (space) autoAddToActiveWorkingSet("sessions", res.name);
    else writeRepoLast(repo, kind, hasModel ? model : undefined, effortChoice, startMode);
    void refreshSessions();
    const chat = agentOf(kind).caps.chat;
    (chat
      ? split ? openSessionChatSplit : openSessionChat
      : split ? openSessionTerminalSplit : openSessionTerminal)(res.name);
  };
}
