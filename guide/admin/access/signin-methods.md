---
audience: "a tenant administrator who wants people to sign in to the tenant through the company's IdP or a GitHub organization"
source_of_truth: "the Console's tenant settings, Sign-in › Sign-in methods and Sign-in › Sign-in rules"
---

# Configure sign-in methods

English | [日本語](signin-methods.ja.md)

Register an organization IdP, such as Entra ID, Okta, or Keycloak, or a GitHub organization for tenant sign-in. Approved methods appear on the tenant-specific sign-in page.

## Permissions

| Screen | Tenant administrator permissions |
|---|---|
| "**Sign-in → Sign-in methods**" | Registration, editing, suspension, and deletion. Deployment administrator approval required for registration. |
| "**Sign-in → Sign-in rules**" | Read-only access. Deployment administrator access required for changes. |

## Register a sign-in method

1. Open "**Tenant settings → Sign-in → Sign-in methods**".
2. Press "**Add a sign-in method**".
3. Under "**Kind of sign-in**", choose "Our own IdP (Entra ID / Okta / Keycloak …)" or "A GitHub organization", and fill in the fields.
4. Press "**Save**". The method shows "Waiting for approval".
5. Ask a deployment administrator to approve it.

![The "Sign-in methods this tenant can use" panel: a deployment-wide method and a method registered for this tenant, each with its "Accept" and "Show button" marks and its state, and "Add a sign-in method" below](../../assets/admin-signin-methods-en-light.webp)

Until it is approved, no button appears on the sign-in page and nobody can sign in with it.

- Entries at the top labeled "Deployment-wide" (such as Google) are sign-in methods set up for the whole deployment. A tenant administrator cannot edit them.
- "**Add a sign-in method**" supports an organization IdP or a GitHub organization.
- To change whether this tenant accepts a deployment-wide method or shows its button, ask the deployment administrator.

### Fields for your own IdP

| Field | Value |
|---|---|
| Name | Use a tenant-local identifier with lowercase letters, digits, `-`, and `_`, such as `entra`. |
| Issuer URL | The IdP's issuer URL. For Entra ID, use the URL that contains the Entra tenant GUID. |
| client_id and client_secret | Enter the credentials of the app registered at the IdP. The secret is encrypted on save and hidden. |
| Expiry date of the client secret | Enter the date Entra ID shows for the secret. Leave it empty if the secret does not expire. See [Renew the client secret](#renew-the-client-secret). |
| How the email is trusted | For Entra ID, select "The issuer is pinned to our own tenant" because Entra ID does not return `email_verified`. |
| Email domains to admit | Enter at least one domain. This method uses only its own domain list and rejects all users if it is empty. |
| Allowed tenant ids | Enter Entra ID `tid` values separated by commas. This field is required when the issuer is `common` or `organizations`. |
| How the same account is recognised | The default is `sub`. Select `oid` to map the same user to one account across app registrations in the same Entra tenant. |
| Button label (Japanese) and (English) | Enter the sign-in button label in each language. |

- In the IdP's app, register `https://<the Console's domain>/oauth2/callback` as the redirect URI (callback URL). This screen does not show it, but it is the same URL as for a GitHub organization.

Two tenants cannot hold the same domain.

### Fields for a GitHub organization

| Field | Value |
|---|---|
| Allowed GitHub organizations | Enter a comma-separated list. Only active members of a listed organization can sign in. |
| client_id and client_secret | Enter the credentials of the GitHub OAuth App for this tenant. The Console shows the callback URL. |
| Email domains to admit | Enter at least one domain. GitHub returns one verified email address for the user. |

- Use the domain list to exclude users whose primary email address is outside the company domain. If admitted, such a user receives a new workspace instead of accessing their existing one.
- If the organization restricts third-party OAuth Apps, sign-in is blocked until an organization owner approves the app.

## Renew the client secret

An Entra ID client secret expires after 24 months at most. Once it has expired, nobody can sign in with the method, administrators included.

1. In the IdP, create a new client secret for the same app. For Entra ID, copy its value and the date it expires.
2. Open "**Tenant settings → Sign-in → Sign-in methods**" and press "**Edit**" on the method.
3. Enter the value as the client secret, and the date as "**Expiry date of the client secret**".
4. Press "**Save**". The method does not need approval again.
5. Sign in with the method in a private window, then delete the old secret in the IdP.

- Tenant administrators get a notification 30 days and 7 days before the date, and once it has passed. If the date is entered later than that, or the server was stopped, only the latest of these is sent. Clicking it opens the method. The screen marks the date from 30 days before.
- Agent Fleet cannot read the date from Entra ID. If it is not entered, nobody is told beforehand. For a method registered earlier, enter the date and leave the secret empty.
- When Entra ID refuses the secret as expired at a sign-in, tenant administrators are told whatever date is entered.
- Only an active method is watched.
- Notifications appear in the Console, so an administrator who can no longer sign in does not see them. Renew the secret before the date, or link a second sign-in method to the administrator's account ("**Settings → Personal → Account**"). If nobody in the tenant can sign in any more, a deployment administrator can enter the new secret.

## Changes that need approval again

Approval covers the configured issuer or organization and its trust settings. After either change below, the method returns to "Waiting for approval".

- Changing the issuer, `client_id`, email trust method, sign-in type, or account matching setting
- Adding a domain, tenant ID, or GitHub organization

## Method status

| State | Meaning |
|---|---|
| Waiting for approval | The method requires deployment administrator approval before it accepts sign-ins. |
| Active | The method is approved and accepts sign-ins. |
| Suspended | The method is suspended. Select "**Request approval**" to submit it again. |
| Approved, but the settings are incomplete | The method is approved and requires additional configuration before it can accept sign-ins. |

The "**Accept**" and "**Show button**" indicators are read-only for tenant administrators.

- Disabling "**Show button**" hides the method from the sign-in page. With "**Accept**" enabled, existing users can still use that method.
- The sign-in page must show at least one sign-in button.

## Tenant sign-in URL

Once at least one method is approved, the screen shows "Sign-in URL for this tenant:". Share this URL with members.

## Suspend or delete a method

- "**Suspend**" stops sign-in with that method. Suspend an IdP immediately if you suspect a credential leak.
- If active members have used only this method, the Console displays their count and asks for confirmation. Suspending the method blocks their access.
- Before suspending, have those people link another sign-in method to their account ("**Settings → Personal → Account**"). Once it is suspended they cannot add one themselves.
- "**Delete**" stops everyone who used that method from signing in. Their workspaces, homes and stored credentials are kept.

## Sign-in rules

"**Sign-in → Sign-in rules**" shows the active rules. Use it to identify which rule blocked an invitation. Rules also prevent nonmatching addresses from joining automatically.

| Rule | Meaning |
|---|---|
| Auto-join domains | People with an address in the domain join this tenant at first sign-in. A domain can belong to one tenant only. |
| Invite domains | The restriction applies when adding a member. Existing members retain access. |

- "not set (no restriction)" means the rule is absent.
- To change a rule, ask a deployment administrator.

## Troubleshooting

### A member cannot switch tenants

The same email address at different IdPs is treated as a different sign-in. A member can switch to this tenant only if it accepts their sign-in method.
Ask the deployment administrator to enable "**Accept**" and leave "**Show button**" off for that method. The roster still determines which members can enter.

### A member has accounts with both providers

Members can link the second method under "**Settings → Personal → Account**" without administrator action.

## Related

- [Add a member](../members/add.md)
- [Restrict tenant access by network](networks.md)
- [Roles and what they may do](../../ref/roles.md)
