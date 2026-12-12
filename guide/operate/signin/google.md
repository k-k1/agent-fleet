---
audience: "a deployment administrator who connects an IdP to the deployment (works on the host and edits `.env`)"
source_of_truth: "the Control Plane's sign-in settings, as it reads them from `.env` (where this page and the code disagree, the page is wrong)"
---

# Sign in with Google

English | [日本語](google.ja.md)

Let people sign in to this deployment with a Google account. Create an OAuth client in Google Cloud Console
and put two values in `.env`.

## Overview

| Administrator action | Control Plane action |
|---|---|
| Create an OAuth client in Google Cloud Console. | |
| Put the client ID and secret in `.env` and restart. | With both set, shows the Google button first on the sign-in page. |
| Define who may enter with the allowlist. | Takes only addresses Google has verified, and checks them against the allowlist. |

## Create the client in Google Cloud Console

1. Select the project that will hold the client (create one if there is none).
2. Configure that project's **OAuth consent screen**.
   - Choose **Internal** to restrict the screen to users of your Google Workspace domain; otherwise choose **External**.
   - This setting controls who can reach the consent screen. Who may sign in is decided by Agent Fleet's allowlist.
   - Do not use **Personal mode** for a deployment others sign in to: only the account that set the project up in Personal mode can sign in, and the choice cannot be changed later. It suits a deployment one person uses ([Reach a one-person deployment over Tailscale](../compose/remote-access.md)).
3. Choose **Credentials → Create credentials → OAuth client ID**, with the type **Web application**.
4. Add `https://<PUBLIC_DOMAIN>/oauth2/callback` under **Authorized redirect URIs** ([Register the redirect URI](overview.md#register-the-redirect-uri)). **Authorized JavaScript origins** is not needed.
5. Create the client and note the **client ID** and **client secret** immediately.

## Put it in .env

```sh
GOOGLE_OAUTH_CLIENT_ID=<client-id>.apps.googleusercontent.com
GOOGLE_OAUTH_CLIENT_SECRET=<client-secret>
```

- These two keys are the only settings. Setting both turns the Google button on, and the IdP's ID is `google`.
- `google` is not added to `AF_OIDC_PROVIDERS`, and there are no `AF_OIDC_GOOGLE_*` keys.
- The issuer, the endpoints and the trust rule are built in and cannot be changed. Only addresses that Google marks `email_verified` are accepted, and the requested scopes are `openid email`.
- A personal `gmail.com` address also passes Google's check. Use `AF_OAUTH_ALLOWED_DOMAINS` to limit sign-in to the organisation's own users.

Then restart the Control Plane and go through [Check that it worked](overview.md#check-that-it-worked).

## Troubleshooting

### Google shows redirect_uri_mismatch

The URI registered on the client does not exactly match `<PUBLIC_BASE_URL>/oauth2/callback`. Google compares the whole string.

### The button does not appear

Only one of the two keys is set. The Control Plane's log contains this line:

```
WARNING: google login disabled — set both GOOGLE_OAUTH_CLIENT_ID and GOOGLE_OAUTH_CLIENT_SECRET
```

### Only test users get through

The consent screen is **External** and still in testing. Google blocks every account that is not a test user before it reaches the Control Plane.

### Google lets them through but Agent Fleet refuses

The allowlist, not Google, is refusing the account. See [Cannot sign in to Agent Fleet](../diagnose/cannot-login.md).

## Related

- [Set up how people sign in](overview.md)
- [Cannot sign in to Agent Fleet](../diagnose/cannot-login.md)
