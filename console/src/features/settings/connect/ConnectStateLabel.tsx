import { useT } from "../../../lib/i18n/index.ts";
import type { ConnectState } from "./connectState.ts";

const LABEL = {
  connected: "conn.connected",
  "sign-in": "connpage.state_sign_in",
  permission: "connpage.state_permission",
  confirm: "connpage.state_confirm",
  login: "connpage.state_login",
  secret: "connpage.state_secret",
  set: "connpage.state_set",
  unset: "connpage.state_unset",
  none: "conn.disconnected",
} as const;
const COLOR: Partial<Record<ConnectState["is"], string>> = {
  connected: "connected", count: "connected", set: "connected", "sign-in": "attention", permission: "attention", confirm: "attention", login: "attention", secret: "attention",
};

/** The state in words, coloured too. Nothing while the workspace is stopped: the page says that once. */
export function ConnectStateLabel({ state }: { state: ConnectState }) {
  const tr = useT();
  if (state.is === "absent" || (state.is === "unknown" && state.why === "stopped")) return null;
  const text =
    state.is === "count" ? tr("connpage.state_count", { n: state.n }) : state.is === "unknown" ? tr(state.why === "failed" ? "conn.check_failed" : "conn.checking") : tr(LABEL[state.is]);
  const color = COLOR[state.is];
  return <span className={"agent-state" + (color ? ` agent-state--${color}` : "")}>{text}</span>;
}
