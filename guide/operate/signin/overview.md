---
audience: "a deployment administrator who connects an IdP to the deployment (works on the host and edits `.env`)"
source_of_truth: "the Control Plane's sign-in settings, as it reads them from `.env` (where this page and the code disagree, the page is wrong)"
---

# Set up how people sign in

English | [日本語](overview.ja.md)

Connect Google, Microsoft Entra ID, GitHub or another OIDC IdP to the deployment and show its button on the sign-in page.
This page covers the steps common to every IdP and how to verify that sign-in works.

## Overview

| Administrator action | Control Plane action |
|---|---|
| Create an app (client) at the IdP and register one redirect URI. | |
| Put the values in `.env` and restart the Control Plane. | Reads the settings at startup and builds a button for each usable IdP. |
| | Leaves out only an IdP whose settings are incomplete, and logs the reason. |
| Approve an IdP that a tenant registered. | Shows the approved IdP's button on that tenant's own sign-in page. |

The Control Plane runs the sign-in flow (OAuth / OIDC) itself. This is `AUTH=oauth` in `.env`; `AUTH` has no default.

## Before you start

- Each IdP you enable needs a **confidential client**, which is a client with a client secret.
- Any number of IdPs can be enabled at the same time. Buttons appear in this order: Google, then the OIDC IdPs in the order listed in `AF_OIDC_PROVIDERS`, then GitHub.
- An IdP with a settings problem disables only that IdP. The Control Plane refuses to start only when no sign-in method is usable, or when an Entra issuer is a multi-tenant endpoint ([Sign in with Microsoft Entra ID](entra.md)).
- A change to `.env` takes effect the next time the Control Plane starts. An IdP that a tenant registers from the Console takes effect when it is approved.

> [!NOTE]
> The Control Plane does not support SAML-only IdPs (HENNGE One, TrustLogin, CloudGate and the like) or LDAP. Put oauth2-proxy or Keycloak in front and set `AUTH=proxy` so that the Control Plane trusts the email address the gateway sets. The pages in this chapter do not apply in that mode.

## Register the redirect URI

Register this one URI at every IdP as the **authorized redirect URI** (on GitHub, the *Authorization callback URL*):

```
https://<PUBLIC_DOMAIN>/oauth2/callback
```

- It must match `<PUBLIC_BASE_URL>/oauth2/callback` **character for character**: same scheme, same host, no trailing slash, and no port unless `PUBLIC_BASE_URL` has one.
- It stays one URI however many IdPs are enabled. The IdP a callback belongs to travels in a signed cookie, not in the URL.
- A tenant registers this same URI at its own IdP. It is **this deployment's** URL, not the tenant's.
- When `PUBLIC_BASE_URL` changes, fix the URI at every IdP in the same change. Otherwise everybody stops at the IdP's error page.

A mismatched redirect URI is the most common setup failure.

## Which setting goes where

There are two kinds of sign-in method, and the same setting lives in a different place for each.

- **Deployment-wide method**: written in `.env` by the deployment administrator. It appears on every sign-in page.
- **Method registered by a tenant**: registered in the Console by a tenant administrator, and active once the deployment administrator approves it. It appears only on that tenant's own sign-in page ([Approve a tenant's own sign-in](tenant-idp.md)).

| Setting | Deployment-wide (`.env`) | Registered by a tenant (Console) |
|---|---|---|
| The app registration | Created by the deployment administrator at the IdP. | Created by the tenant at its own IdP. |
| The redirect URI | `https://<PUBLIC_DOMAIN>/oauth2/callback` | The same one URI. |
| Which methods exist | `AF_OIDC_PROVIDERS` (Google and GitHub have their own keys). | One row of **Sign-in methods** per method. |
| client_id and client_secret | `.env` | Input fields. Encrypted with `AF_MASTER_KEY` and never shown again. |
| The issuer | `AF_OIDC_<ID>_ISSUER` | **Issuer URL** |
| Why the email address can be trusted | `AF_OIDC_<ID>_TRUST` (no default). | **How the email is trusted** |
| Who may enter | `AF_OAUTH_ALLOWED_EMAILS`, `_DOMAINS`, `_EMAILS_FILE`, or the per-IdP `AF_OIDC_<ID>_ALLOWED_*`. | **Email domains to admit** (required; the deployment-wide allowlist is not used). |
| GitHub organisations | `AF_GITHUB_ALLOWED_ORGS` | **Allowed GitHub organizations** |
| Entra tenant IDs | `AF_OIDC_<ID>_ALLOWED_TIDS` | **Allowed tenant ids (Entra tid, optional)** |
| The button label | `AF_OIDC_<ID>_LABEL_JA`, `_LABEL_EN` | **Button label (Japanese)**, **Button label (English)** |
| Treating one person as the same across app registrations | `AF_OIDC_<ID>_LINK_CLAIM` (any claim). | **How the same account is recognised** (`oid` only). |
| When it takes effect | The next time the Control Plane starts. | When it is approved. |
| Where the button appears | `/login` and every `/login/<slug>`. | `/login/<slug>` only. |
| How the tenant's list shows it | Marked "**Deployment-wide**"; the tenant cannot edit it. | A row the tenant created and can edit. |

The following have no setting:

- Google's endpoints and trust rule.
- GitHub's `github.com` and `api.github.com`.
- The scopes requested from Google and GitHub. An OIDC IdP can change its scopes with `AF_OIDC_<ID>_SCOPES`, but this is rarely needed.

## Set up each IdP

| IdP | Page |
|---|---|
| Google | [Sign in with Google](google.md) |
| Microsoft Entra ID | [Sign in with Microsoft Entra ID](entra.md) |
| A GitHub organisation | [Sign in with GitHub](github.md) |
| Okta, Keycloak, Auth0, Cognito, GitLab and others | [Sign in with another OIDC IdP](oidc.md) |
| An IdP a tenant registered itself | [Approve a tenant's own sign-in](tenant-idp.md) |

## Check that it worked

Work down the list; each step assumes the previous one passed. The commands are for Docker Compose. On another target, read the Control Plane's log
as that target's runbook describes (they open from [Operating a deployment](../README.md)).

1. **Check which methods were built.** One log line lists the enabled deployment-wide IdP IDs in button order. An ID missing here was never built, so the sign-in page cannot explain why.

   ```sh
   docker compose logs cp | grep "login providers:"
   ```

2. **Find out why a method is missing.** Each `WARNING: login provider "…" disabled — …` line names the setting that was missing or invalid. The most common is `AF_OIDC_<ID>_TRUST`, which has no default. Google and GitHub print their own lines.

   ```sh
   docker compose logs cp | grep -i "login provider"
   ```

3. **If the Control Plane does not start**, there are only two possible reasons:
   - An Entra issuer is a multi-tenant endpoint ([Sign in with Microsoft Entra ID](entra.md#troubleshooting)).
   - `AUTH=oauth requires AF_COOKIE_SECRET, PUBLIC_BASE_URL and at least one login provider …`: no usable method is configured.

4. **Open `https://<PUBLIC_DOMAIN>/login`** and count the buttons. There should be as many as the IDs in step 1, with Google first and GitHub last.
   - "No sign-in method is configured. Please contact your administrator." means step 1 built nothing.
   - A method that has "**Show button**" turned off for the default tenant (`default`) does not appear here either, because this page is drawn as the default tenant's page. If the count is off, check the default tenant's list of sign-in methods first.
   - The default tenant's "**Accept**" restriction does not apply here. This page is the only way in for people who belong to no tenant, so it must never end up with zero buttons.

5. **Open `https://<PUBLIC_DOMAIN>/login/<slug>`.** It shows the deployment-wide buttons that the tenant accepts (minus those with "Show button" off), followed by the tenant's own approved methods. When an approved method has no button, the reason is in the log.

   ```sh
   docker compose logs cp | grep -i "tenant login provider"
   ```

   - An instruction to hide every button is ignored, so this page is never empty.
   - An unknown slug is not an error; it shows the plain sign-in page. This is intentional; do not investigate it.

6. **For GitHub only**, run `docker compose logs cp | grep "returned 403"` before drawing conclusions about a rejection ([Sign in with GitHub](github.md#the-organisation-has-to-approve-the-app)).

7. **Sign in once, end to end,** with an account that should be admitted.
   - A page saying a **new workspace** was created means this deployment has never seen that email address. The page exists so that people notice before they start work in the wrong place.
   - Accounts with different email addresses cannot be merged afterwards. A person who has both accounts can add the other one under **Settings → Personal → Account**, "**Add a sign-in method**". Only a method that claims the same email address can be added, and it must meet that method's own organisation and domain conditions.

If sign-in still fails, see [Cannot sign in to Agent Fleet](../diagnose/cannot-login.md).

## Related

- [Approve a tenant's own sign-in](tenant-idp.md)
- [Cannot sign in to Agent Fleet](../diagnose/cannot-login.md)
- [Choose how people sign in](../../admin/access/signin-methods.md) (what a tenant administrator does)
- [Roles — who may do what](../../ref/roles.md)
