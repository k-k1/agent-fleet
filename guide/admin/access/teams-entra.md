---
audience: "a Microsoft Entra administrator, such as the IT department, who was asked to set up Microsoft Teams for Agent Fleet"
source_of_truth: "the Microsoft Entra admin center: \"App registrations\" and \"Enterprise apps\""
search_keywords: "Microsoft Teams, Entra ID, Azure AD, app registration, admin consent, IT department"
---

# Register the Microsoft Teams app in Entra

English | [日本語](teams-entra.ja.md)

Register one app in your organization's Microsoft Entra so that members of Agent Fleet can use Microsoft Teams. You need no Agent Fleet account for this.

## What you register

Agent Fleet is a service for handing work such as software development to AI agents. With this app, members sign in with their own Microsoft account, and can have an agent read Teams threads and post within what you allow.

| Item | What applies |
|---|---|
| Who can use it | Accounts of your own organization only (single tenant). [You can narrow it further](#limit-who-can-use-it) |
| Kind of permission | **Delegated permissions** only. The app can do no more than the person who signed in |
| Where tokens are kept | Encrypted in that person's workspace, their own environment on the Agent Fleet server |
| Where the client secret is kept | Encrypted on the Agent Fleet server |
| Where text that was read goes | To the provider of the AI model in use, and into the conversation with the agent |

## Decide before you register

Agree with the tenant administrator of Agent Fleet on the features to use. Each needs its own permissions. You can start with the ones that are always needed and add others later. To spare a second round, consent now to every one you can accept: a feature stays off until the tenant administrator turns it on.

| Permission | Needed for | What it allows |
|---|---|---|
| `Team.ReadBasic.All` | Always | List the teams the person is in |
| `Channel.ReadBasic.All` | Always | List a team's channels |
| `ChannelMessage.Read.All` | Always | Read messages in channels the person can see |
| `ChannelMessage.Send` | Posting to channels | Post and reply under the person's name |
| `Files.ReadWrite.All` | Files on posts | Add files to a channel's files |
| `Chat.Read` | Searching for mentions of oneself, or reading chats | Read the chats the person takes part in |
| `ChatMessage.Send` | Chats | Send to chats under the person's name |
| `ChannelMember.Read.All` | Mentioning people in posts (**planned**, not used yet) | List the members of channels the person can see |

### What to consider

- **`Files.ReadWrite.All` is wider than its use here.** It covers every file the person can open in SharePoint and OneDrive, including changing and deleting them. Agent Fleet's tools only add files.
- **`Chat.Read` includes what the other people in a chat wrote.** Chats the person does not take part in cannot be read.
- **`ChatMessage.Send` allows sending to any chat the person takes part in.** Agent Fleet's tools ask the person to approve each message to others. A message to their own chat with themselves needs no approval.
- **`ChannelMember.Read.All` is for a feature that is not there yet.** Posts will be able to mention people picked from a channel's members. Agent Fleet does not ask for it today, and everything else works without it. It needs admin consent, so you can add it now with the others. It shows names, email addresses and who is an owner, and changes nothing.
- **The settings in Agent Fleet limit Agent Fleet's tools.** A program in a person's workspace that sets out to can take the token and use Microsoft Graph directly, within the permissions you consented to. Do not add a permission for which you cannot accept that.
- **Watching a channel for mentions needs a way in from the internet.** It uses the permission to read channel messages and no other. Microsoft reports new messages to `/webhooks/teams/` at the public https address of Agent Fleet, by id and without text. Where Microsoft cannot reach that address, everything else works.

## Prerequisites

- **Role**: **Cloud Application Administrator** or **Application Administrator**. Both can register the app and consent for the whole organization.
- **Callback URL**: a URL that starts with `https://` and ends with `/oauth2/teams/callback`. The tenant administrator of Agent Fleet gives it to you. It is shown on the Microsoft Teams card under "Integration OAuth apps" in the tenant settings.

## Register the app

### 1. Create the app

1. In the [Microsoft Entra admin center](https://entra.microsoft.com), open **App registrations** → **New registration**.
2. Enter a name. It is shown when people sign in, so choose one they recognize, such as `Agent Fleet`.
3. For the account type, choose **your organization only** (single tenant).
4. For the redirect URI, choose the type **Web** and paste the callback URL as it is.
5. Press **Register**.

### 2. Add the permissions and consent

1. Open **API permissions** → **Add a permission** → **Microsoft Graph** → **Delegated permissions**. "Application permissions" are not used.
2. Search for the permissions you decided on, tick them and add them.
3. Press **Grant admin consent for (your organization)**. `ChannelMessage.Read.All` and `ChannelMember.Read.All` always need admin consent.
4. Check that the status of every row says "Granted".

`User.Read`, which is there from the start, can stay.

### 3. Create a client secret

1. Open **Certificates & secrets** → **Client secrets** → **New client secret**.
2. Choose when it expires. The maximum is 24 months, and Microsoft recommends less than 12.
3. Copy the "**Value**" right away. It is never shown again after you leave the page. The "Secret ID" is not used.

### 4. Hand over to the tenant administrator

| Hand over | Where it is |
|---|---|
| Application (client) ID | The app's **Overview** |
| Directory (tenant) ID | The app's **Overview** |
| Value of the client secret | Copied in step 3 |
| Expiry date of the secret | Chosen in step 3 |
| Permissions you consented to | Added in step 2 |

> [!IMPORTANT]
> Do not write the value of the secret in an email or a chat. Hand it over the way your organization prescribes, such as with a password manager.

The tenant administrator then [sets up the app in Agent Fleet](oauth-apps.md#register-an-app-for-microsoft-teams).

## Limit who can use it

As registered, everyone in your organization can sign in to the app, although using it also takes an Agent Fleet account.

1. Open **Enterprise apps** → the app → **Properties**.
2. Set **Assignment required?** to **Yes** and save.
3. Under **Users and groups**, add the people who may use it. Assigning groups needs Microsoft Entra ID P1 or P2, and groups inside a group are not included.

Once assignment is required, people can no longer consent for themselves. Make sure that you granted admin consent in step 2.

## Operate the app

| To | Do this |
|---|---|
| Renew the secret | Create a new one before the old one expires and hand its value and expiry date to the tenant administrator. Delete the old one after the new value is on the card |
| Add a permission | Add it under **API permissions** and grant consent again. After the tenant administrator turns the feature on, members sign in again |
| Withdraw a permission | Remove it from the app's **API permissions**, and also revoke it under **Enterprise apps** → the app → **Permissions**, on the **Admin consent** tab |
| Stop everyone at once | Under **Enterprise apps** → the app → **Properties**, set **Enabled for users to sign-in?** to **No** |

- When the secret has expired, members can no longer connect, and existing sign-ins stop being renewed. Tenant administrators are notified beforehand if [the expiry date is on the card](oauth-apps.md#renew-the-client-secret).
- **Consent that members gave themselves is separate.** Revoking admin consent leaves it in place, and the permission with it. Look at the **User consent** tab as well. What is listed there can be revoked only with Microsoft Graph or PowerShell ([Microsoft's steps](https://learn.microsoft.com/en-us/entra/identity/enterprise-apps/manage-application-permissions)).
- To keep members from consenting again, [require assignment](#limit-who-can-use-it), and have the tenant administrator turn the feature off in Agent Fleet.
- After a permission is withdrawn or the app is stopped, an access token already issued can keep working for 60 to 90 minutes.

## Frequently asked questions

### `openid` or `offline_access` is in the list, though nobody added it

These are the basic permissions for signing in. They can join the list after consent. Do not remove them.

| Permission | Used for |
|---|---|
| `openid`, `profile` | Knowing who signed in |
| `offline_access` | Sparing members a new sign-in every time |

### A box "Consent on behalf of your organization" appeared

Microsoft can show it when an administrator signs in. Ticking it and accepting consents to the permissions shown for everyone in the organization. It is not needed if you consented in step 2.

### Signing in fails because the redirect URI does not match

The error is `AADSTS50011`. Under the app's **Authentication**, make the Web redirect URI exactly the same as the callback URL on the card.

### Signing in says that an administrator has to approve

One of the permissions Agent Fleet asked for has no admin consent. Compare the features the tenant administrator turned on with [the list of permissions](#decide-before-you-register), then add what is missing and grant consent.

### Members have to sign in again after a policy change

When you start to require multi-factor authentication, with security defaults or a Conditional Access policy, Microsoft stops renewing sign-ins made without it (`AADSTS50076`). Each member signs in again once and completes it. A policy that asks for a new sign-in at intervals ends the connection each time.

## Related

- [Choose the OAuth apps for integrations](oauth-apps.md): the settings in Agent Fleet, and what to consider for each feature
- [Use Microsoft Teams](../../user/integrations/teams.md): how members use it
