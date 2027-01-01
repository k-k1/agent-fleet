---
audience: "anyone running claude or opencode on Amazon Bedrock with one of their AWS profiles"
source_of_truth: "the AWS profiles/SSM tab of the Console's Settings, the claude launch dialog, and the route gateway in the workspace"
---

# Amazon Bedrock route

English | [日本語](bedrock-route.ja.md)

Use an AWS profile in **Settings** → **AWS profiles/SSM** to run claude or opencode on Amazon Bedrock. The workspace gateway signs model calls with the profile's temporary AWS credentials and keeps the credentials out of the session.

## Profile configuration

In the profile form, enable **Model route** after verifying that the role allows only `bedrock:InvokeModel*`. Agent Fleet cannot inspect or verify the role's permissions. The gateway rejects unmarked profiles and returns the reason.

The gateway forwards only `invoke`, `invoke-with-response-stream`, `converse`, and `converse-stream`. Listing models and other AWS operations are unavailable through the gateway.

## Prerequisites for the first Bedrock call

The following setup was observed in testing with one account. Check the current AWS Bedrock model access documentation for the account. If the model is already enabled, these steps may be unnecessary.

1. Submit the Anthropic use case form in the Bedrock console.
2. If the account has never invoked the model, make the first call as a principal with `aws-marketplace:Subscribe` and `aws-marketplace:ViewSubscriptions`. A role with only `bedrock:InvokeModel*` receives AccessDenied on the first call. After the initial call, use the restricted route role.

## Session setup

In the claude launch dialog, select **Amazon Bedrock** under **Model route**. The option is available when at least one profile has **Model route** enabled. See [Claude model routes](agents.md#claude-model-routes).

For opencode, select the same route in **Terminal (CLI)** or **Managed** execution, then select an `amazon-bedrock/…` model. See [opencode Amazon Bedrock route](agents.md#opencode-amazon-bedrock-route).

### Claude model IDs

Enter the ID in the required **Bedrock model ID** field next to the region. The regular model picker is hidden while this route is selected. Use an ID listed in the Bedrock console for the route's region and available to the account.

- Direct model ID, for example `anthropic.claude-sonnet-4-5-20250929-v1:0`
- System inference profile ID, for example `us.anthropic.claude-opus-4-6-v1`, with a prefix of `us.`, `eu.`, `apac.`, `jp.`, `au.`, `us-gov.`, or `global.`

The session uses this ID for every call, including subagent calls and Claude Code's background calls. The gateway rejects calls to a different model with `route_model_not_selected` before sending them to AWS. The session has no fallback model.

Launch rejects tier aliases such as Opus, Sonnet, and Haiku, as well as `claude-…` IDs and ARNs. With those inputs, Claude Code can choose its own Bedrock IDs and retry older models when an ID is unavailable. Each attempt makes a gateway call and adds a usage row.

Agent Fleet cannot verify model availability because the role may only be able to invoke models. If the region or account cannot use the ID, the first turn fails with the Bedrock response, such as AccessDenied or `model_not_found`. Start a new session with an available ID.

The launch dialog remembers the last ID per profile in the current browser. In the REST API and af MCP tools, pass the Bedrock ID as `model` with the route.

## Gateway authorization and configuration updates

A route token belongs to one session, the current profile configuration, and the selected route. The gateway checks the calling process on a workspace-local socket and accepts only processes belonging to the issuing session.

The token is revoked when the session stops, is deleted, is archived, or is recreated, when the route selection changes, or when the profile is edited, unmarked, or deleted. A token that has not been revoked expires 10 minutes after the session stops running.

| Condition | Behavior |
|---|---|
| Session creation, session start, or a call that needs new AWS credentials | The gateway reloads Settings first. A successful read applies saved changes immediately. |
| Running session with cached AWS credentials | Calls can continue for up to 30 seconds after a change. |
| Control Plane unreachable or Settings read exceeds 15 seconds | The gateway uses the last successful profile list for calls, session creation and start, and new credential requests. This fallback lasts up to 15 minutes after the last successful read. After that, the gateway rejects all calls. |
| **Confirm before use** enabled | Agent Fleet requests approval at session start and checks it for every model call. Until approved, each call fails immediately with the reason. |

## Waiting for Bedrock on a profile route

On a route that uses your AWS profile, the gateway waits up to 10 minutes for Bedrock's response headers. The session can show working with no output during the wait. If no headers arrive in time, the gateway ends the call with HTTP 503 (`route_upstream_unavailable`).

The limit applies only to the wait for response headers. A streamed answer that has started can run longer. `invoke` and `converse` send their headers with the finished answer, so for these two operations the limit includes the time Bedrock takes to generate it.

The limit is 10 minutes because a shorter one could cut off and fail a slow but valid call.

A claude session on this route starts with Claude Code's wait limits raised to 20 minutes (`API_TIMEOUT_MS`, `CLAUDE_STREAM_IDLE_TIMEOUT_MS`, `CLAUDE_STREAM_FIRST_BYTE_TIMEOUT_MS` and `CLAUDE_BYTE_STREAM_IDLE_TIMEOUT_MS`), so the gateway's 10-minute wait ends a silent call first. These values take priority over the same variables in your user, project and local settings files. An organization's managed settings still override them. The limits also cover a streamed answer that stops partway, which the gateway does not end, so Claude Code takes longer to give up on it. Interrupt the turn to stop waiting.

opencode's own wait limits are not changed, and they have not been measured.

## Budgets and reservations

For a deployment-provided Bedrock route, the deployment administrator grants access to a tenant with a monthly pool. The tenant administrator sets monthly member budgets. The Control Plane API and messages call the tenant pool the ceiling (`ceiling_micro`). See [Configure Amazon Bedrock budgets](../admin/access/model-access.md#configure-amazon-bedrock-budgets).

### Reservation calculation

Before forwarding a call, the gateway reserves the cost of the full model context window at the highest input rate plus the requested output limit at the highest output rate. Both the member budget and the tenant pool must cover the full reservation. When the call finishes, the gateway settles the reservation at the actual cost.

Claude Code requests tens of thousands of output tokens, so its reservation is substantially larger than for a short call.

The **floor** is the lowest reservation across the listed models with one output token. A budget below the floor admits zero calls. `GET /api/admin/tenants/{slug}/provided-routes/deployment` reports each model's reservations and the floor in `reservations` and `floor_micro`.

The claude launch dialog shows what is left of the budget. A model whose lowest reservation (with one output token) is above it cannot be selected. When this month's spend has used up the budget, the route stays listed with its reset time but cannot be selected. A harness that had no other usable route is not offered for launch: the ▼ quick menu lists it, inactive, with the reset time, and **Launch** still opens the dialog, which says why. The editor of a schedule whose run uses the agent it names (not an assistant or wake schedule, nor one that names no route and only sends to a pinned session) says the same, and the harness's page in **⚙ Settings → Agents** shows the reason under "Model providers it can use". This holds also when the organization's route policy allows the harness no other route.

The image studio's agent dialog, the message queue's agent pickers and the dialog that moves a session to another agent name no route (a queue run carries one only if the queue's settings or the memo already hold it). The move dialog never offers a harness that has only a provided route, whatever is left of the budget. While the organization restricts routes, the other two offer such a harness only when the provided route is saved as its default in **⚙ Settings → Agents** (or, for a queue, already held by it), and say that the budget is used up only then. Without a restriction they offer as before, and a used-up budget is named only where the queue's settings or the memo already hold the provided route, the one case where the reset lets its runs go through. A run on the provided route also needs a Bedrock model id: the queue's **Model** field and the image studio's agent dialog take one. A model that can be selected may still have a call refused, because the reservation grows with the requested output limit.

### Budget validation

| Condition | Result |
|---|---|
| Saving a positive member or default budget below the floor, or a positive pool below the floor with the grant enabled | The save returns HTTP 400 because no call would fit. Set an amount at or above the floor to allow usage. |
| Saving zero | A budget of zero disables use. A zero pool is rejected when the grant is enabled because the grant requires a positive tenant pool. This validation is separate from the floor check. With the grant disabled, the pool is unused, accepts zero, and is exempt from the floor check. |
| Saving an amount at or above the floor but below a model's full-output reservation | The save succeeds with a warning. Calls fit only with a small enough requested output limit. |
| The reservation exceeds the remaining monthly budget or pool | The gateway returns HTTP 503 (`route_budget_exhausted`) and records no usage. If current usage is zero, the error says the budget is below the reservation for one call. Ask the tenant administrator to increase the budget. |

## Troubleshooting

The gateway includes `x-should-retry: false` in its refusals. Claude Code displays HTTP 401, 412, and 503 refusals once without retrying. For HTTP 401 only, it prefixes the message with "AWS authentication failed · refresh your AWS credentials …".

| HTTP status | Cause |
|---|---|
| 401 | Route token or AWS sign-in issue |
| 412 | Access denied by the route configuration, such as an unmarked profile, a disabled grant, or a disallowed model |
| 503 | A condition that may clear later |

Requests the gateway cannot forward retain their own status. Claude Code may retry them. HTTP 400 is sent eight times.

| HTTP status | Code |
|---|---|
| 400 | `route_bad_model` |
| 404 | `route_operation_not_allowed`, `route_model_not_selected` |
| 413 | `route_request_too_large` |

| Code | Cause | Resolution |
|---|---|---|
| `route_token_invalid` (401) | The route token is missing, unknown, expired, or revoked. Stopping the session or changing the profile or route selection can revoke it. | Start the session again. |
| `route_caller_forbidden` (401) | The token was presented by a process outside the session it was issued to. The token is not revoked. | Call the model from the session's own terminal, not from another session. |
| `route_connection_forbidden` (412) | The profile was unmarked as a model route or deleted since the session started (at session creation the same refusal is 403). The token is revoked. | Mark the profile again, or start a new session on another profile. |
| `route_session_ended`, `route_selection_changed` (401), `route_connection_changed` (401, or 412 when the profile is found edited at a call) | The session ended, no longer selects this route, or its profile was edited. The token is revoked. | Start a new session. |
| `route_login_required`, `route_confirmation_required` (401) | The profile needs an SSO sign-in or your "Confirm before use" approval. | Sign in or allow it; the next call goes through. |
| `route_connection_unavailable` (503) | The Agent cannot read the AWS profiles in Settings right now. | Try again in a moment. |
| `route_upstream_unavailable`, `route_credentials_unavailable` (503) | Bedrock or the credentials could not be reached right now. On a profile route, this includes [10 minutes without response headers](#waiting-for-bedrock-on-a-profile-route). | Try again in a moment. |
| `route_model_mismatch` (400, at launch) | A claude session on this route was started with a model that is not a Bedrock model ID: empty, a tier alias such as `opus`, a `claude-…` ID or an ARN (from the launch dialog, the REST API, the af MCP tools or a schedule). Nothing was started. | Send a Bedrock model ID such as `us.anthropic.…` as the model. |
| `route_model_not_selected` (404) | The call named a model other than the Bedrock model ID the session was started with. Nothing was sent to AWS; the token stays valid. | Start a new session with the other ID. |

The gateway forwards Bedrock responses such as AccessDenied or `model_not_found` unchanged. These codes originate in Bedrock.
