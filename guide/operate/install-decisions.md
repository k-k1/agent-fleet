---
audience: "someone standing a deployment up for the first time, and the deployment administrator who decides how tenants are split and how people sign in to them"
source_of_truth: "`deploy/compose/.env.example` and the Console's Admin screen (authoritative if the guide differs)"
---

# Choose the tenant and provisioning model

English | [日本語](install-decisions.ja.md)

Choose TLS, member provisioning, tenant separation, and the sign-in methods each tenant accepts. These settings can be changed after installation.

The examples use the Docker Compose `.env` variable names. See [Deployment decisions](../ref/deploy-decisions.md#settings-by-deployment-target) for the settings on other targets. On each request, Agent Fleet checks whether the current tenant accepts the sign-in method. A tenant-registered IdP becomes available after approval.

## TLS certificate options

These options apply to Docker Compose. ECS and GKE manage certificates separately. Bundled Caddy can obtain a Let’s Encrypt certificate for the public domain. This requires public DNS and external access to ports 80 and 443.

| Condition | Configuration |
|---|---|
| Public DNS | Keep `COMPOSE_PROFILES=caddy` and use the default Caddyfile with Let’s Encrypt. |
| Internal or closed network without public DNS | Set `COMPOSE_PROFILES=caddy` and enable `tls internal` in the Caddyfile. |
| Existing TLS-terminating proxy | Set `COMPOSE_PROFILES=` in `.env` and route the proxy to the Control Plane. |

- With `tls internal`, browsers show a certificate warning. Plan how to distribute trust for the internal CA.
- Keep any other profiles you use in the comma-separated list. For example, use `COMPOSE_PROFILES=caddy,egress` when bundled Caddy handles TLS and the workspace egress proxy is enabled.
- See `deploy/compose/Caddyfile` and the [Docker Compose prerequisites](compose/install.md#prerequisites).

## Provisioning modes

Set `AF_PROVISION` to control admission for users who are absent from tenant rosters.

| | `invite` (the default in a new `.env`) | `auto` |
|---|---|---|
| User absent from tenant rosters | Refused until an administrator adds them in **Admin** | Admitted as a member of the default tenant, if they pass the allowlist |
| Admission rules | The roster controls admission. Invited users can sign in even when absent from `AF_OAUTH_ALLOWED_*`. | `AF_OAUTH_ALLOWED_*` controls automatic admission. The allowlist is the access restriction that prevents uninvited users from reaching a workspace. |
| Suited to | Deciding who gets in one person at a time | A small team, allowed by domain |

- **You can start with `invite` from the first boot.** A `SUPER_ADMIN_EMAILS` account reaches **Admin** without being a member of any tenant.
- Somebody not invited yet sees a "You haven't been invited yet" page showing the address they signed in with. Have them pass that address on, and you can add it to the roster as it is.
- Only `.env.example` (and the ECS `AfProvision` parameter) default to `invite`. The Control Plane's own default is `auto`, so an existing `.env` that never set `AF_PROVISION` behaves as before. The `cp.env` shipped for GKE has no `AF_PROVISION` either: add it there.
- Switching a running deployment to `invite` does not affect current members. Anyone who belongs somewhere has that roster read first. Only automatic admission of new people stops.

## Tenant isolation

| | One (the default) | Several |
|---|---|---|
| What it means | Everyone joins the built-in `default` tenant | Each tenant gets fully isolated workspaces |
| When | Typical default | Separation between departments or similar groups |

Start with one tenant unless you need separate workspaces. You can add tenants later.

## Sign-in methods per tenant

In **Admin**, open the tenant and configure **Sign-in methods** and **Sign-in rules**.

| Setting | Screen | Behavior | Scope |
|---|---|---|---|
| **Accept** | Sign-in methods | This method may be used to enter this tenant | Checked on every request, not only by hiding the button |
| **Show button** | Sign-in methods | Removes **only the button** from this tenant's sign-in page, leaving the method accepted | Display only. Somebody who signs in with a hidden method still gets in. |
| **Auto-join domains** | Sign-in rules | An address in this domain joins this tenant on first sign-in | One tenant per domain |
| **Invite domains** | Sign-in rules | Bounds who may be added as a member | Only when adding a member. Not checked on every request. |

- "Sign-in methods" lists the methods the deployment enables in `.env` ("Deployment-wide") together with the ones the tenant registered itself. Configure the two toggles for each method.
- **Only a deployment administrator can flip the toggles.** A tenant administrator sees the same list read-only ([Choose how people sign in](../admin/access/signin-methods.md)).
- Neither "Accept" nor "Show button" can be cleared on the last row. Clearing them all would mean "no restriction", or a page with no buttons.

### The tenant's own sign-in page

Each tenant has its own sign-in page at `https://<PUBLIC_DOMAIN>/login/<slug>`, listing only the methods the tenant accepts and shows a button for.

- Give new members this URL directly. The Control Plane does not send invitation emails.
- `/login` displays the default tenant’s (`default`) page. A method is hidden on `/login` if **Show button** is disabled for it on the default tenant.

> [!NOTE]
> **Accept** is enforced when the tenant is resolved on each request. The shared `/login` page remains the only sign-in entry point for users with no tenant, including new deployment administrators and users awaiting invitations.
> Enforcing **Accept** on `/login` could remove all buttons when the default tenant restricts accepted methods. Recovering from that lockout would require editing the database.

> [!NOTE]
> **Invite domains** restricts which users can be added to the roster. Existing members, such as contractors using another domain, retain their access. Remove a member from the roster to revoke their access.

## Configure a tenant-specific IdP

A tenant can register a separate Entra ID, Okta, or Keycloak tenant with its own issuer, client ID, and secret. It can also register a GitHub organization. These options support subsidiaries, companies undergoing a merger, contractors, and departments that manage their own directories.

| Role | Screen | Action |
|---|---|---|
| The tenant administrator | **Tenant settings** → "Sign-in methods" → **Add a sign-in method** | Registers an IdP or GitHub organization. The provider starts in **Waiting for approval**. |
| The deployment administrator | **Admin** → "Sign-in method register" | Reviews the configuration and selects **Approve and activate**. |

- No `.env` edit and no Control Plane restart is needed.
- A deployment administrator can also open the same fields from **Admin** → the tenant → "Sign-in methods".
- The fields, what to check before approving, and how a GitHub organization differs are in [Approve a tenant's own sign-in](signin/tenant-idp.md). The tenant administrator's side is [Choose how people sign in](../admin/access/signin-methods.md).

### IdP approval and trust

- Before approval, Agent Fleet hides the button on the tenant’s sign-in page and issues no session, even for a manually constructed sign-in URL.
- An IdP can assert user identities. Agent Fleet identifies users by email address across the deployment, including accounts with deployment administrator access.
- An administrator who could activate their own IdP could issue a token claiming another user’s email address.
- Approval happens once per tenant. Day-to-day work stays inside the tenant.

### Review registered providers

Review all entries in the **Sign-in method register** periodically, including approved methods.

- **Approve and activate** and **Suspend** are on each row. Approved methods stay on it, with who approved them and when.
- The IdP stays under the other company's control, so settings such as self-sign-up can change after you approved it. Review the issuer and the accepted domains regularly.
- Tenant administrators can suspend a method at any time without deployment administrator approval.

## Membership in multiple tenants

Narrowing what a tenant accepts can stop somebody who belongs to several tenants from switching.

Example: Yamada belongs to both head office and a subsidiary, and normally signs in with head office's Google. If the subsidiary accepts only its own GitHub:

1. When Yamada switches to the subsidiary, "This tenant needs a different sign-in method. Please sign in again." appears.
2. Pressing that GitHub button is refused with "This email address is already used by another sign-in method on this deployment." The same address at Google and at GitHub is two different sign-ins.
3. If Yamada is not in the subsidiary's GitHub organization, there is no way through at all.

Use one of the following options.

| Option | Action | Constraints |
|---|---|---|
| (a) GitHub only | Invite Yamada into the subsidiary's GitHub organization | |
| (b) Accept head office's method too | Leave head office's method on "Accept". | It does not widen who can get in; the roster decides that. If **Auto-join domains** is set, though, check it, because that field creates roster entries. |
| (c) Link sign-in methods | Yamada signs in with the usual Google and presses **Settings → Personal → Account → "Add a sign-in method"**. From then on either button leads to the same account. | Only for somebody who already has an account in the subsidiary's GitHub organization. Only a method asserting the same email address can be linked, and they must be a member of that organization. Linking is not a way around the entry rules. |

- If, with (b), you do not want an unused Google button on the subsidiary's sign-in page, clear "Show button" on the Google row alone. Yamada keeps signing in at `/login` and switches tenants.
- The same GitHub account is one person whichever button it comes through: the deployment-wide GitHub button or the tenant's own.

## Related

- [Install Agent Fleet](install.md)
- [Set up how people sign in](signin/overview.md)
- [Choose how people sign in](../admin/access/signin-methods.md): the tenant administrator's screen.
- [Add a member](../admin/members/add.md)
