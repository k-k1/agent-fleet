// connectApi — typed wrappers for the endpoints behind the git-hosting (GitCards) and
// operations (OpsCards) connection cards. The paths stay string literals here:
// control-plane/console_routes_test.go reads them as text to prove each one has a route.
//
// Replies follow api.ts: `T | { error }`, told apart by `isOk`. Request types list exactly the
// members the cards send; a credential only ever travels in the member named below, and no type
// here carries a response field that could hold one (the Agent echoes status, never a secret).
import { api, apiJSON, raw, type ApiError } from "../../../core/api/client.ts";
import type { ConnectionsStatus, ProviderConn } from "../../../types/session.ts";
import type { Reply } from "../api.ts";

/** The error member of a failed reply; undefined for a real answer (or no answer at all). */
export const replyError = (r: Reply<unknown> | null | undefined): ApiError | undefined =>
  (r as { error?: ApiError } | null | undefined)?.error || undefined;

// --- GET /api/connections: the slices of an entry the cards read -------------------------

/** A git-hosting entry (workspace/agent/connections.go gitConnStatus / bitbucketStatus).
 *  `username` / `email` / `commit*` appear only once an account is known. */
export type GitHostConn = ProviderConn & {
  username?: string;
  email?: string;
  commitName?: string;
  commitEmail?: string;
  /** GitHub only: the stored token can no longer be renewed. */
  reconnect_needed?: boolean;
};

/** PagerDuty: `host` is set only for the EU override. */
export type PagerDutyConn = ProviderConn & { host?: string };

/** One of several connections of a tool (#5778): a stable non-secret id and the member's label
 *  ("" for the only connection of a tool). The first one is the one the top-level fields describe. */
export type OpsConnMeta = { id: string; label?: string };

/** Grafana's own fields: the instance URL. */
export type GrafanaFields = { url?: string };
/** CloudWatch (awsProfileStatus): the profile name, plus `region` / `sso` when set. */
export type AwsProfileFields = { profile?: string; region?: string; sso?: boolean };
/** Agent Toolkit for AWS: the CloudWatch fields plus the endpoint region and the write opt-in. */
export type AwsMcpFields = AwsProfileFields & { endpoint?: string; write?: boolean };
/** Zabbix (#6132): the frontend URL and the Zabbix user, never the password. */
export type ZabbixFields = { url?: string; user?: string };

/** A tool's GET /connections entry: the first connection's fields at the top, and every
 *  connection in `connections`. An Agent from before #5778 sends no `connections`. */
type OpsToolConn<F> = ProviderConn & F & { connections?: (OpsConnMeta & F)[] };

export type GrafanaConn = OpsToolConn<GrafanaFields>;
export type CloudWatchConn = OpsToolConn<AwsProfileFields>;
export type AwsMcpConn = OpsToolConn<AwsMcpFields>;
export type ZabbixConn = OpsToolConn<ZabbixFields>;

export const getConnections = (): Promise<Reply<ConnectionsStatus>> => api("api/connections");

// --- GET /api/git-oauth (CP-native: which OAuth buttons the tenant can offer) -------------

export type GitOAuthAvailability = {
  configured?: boolean;
  /** GitHub only: set when the tenant's app is a GitHub App (issue #1667). */
  app_type?: "github_app";
  install_url?: string;
};

export const getGitOAuthAvailability = (): Promise<Reply<Record<string, GitOAuthAvailability>>> =>
  api("api/git-oauth");

// --- GitHub device flow (control-plane/internal/connectsrv) ---------------------------

export type GithubOAuthStart = {
  flow_id: string;
  user_code: string;
  verification_uri: string;
  /** Seconds between polls. */
  interval: number;
  /** Seconds until the device code lapses. */
  expires_in: number;
};

/** One poll answer: `pending` (optionally with a slowed `interval`) or `connected` with what
 *  still stands between the member and a working clone. */
export type GithubOAuthPoll = {
  pending?: boolean;
  interval?: number;
  connected?: boolean;
  /** The token carries no renewal, so it stops working after about eight hours. */
  token_expires?: boolean;
  install_url?: string;
  /** The GitHub App is installed on no repository. */
  not_installed?: boolean;
};

export const startGithubOAuth = (): Promise<Reply<GithubOAuthStart>> =>
  api("api/connections/git/github/oauth/start", { method: "POST" });
export const pollGithubOAuth = (flowId: string): Promise<Reply<GithubOAuthPoll>> =>
  apiJSON("api/connections/git/github/oauth/poll", "POST", { flow_id: flowId });

// --- Bitbucket OAuth start (control-plane/internal/connectsrv) ----------------------------

export type BitbucketOAuthStart = { authorize_url: string };

export const startBitbucketOAuth = (): Promise<Reply<BitbucketOAuthStart>> =>
  api("api/connections/git/bitbucket/oauth/start");

// --- Pasted-token connections (workspace/agent/connections.go handlePutGitConn) ------------

/** The answer of a token save: `warn` is "no_write" (Bitbucket) when the token cannot push,
 *  `renewable` only for a GitHub App pair. */
export type GitConnectReply = {
  connected: boolean;
  host: string;
  username: string;
  renewable?: boolean;
  warn?: string;
};

export const connectGithubToken = (token: string): Promise<Reply<GitConnectReply>> =>
  apiJSON("api/connections/git/github.com", "PUT", { token });
export const connectBitbucketToken = (username: string, token: string): Promise<Reply<GitConnectReply>> =>
  apiJSON("api/connections/git/bitbucket.org", "PUT", { username, token });
export const disconnectGithub = (): Promise<Response> => raw("api/connections/git/github.com", { method: "DELETE" });
export const disconnectBitbucket = (): Promise<Response> =>
  raw("api/connections/git/bitbucket.org", { method: "DELETE" });

// --- GitLab and Gitea / Forgejo (workspace/agent/internal/gitx/forge_conn.go) --------------

export type ForgeKind = "gitlab" | "gitea";

/** One entry of GET /connections `forges` (gitx.ForgeStatus). `host` is git's credential key,
 *  host[:port]; `ca_sha256` is present only when a certificate is pinned. */
export type ForgeConn = {
  host: string;
  kind: ForgeKind;
  base_url: string;
  connected: boolean;
  username?: string;
  email?: string;
  commitName?: string;
  commitEmail?: string;
  ca_sha256?: string;
};

/** One certificate of the chain a forge presented. */
export type ForgeCert = { subject: string; issuer: string; sha256: string; not_after: string; self_signed: boolean };

/** The probe's answer: whether the system roots trust the server and, when they do not, the
 *  certificate that can be pinned once the member has compared its fingerprint. */
export type ForgeCertProbe = {
  base_url: string;
  host: string;
  trusted: boolean;
  chain: ForgeCert[];
  anchor_pem?: string;
  anchor_sha256?: string;
};

/** A refused probe still carries the chain it saw (`cert_unpinnable`), so the card can show it. */
export type ForgeProbeFailure = { error: ApiError; probe?: ForgeCertProbe };

export type ForgePut = { kind: ForgeKind; base_url: string; token: string; ca_pem?: string };
export type ForgeConnectReply = { connected: boolean; host: string; kind: ForgeKind; base_url: string; username: string; forges?: ForgeConn[] };

export const probeForge = (kind: ForgeKind, baseURL: string): Promise<ForgeCertProbe | ForgeProbeFailure> =>
  apiJSON("api/connections/git-forge/probe", "POST", { kind, base_url: baseURL });
// {host} is the probe's `host`, not something the card derives: the Agent refuses a path host
// that is not the base URL's.
export const connectForge = (host: string, body: ForgePut): Promise<Reply<ForgeConnectReply>> =>
  apiJSON(`api/connections/git/${encodeURIComponent(host)}`, "PUT", body);
export const disconnectForge = (host: string): Promise<Response> =>
  raw(`api/connections/git/${encodeURIComponent(host)}`, { method: "DELETE" });

// --- Commit identity ----------------------------------------------------------------------

/** The answer of the global identity endpoints (workspace/agent/internal/gitx/git_identity.go). */
export type GitIdentity = { name: string; email: string };
/** The answer of the per-provider save: the identity now in effect for that host. */
export type GitProviderIdentity = GitIdentity & { host: string };

export const getGlobalGitIdentity = (): Promise<Reply<GitIdentity>> => api("api/git/identity");
export const putGlobalGitIdentity = (id: GitIdentity): Promise<Reply<GitIdentity>> =>
  apiJSON("api/git/identity", "PUT", id);
export const putGitProviderIdentity = (host: string, id: GitIdentity): Promise<Reply<GitProviderIdentity>> =>
  apiJSON(`api/connections/git/${encodeURIComponent(host)}/identity`, "PUT", id);

// --- Subversion (workspace/agent/internal/svnx) --------------------------------------------

/** One saved server in GET /connections `svn`: the URL prefix a credential is matched by, the
 *  account, and whether the certificate is trusted. Never the password. */
export type SvnServer = {
  urlPrefix: string;
  username?: string;
  /** "1" when set — the Agent folds these into GET /connections as plain strings. */
  trustCert?: string;
};

/** PUT body. `password` is the only secret; the optional `verifyUrl` is never sent from here. */
export type SvnPut = { urlPrefix: string; username: string; password: string; trustCert: boolean };
export type SvnPutReply = { urlPrefix: string; username: string; trustCert: boolean };

export const putSvnServer = (body: SvnPut): Promise<Reply<SvnPutReply>> =>
  apiJSON("api/connections/svn", "PUT", body);
export const deleteSvnServer = (prefix: string): Promise<Response> =>
  raw(`api/connections/svn?prefix=${encodeURIComponent(prefix)}`, { method: "DELETE" });

// --- Operations connections (workspace/agent/connections.go) -------------------------------

/** The slice of an SSM profile the AWS picker needs (GET /api/ssm/profiles). The SSO members
 *  are "" for a profile without them. */
export type SsmProfilePick = {
  id: string;
  label: string;
  region: string;
  startUrl: string;
  ssoRegion: string;
  accountId: string;
  roleName: string;
};

/** The request half CloudWatch and the AWS MCP card share: a manual entry names a profile only;
 *  a picked SSM profile also carries its non-secret SSO meta. */
export type AwsProfileBody = {
  profile: string;
  region: string;
  startUrl?: string;
  ssoRegion?: string;
  accountId?: string;
  roleName?: string;
};

export type PagerDutyPut = { apiKey: string; host: string };
export type GrafanaPut = { url: string; token: string };
export type AwsMcpPut = AwsProfileBody & { endpoint: string; write: boolean };
export type ZabbixPut = { url: string; user: string; password: string };

/** What every ops PUT answers: the new status (never the key or token). */
export type OpsConnReply = {
  connected: boolean;
  /** PagerDuty EU override. */
  host?: string;
  /** Grafana and Zabbix. */
  url?: string;
  /** Zabbix: the Zabbix user. */
  user?: string;
  /** CloudWatch / AWS MCP. */
  profile?: string;
  region?: string;
  sso?: boolean;
  /** AWS MCP only: the normalised endpoint region and the write opt-in, both always sent. */
  endpoint?: string;
  write?: boolean;
};

export const listSsmProfilePicks = (): Promise<Reply<SsmProfilePick[]>> => api("api/ssm/profiles");

export const putPagerDuty = (body: PagerDutyPut): Promise<Reply<OpsConnReply>> =>
  apiJSON("api/connections/pagerduty", "PUT", body);
export const putGrafana = (body: GrafanaPut): Promise<Reply<OpsConnReply>> =>
  apiJSON("api/connections/grafana", "PUT", body);
export const putCloudWatch = (body: AwsProfileBody): Promise<Reply<OpsConnReply>> =>
  apiJSON("api/connections/cloudwatch", "PUT", body);
export const putAwsMcp = (body: AwsMcpPut): Promise<Reply<OpsConnReply>> =>
  apiJSON("api/connections/aws", "PUT", body);
export const putZabbix = (body: ZabbixPut): Promise<Reply<OpsConnReply>> =>
  apiJSON("api/connections/zabbix", "PUT", body);

// One connection of a tool that can hold several (#5778). The card PUTs above edit the first
// one and the DELETEs remove them all; these address one by id. A body without a label is
// refused once the tool would hold two, and a relabel sends the label alone (the Agent keeps
// the rest, SSO meta included).
export type OpsTool = "grafana" | "cloudwatch" | "aws" | "zabbix";
/** A write's answer: the tool's status, with the id of the connection written. */
export type OpsEntryReply = OpsConnReply & { id?: string; connections?: (OpsConnMeta & Record<string, unknown>)[] };
export type OpsEntryBody = GrafanaPut | AwsProfileBody | AwsMcpPut | ZabbixPut;

// `tenant` pins the workspace (X-AF-Tenant) when a caller sends several requests that belong
// together; the fetch wrapper fills in the current one only when it is absent.
const tenantHeader = (tenant?: string) => (tenant ? { "X-AF-Tenant": tenant } : undefined);

export const addOpsEntry = (
  tool: OpsTool,
  body: OpsEntryBody & { label: string },
  tenant?: string,
): Promise<Reply<OpsEntryReply>> => apiJSON(`api/connections/${tool}/entries`, "POST", body, tenantHeader(tenant));
export const relabelOpsEntry = (tool: OpsTool, id: string, label: string, tenant?: string): Promise<Reply<OpsEntryReply>> =>
  apiJSON(`api/connections/${tool}/entries/${encodeURIComponent(id)}`, "PUT", { label }, tenantHeader(tenant));
export const deleteOpsEntry = (tool: OpsTool, id: string): Promise<Response> =>
  raw(`api/connections/${tool}/entries/${encodeURIComponent(id)}`, { method: "DELETE" });

export const deletePagerDuty = (): Promise<Response> => raw("api/connections/pagerduty", { method: "DELETE" });
export const deleteGrafana = (): Promise<Response> => raw("api/connections/grafana", { method: "DELETE" });
export const deleteCloudWatch = (): Promise<Response> => raw("api/connections/cloudwatch", { method: "DELETE" });
export const deleteAwsMcp = (): Promise<Response> => raw("api/connections/aws", { method: "DELETE" });
export const deleteZabbix = (): Promise<Response> => raw("api/connections/zabbix", { method: "DELETE" });

// --- Jira (workspace/agent/connections.go; CP-native OAuth start) ---------------------------

/** One Atlassian site an OAuth grant covers. */
export type JiraSite = { cloudId: string; url: string; name?: string };

/** The `jira` entry of GET /connections the tracker card reads. Never the token. */
export type JiraConn = ProviderConn & {
  account?: string;
  email?: string;
  site?: string;
  cloudId?: string;
  sites?: JiraSite[];
  authKind?: "oauth" | "token" | string;
  /** "missing" / "outdated" are verdicts; anything else (or absent) carries none. */
  softwareScopes?: string;
  confluenceScopes?: string;
};

export type JiraOAuthStart = { authorize_url: string };
export type JiraTokenPut = { site: string; email: string; token: string };

export const startJiraOAuth = (): Promise<Reply<JiraOAuthStart> | null> =>
  apiJSON("api/connections/jira/oauth/start", "POST");
export const putJiraToken = (body: JiraTokenPut): Promise<Reply<OpsConnReply> | null> =>
  apiJSON("api/connections/jira", "PUT", body);
export const putJiraSite = (cloudId: string): Promise<Reply<OpsConnReply> | null> =>
  apiJSON("api/connections/jira/site", "PUT", { cloudId });
export const deleteJira = (): Promise<Response> => raw("api/connections/jira", { method: "DELETE" });

// --- Personal access tokens and connected apps (control-plane/pat.go, oauth_mcp_server.go) ---

/** A Personal Access Token row from GET /api/pat. */
export type PatToken = {
  id: string;
  name?: string;
  scope?: string;
  /** The endpoint the token is bound to; absent on a Control Plane that predates it. */
  endpoint?: string;
  expires_at?: string;
  last_used_at?: string;
  revoked?: boolean;
};
export type PatList = { tokens?: PatToken[]; ceiling?: string; max_ttl_days?: number };
/** The once-shown answer of an issue: `token` is the secret. */
export type PatIssued = Partial<PatToken> & { token: string };
export type PatCreate = { name: string; scope: string; ttl_days: number; endpoint: string };

export const listPats = (): Promise<Reply<PatList> | null> => api("api/pat");
export const createPat = (body: PatCreate): Promise<Reply<PatIssued> | null> => apiJSON("api/pat", "POST", body);
export const deletePat = (id: string): Promise<Response> =>
  raw(`api/pat/${encodeURIComponent(id)}`, { method: "DELETE" });

/** An OAuth client's grant to the MCP endpoint, from GET /api/mcp-oauth/grants. */
export type McpOAuthGrant = {
  id: string;
  client_name: string;
  redirect_host: string;
  tenant: string;
  scope: string;
  endpoint?: string;
  created_at: number;
  last_used_at: number;
};
export type McpOAuthGrants = { enabled: boolean; grants: McpOAuthGrant[] };

/** The answer, or null when it is not a whole one: then it does not say that no app is connected. */
export const wholeGrants = (d: McpOAuthGrants | null): McpOAuthGrants | null =>
  typeof d?.enabled === "boolean" && Array.isArray(d.grants) ? d : null;
export const listMcpOAuthGrants = (): Promise<Reply<McpOAuthGrants> | null> => api("api/mcp-oauth/grants");
export const revokeMcpOAuthGrant = (id: string): Promise<Response> =>
  raw(`api/mcp-oauth/grants/${encodeURIComponent(id)}`, { method: "DELETE" });

/** One of the member's Workspace SSH devices, from GET /api/ssh/devices (DeviceWire in
 *  control-plane/internal/sshsrv/helper.go). Times are Unix seconds, 0 for "never"; no key material. */
export type SshDevice = {
  id: string;
  name: string;
  os: string;
  helper_version: string;
  fingerprint: string;
  created_at: number;
  last_used_at: number;
  last_addr: string;
  idle_expires_at: number;
  abs_expires_at: number;
  revoked: boolean;
};
export type SshDevices = { devices: SshDevice[] };

export const listSshDevices = (): Promise<Reply<SshDevices> | null> => api("api/ssh/devices");
export const revokeSshDevice = (id: string): Promise<Response> =>
  raw(`api/ssh/devices/${encodeURIComponent(id)}`, { method: "DELETE" });

/** The member's Workspace as SSH sees it, from /api/ssh/workspace (WorkspaceWire in
 *  control-plane/internal/sshsrv/helper.go); every action below answers with the same shape. Times are Unix
 *  seconds, 0 for "not yet". */
export type SshWorkspace = {
  open: boolean;
  hold: { active: boolean; until: number; renewable: boolean; max_seconds: number };
  host_key: {
    state: "none" | "trusted" | "held";
    fingerprint: string;
    pending_fingerprint: string;
    changed_at: number;
    checked: boolean;
  };
};
type SshWorkspaceReply = Promise<Reply<SshWorkspace> | null>;
export const getSshWorkspace = (): SshWorkspaceReply => api("api/ssh/workspace");
export const renewSshHold = (): SshWorkspaceReply => api("api/ssh/workspace/hold", { method: "POST" });
export const releaseSshHold = (): SshWorkspaceReply => api("api/ssh/workspace/hold", { method: "DELETE" });
/** Approves the held key with exactly this fingerprint: the one the member was shown. */
export const approveSshHostKey = (fingerprint: string): SshWorkspaceReply =>
  apiJSON("api/ssh/workspace/host-key", "POST", { fingerprint });

/** From GET /api/ssh/helper (HelperInstallWire in control-plane/internal/sshsrv/helper.go): the https URL of
 *  the helper's release channel, which the install command is written with. */
export type SshHelperInstall = { channel_url: string };
export const getSshHelperInstall = (): Promise<Reply<SshHelperInstall> | null> => api("api/ssh/helper");

/** Mirrors mcpsrv.CallRecord (control-plane/internal/mcpsrv/mcp_calls.go). */
export type McpCallItem = {
  method: string;
  name?: string;
  era: string;
  meta_version?: string;
  client_name?: string;
  client_version?: string;
  status: number;
  notification?: boolean;
  error_code?: number;
  error_message?: string;
  tools?: number;
  tool_error?: boolean;
};
export type McpCall = {
  at: string;
  http_method: string;
  status: number;
  latency_ms: number;
  header_version?: string;
  mcp_method_header: boolean;
  mcp_name_header: boolean;
  accept?: string;
  content_type?: string;
  user_agent?: string;
  items: McpCallItem[];
  items_omitted?: number;
};
/** `url` is `api/pat/<id>/calls` or `api/mcp-oauth/grants/<id>/calls`, built by RecentCalls' callers. */
export const getMcpCalls = (url: string): Promise<Reply<{ calls?: McpCall[] }> | null> => api(url);
