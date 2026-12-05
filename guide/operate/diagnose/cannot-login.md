---
audience: "a deployment administrator told that someone cannot sign in (works on the host and edits `.env`)"
source_of_truth: "the Control Plane's sign-in handling and the sign-in page's wording (where this page and the code disagree, the page is wrong)"
---

# Troubleshoot sign-in

English | [日本語](cannot-login.ja.md)

Diagnose rejected sign-ins, missing sign-in buttons, and redirects back to the sign-in page after configuring an IdP. For initial setup, see [Set up how people sign in](../signin/overview.md).

The Control Plane logs providers excluded at startup and the reason for sign-in failures. Allowlist and roster changes apply on the next request. The commands below use Docker Compose. For other targets, use the target’s runbook to access the Control Plane log.

## Symptoms

| Symptom | Where to look |
|---|---|
| Everybody is refused | [An empty allowlist](#sign-in-rejected-for-all-users), or for GitHub, [the organisation's approval](#github-sign-in-rejected-for-all-users) |
| A button is missing | `docker compose logs cp \| grep -i "login provider"` |
| The IdP shows an error | [redirect URI mismatch](#idp-reports-a-redirect-uri-mismatch) |
| The Control Plane does not start | [The Entra issuer](#control-plane-exits-with-an-entra-issuer-error) |
| Only certain people or certain tenants | [The tenant's sign-in methods](#it-says-this-tenant-needs-a-different-sign-in) |
| Sent straight back after signing in | [HTTPS](#sign-in-loop-when-the-cookie-is-not-stored) |

## Sign-in rejected for all users

With the allowlists (`AF_OAUTH_ALLOWED_EMAILS`, `_DOMAINS`, `_EMAILS_FILE`) **all empty and nobody invited to a tenant yet**, everybody is refused. This prevents sign-in when no access rules are configured.

- Set at least one allowlist, or add the person as a member.
- `_EMAILS_FILE` is read at each sign-in. Additions to the file and invitations take effect without a restart.

The sign-in page says "This account isn't allowed access. Ask an administrator to add your email address."

## IdP reports a redirect URI mismatch

The redirect URI registered at the IdP (Google Cloud Console, the Entra app registration and so on) does not match `<PUBLIC_BASE_URL>/oauth2/callback` exactly.

- When you change `PUBLIC_BASE_URL`, fix it at every IdP
- It is one URI however many IdPs you enable ([Register the redirect URI](../signin/overview.md#register-the-redirect-uri)).

## Configured sign-in button is missing

An IdP with incomplete settings is left out at startup, so that one IdP's mistake does not lock everybody out.

```sh
docker compose logs cp | grep -i "login provider"
```

The log identifies missing settings. A common cause is an unset `AF_OIDC_<ID>_TRUST`, which has no default.

When a method a tenant registered has no button, it is still "Waiting for approval", or approved with incomplete settings. **Admin → Sign-in method register**
shows which, and the log's `tenant login provider` lines say what is wrong ([Approve a tenant's own sign-in](../signin/tenant-idp.md#read-the-state)).
Approved tenant-specific methods appear on that tenant’s `/login/<slug>` page only.

## Control Plane exits with an Entra issuer error

The Entra ID issuer is `/common/`, `/organizations/` or `/consumers/`, and `AF_OIDC_<ID>_ALLOWED_TIDS` is empty.
As it stands, anybody with a Microsoft account could try to sign in, and personal accounts can change their own email address.

Pin the issuer to your directory (`https://login.microsoftonline.com/<tenant-guid>/v2.0`) or list the directories you accept
([Sign in with Microsoft Entra ID](../signin/entra.md)).

## GitHub sign-in rejected for all users

- **The organisation has not approved the OAuth App**: an organisation that restricts third-party OAuth Apps hides membership until it approves. `docker compose logs cp | grep "returned 403"` shows it.
- **The address is outside the domains**: GitHub returns the account’s verified primary email address. A personal address can fall outside `AF_GITHUB_ALLOWED_DOMAINS`. Have users verify their work address and set it as primary, or use another sign-in method.

More in [Sign in with GitHub](../signin/github.md#when-it-goes-wrong).

## GitHub sign-in required again after restart

Restarting clears the in-memory organization membership result and the token used to refresh it. Agent Fleet prompts users to sign in again. If their GitHub session is still active, reauthentication usually completes without further interaction.

## It says "This tenant needs a different sign-in"

In the tenant’s **Sign-in methods**, **Accept** is disabled for the IdP the user signed in with.

- A session is tied to one IdP, so moving to a tenant that wants another method means signing in again. The Console offers "**Sign in again**".
- `https://<PUBLIC_DOMAIN>/login/<slug>` lists only the methods that tenant accepts.
- If the rule itself is wrong, fix it in the tenant's list of sign-in methods.

## It says "This email address is already used by another sign-in method on this deployment"

A method a tenant registered claimed an address that has signed in before. This stops that method from taking over an existing account.

- Have them sign in the way they normally do.
- With **the same GitHub account**, they are the same person through either the deployment-wide GitHub or a tenant's GitHub. This appears when they pressed a different IdP's button.
- If they have both accounts, have them sign in the usual way and add that method under **Settings → Personal → Account**, "**Add a sign-in method**". Only a method that claims the same email address can be added, and it must meet that method's own organisation and domain conditions.
- If people without the other account are stuck, keep their method on "**Accept**". To hide its button, turn off only **Show button**.

## It says "This account can't sign in right now because it is still on another tenant's roster"

This message appears when a user tries to sign in through a tenant-registered method while holding an active membership in another tenant. A user bound to a tenant-specific sign-in method can belong to that tenant only.

1. The administrator of the tenant that holds the user’s active membership selects **Remove member** in that tenant’s roster. Removed memberships do not count.
2. The user signs in again.

If the other tenant does not respond, a deployment administrator removes that membership. `af-cp identity-email-check` tells you which tenant holds them
([Diagnose deployment problems](checklist.md#check-email-identity-mappings)).
Inviting somebody who signs in through another tenant's method is refused with `identity_bound_to_other_tenant`.

## Removed member still has access

Disabling the account at the IdP **does not end a session they already have**. The signed cookie lasts up to `AF_SESSION_TTL` (7 days by default), and there is no way to revoke one person's.

- Remove them from the roster (**Admin → Tenants → the tenant → Members → Remove member**) or from the allowlist. Either takes effect from the next request.
- To end everybody's sessions at once, rotate `AF_COOKIE_SECRET` ([Revoke access and hand over super_admin](../secure/offboarding.md#end-everybodys-sessions-now))

## Sign-in loop when the cookie is not stored

`AUTH=oauth` uses a Secure cookie, so **HTTPS is required**. Over plain HTTP the cookie is not kept.

- Check that `PUBLIC_BASE_URL` starts with `https://`.
- Verify that the TLS certificate has been issued ([TLS certificate troubleshooting](checklist.md#the-tls-certificate-is-not-issued)).

## Related

- [Set up how people sign in](../signin/overview.md)
- [Approve a tenant's own sign-in](../signin/tenant-idp.md)
- [Diagnose deployment problems](checklist.md)
- [Choose how people sign in](../../admin/access/signin-methods.md) (what a tenant administrator does).
