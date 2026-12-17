// What a saved default route (Settings > Agents) asks of a caller that names no route: the image
// studio's attach and the memo queue. Under a restriction the Agent fills that default in, so the
// connection it names must still be held, and a Bedrock one needs a model that runs on it.
import { useEffect, useState } from "react";
import { api } from "../../core/api/client.ts";
import { agentOf } from "../../agents/registry.ts";
import { awsProfileId, unaffordableMin, type HeldBindings, type LiveKindAccess, type ProvidedRouteAccess, type RouteSel } from "../../agents/launchAccess.ts";
import { bedrockModelOk, markedProfiles, routeModelFilter } from "./bedrockProfiles.ts";

const UNKNOWN: HeldBindings = { profileIds: null, lcppBinding: null };

/** The connections saved defaults can name, read only for the routes in `routes`. Unlike the
 *  launch dialog's profile list, a failed read stays unknown: it must not take an agent away.
 *  A screen that stays open passes `revision` to read them again when it changes. */
export function useHeldBindings(routes: readonly (string | undefined)[], identity: string, revision?: unknown): HeldBindings {
  const wantProfiles = routes.includes("bedrock");
  const wantLcpp = routes.includes("member-llamacpp");
  const [answer, setAnswer] = useState<{ owner: string } & HeldBindings>({ owner: "", ...UNKNOWN });
  useEffect(() => {
    if (!wantProfiles && !wantLcpp) return;
    let live = true;
    const set = (patch: Partial<HeldBindings>) =>
      live && setAnswer((a) => ({ ...(a.owner === identity ? a : UNKNOWN), owner: identity, ...patch }));
    if (wantProfiles)
      api("api/ssm/profiles")
        .then((d) => Array.isArray(d) && set({ profileIds: markedProfiles(d).map((p) => p.id) }))
        .catch(() => undefined);
    if (wantLcpp)
      api("api/connections")
        .then((d) => {
          const c = d?.lcpp;
          // Connected with no binding is a record written before bindings: unknown, not gone.
          if (c) set({ lcppBinding: c.connected ? c.binding || null : "" });
        })
        .catch(() => undefined);
    return () => {
      live = false;
    };
  }, [wantProfiles, wantLcpp, identity, revision]);
  // Masked by what is wanted now, so an answer read for an earlier default is not handed out.
  const own = answer.owner === identity ? answer : UNKNOWN;
  return { profileIds: wantProfiles ? own.profileIds : null, lcppBinding: wantLcpp ? own.lcppBinding : null };
}

/** The models a saved Bedrock default can run, for a create that names no route. */
export type SavedModelRule =
  /** One Bedrock model id, typed (claude on the member's profile). */
  | { type: "bedrock-id"; profileId: string }
  /** One of the deployment route's listed models. */
  | { type: "provided"; provided: ProvidedRouteAccess }
  /** The kind's own picker, narrowed to the route's models (opencode: amazon-bedrock/…). */
  | { type: "filter"; fits: (id: string) => boolean };

// The Agent's test of what follows the prefix, before any #variant (opencode route.go
// bedrockModelRe): a typed id can carry the prefix and still be refused.
const PREFIXED_MODEL_RE = /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,299}$/;

/** null when the saved default asks nothing of the model: no restriction (the Agent fills nothing
 *  in), or a route that runs the kind's ordinary models. */
export function savedModelRule(
  kind: string,
  k: LiveKindAccess | undefined,
  saved: RouteSel | undefined,
  restricted: boolean,
): SavedModelRule | null {
  if (!restricted || !saved || !k?.routes?.includes(saved.route)) return null;
  if (saved.route !== "bedrock" && saved.route !== "bedrock-deployment") return null;
  const prefix = agentOf(kind).routeModelPrefix?.[saved.route];
  if (prefix) {
    const fits = routeModelFilter(kind, saved.route);
    return fits ? { type: "filter", fits: (id) => fits(id) && PREFIXED_MODEL_RE.test(id.slice(prefix.length).split("#")[0]) } : null;
  }
  if (saved.route === "bedrock") {
    const profileId = awsProfileId(saved.connection);
    return profileId ? { type: "bedrock-id", profileId } : null;
  }
  const provided = k.providedRoutes?.find((p) => p.route === saved.route && !p.exhausted);
  return provided ? { type: "provided", provided } : null;
}

/** startsNow: also refuse a listed model the month's budget cannot pay one call of. A queue's run
 *  starts later, past a reset perhaps, and the Agent's create takes any listed model. */
export function savedModelFits(rule: SavedModelRule | null, model: string, startsNow = false): boolean {
  if (!rule) return true;
  if (rule.type === "bedrock-id") return bedrockModelOk(model.trim());
  if (rule.type === "filter") return rule.fits(model);
  return rule.provided.models.includes(model) && !(startsNow && unaffordableMin(rule.provided, model) !== undefined);
}
