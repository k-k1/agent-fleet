---
audience: "a tenant administrator who wants members to connect GitHub, Bitbucket, Jira and Microsoft Teams with OAuth"
source_of_truth: "the Console's tenant settings, Integrations › Integration OAuth apps"
---

# Choose the OAuth apps for integrations

English | [日本語](oauth-apps.ja.md)

Configure the OAuth app behind "**Connect with OAuth**" for GitHub, Bitbucket, and Jira. Members can connect through OAuth without creating an access token themselves. Microsoft Teams also needs an app, registered on the same screen.

## Configuration scope

- Select an app for GitHub. Create and register separate apps for Bitbucket, Jira, and Microsoft Teams.
- Saving applies the setting immediately without approval. Agent Fleet shows "**Connect with OAuth**" and stores the resulting token in the member's workspace after authorization.
- Members can also connect by pasting a token if no app is registered, except to Microsoft Teams, which has no token to paste.
- The setting applies per provider and tenant. The app's scopes and each member's provider permissions determine what the connection can do.

## Choose the app for GitHub

On the GitHub card under "**Tenant settings → Integrations → Integration OAuth apps**", choose "**Which GitHub app members connect through**".

![The GitHub card: under "Which GitHub app members connect through", four choices: Built-in OAuth App, Built-in GitHub App, Your own app and None](../../assets/admin-oauth-github-en-light.webp)

| Option | Member workflow | Use case |
|---|---|---|
| Built-in OAuth App | Members authorize once. The token can read and write every repository the member can access with the `repo` and `workflow` scopes. | This is the default for the first tenant in a deployment and suits individuals and small teams. |
| Built-in GitHub App | Members install the app on their account or organization, select repositories, and authorize it. | Use this for repository-specific permissions. Only an organization owner can install the app on an organization. |
| Your own app | Members connect through the registered OAuth App or GitHub App. | Use this for an organization-managed app. |
| None | Members paste an access token. "**Connect with OAuth**" is unavailable. | |

- The built-in apps require no registration. The GitHub device flow uses no client secret. The token is stored only in the member's workspace and is inaccessible to other members.
- The card indicates when a deployment administrator has disabled the built-in apps.
- "**Reset to default**" clears the saved selection.

### Use your own app

1. Register the app in your GitHub organization and select **Enable Device Flow**. Saving requires device flow.
2. Choose "**Your own app**" and paste the client_id.
3. For a GitHub App, enter the app's page (`https://github.com/apps/<app name>`) as "**Install page (GitHub App only)**". Leave it empty for an OAuth App.
4. Press "**Save**".

- On save, Agent Fleet queries GitHub and displays the app type under "**Detected**". If GitHub is unavailable, Agent Fleet infers the type from the client ID and confirms it at the first member connection.
- A GitHub App can access only the repositories where it is installed. Members are directed to the installation page and receive a warning after connecting if the app has no installations.
- A GitHub App may keep **Expire user authorization tokens** on. Agent Fleet renews the tokens without a client secret. A member whose authorization was revoked, or whose refresh token expired after about six months unused, is asked to connect again.

## Register an app for Bitbucket or Jira

1. Create an OAuth app in your organization on the provider's site. The card links to the registration page under **Where to register the app:**.
2. Set the **callback URL** shown on the card in that app. Use the exact URL shown. A mismatch returns a provider error during authorization.
3. Paste the client_id and client_secret into the card. Bitbucket calls them Key and Secret.
4. Press "**Save**".

- Agent Fleet encrypts the client secret on save and does not display the stored value. When editing, leave the field empty to retain the secret or enter a new value to replace it.
- "**Remove registration**" takes "Connect with OAuth" away. Members connected with a token are unaffected.

### Troubleshoot OAuth app registration

If the card reports that the deployment's public address is unset, no callback URL is available. Ask the deployment administrator to configure the setting named on the card.

When a Bitbucket or Jira token exchange fails, the Control Plane logs one entry starting with `oauth token exchange failed: provider=… tenant=…`. The rest of the entry contains one of the following:

- The status and the provider's `error` and `error_description`.
- The status and the reason the response body could not be read.
- The transport error.

Ask the deployment administrator for that entry. The `error` field usually identifies the cause, such as an incorrect client secret or callback URL.

### Bitbucket permissions

Bitbucket puts no scopes in the authorization URL, so the consumer's Permissions are exactly what every member's token carries.

| Permissions | Used for |
|---|---|
| Account: Read, Repositories: Read and Write | clone and push |
| Pull requests: Read and Write | `bkt pr create` in sessions, comments, the issue-tracker list |
| Pipelines: Read | `bkt pipeline` and build results |
| Pipelines: Write | Also starting and stopping pipelines |

- Without them, reads still work but those commands fail with `403 Forbidden: Your credentials lack one or more required privilege scopes`.
- When you add a permission later, members who are already connected reconnect Bitbucket, because their token keeps the old permissions.

### Jira app settings

Jira uses an Atlassian 3LO app, registered separately from the Bitbucket consumer.

- When creating the app, Resource-level is the recommended Access type: permissions are limited to the one site that was authorized.
- Add the Jira API under Permissions and allow `read:jira-work`, `read:jira-user` and `write:jira-work`. `offline_access` is added to the authorization URL by Agent Fleet, so there is nothing to set.
- **Turn Sharing on under Distribution.** Until then the app is "in development" and only the person who created it can authorize it.

> [!WARNING]
> Without Sharing, your own test passes but every other member is stopped by Atlassian's "You don't have access to this app".
> That page comes before authorization, so nothing reaches Agent Fleet: no error appears and the member simply stays unconnected.

- Turning Sharing on asks for a Vendor name, Contact link and Privacy policy URL, which members see when they authorize. Put the company name and a support contact there, not a personal name or private address.
- The app is not listed on the Atlassian Marketplace. Members see a notice that it has not been reviewed by Atlassian; for an app you registered yourself, that is normal.

### Allow Jira boards, sprints and epics

The Jira CLI requires the Jira Software scopes for boards, sprints, and epics. Grant the scopes in Atlassian before enabling them in Agent Fleet.

1. In the Developer Console, open the app's **Permissions → Jira API → Configure → Granular scopes → Edit Scopes** and select the eight below. Keep the classic scopes as they are.
2. Then tick "The app also grants the Jira Software scopes (boards, sprints, epics)" on the Jira card and press "**Save**".
3. Have members who are already connected reconnect Jira.

| Shown as | Code |
|---|---|
| View boards, backlogs, and related items | `read:board-scope:jira-software` |
| View sprints | `read:sprint:jira-software` |
| Update and delete sprints | `write:sprint:jira-software` |
| View epics and related issues | `read:epic:jira-software` |
| Update epics | `write:epic:jira-software` |
| View projects | `read:project:jira` |
| View issue details | `read:issue-details:jira` |
| View JQL | `read:jql:jira` |

- Use the scope codes to identify the required scopes. **View board configuration** (`read:board-scope.admin:jira-software`) has a similar name to the first row but grants a different permission and is unnecessary here.
- Enabling the checkbox before granting the scopes prevents every member from connecting. Atlassian rejects authorization requests for ungranted scopes and its error page provides no return link to Agent Fleet.
- A member whose Jira card says "Boards, sprints and epics: not available" is connected without these scopes.

### Allow Confluence

`confluence` in members' sessions uses the same Atlassian authorization as Jira. The order is the same as for Jira Software.

1. In the Developer Console, open the app's **Permissions → Confluence API → Configure → Edit Scopes** and select the fifteen below.
2. Then tick "The app also grants the Confluence scopes (for the confluence CLI)" on the Jira card and press "**Save**".
3. Have members who are already connected reconnect Jira.

| Kind | Scopes |
|---|---|
| Classic | `read:confluence-content.all`, `read:confluence-content.summary`, `read:confluence-space.summary`, `search:confluence`, `write:confluence-content`, `readonly:content.attachment:confluence`, `write:confluence-file` |
| Granular | `read:page:confluence`, `write:page:confluence`, `read:space:confluence`, `read:content.metadata:confluence`, `read:blogpost:confluence`, `read:folder:confluence`, `write:folder:confluence`, `read:hierarchical-content:confluence` |

- Page commands require the granular scopes for the Confluence Cloud API. Requests without them return HTTP 401 with "scope does not match". Agent Fleet requests no page deletion scope, so agents cannot delete pages.
- **An app already set up for Confluence needs the new granular scopes before Agent Fleet is upgraded to a version that requests them.** Otherwise every member who connects or reconnects Jira is refused at Atlassian's consent page. Connections made earlier keep working.
- Until members reconnect, their card says "Confluence: search works, but …" and page commands print a one-line pointer.
- If the checkbox is off, members can still use Jira, but they cannot use `confluence`.
- A member whose Jira card says "Confluence: not available" is connected without these scopes.

## Register an app for Microsoft Teams

The administrator of your organization's Microsoft Entra, such as the IT department, registers the app. If that is someone else, give them the link to [Register the Microsoft Teams app in Entra](teams-entra.md).

1. Tell the Entra administrator the **callback URL** shown on the Microsoft Teams card and the features you want. The permissions each feature needs are in [the list](teams-entra.md#decide-before-you-register).
2. Once the app is registered, you receive the application (client) ID, the directory (tenant) ID, the value of the client secret and the date it expires.
3. Enter them on the card as "**Application (client) ID**", "**Directory (tenant) ID**", "**Client secret (value)**" and "**Expiry date of the client secret**".
4. Tick only the features that were consented to, and press "**Save**".

- All permissions are delegated: an agent sees and does no more than the member's own Teams account can. Permissions for chats are requested only if you allow chats or the search for mentions.
- The client secret expires on the date chosen in Entra. [Renew it](#renew-the-client-secret) before that.
- Members then connect as described in [Use Microsoft Teams](../../user/integrations/teams.md).
- If the deployment restricts outbound connections, ask the deployment administrator to allow `graph.microsoft.com` ([Control outbound traffic](../../operate/secure/egress.md)).

### Renew the client secret

When the client secret has expired, members can no longer connect, and existing sign-ins stop being renewed. Reading, posting, scheduled posts and watches then stop for the whole tenant.

1. Have the Entra administrator create a new client secret ([the steps](teams-entra.md#3-create-a-client-secret)). You receive its value and the date it expires.
2. Enter the value as "**Client secret (value)**" on the Microsoft Teams card, and the date as "**Expiry date of the client secret**".
3. Press "**Save**". Members do not have to sign in again.
4. Have the Entra administrator delete the old secret.

- Tenant administrators get a notification 30 days and 7 days before the date, and once it has passed. If the date is entered later than that, or the server was stopped, only the latest of these is sent. Clicking it opens the card. The card marks the date from 30 days before.
- Agent Fleet cannot read the date from Entra. If it is not on the card, nobody is told beforehand. For an app registered earlier, enter the date and leave the secret empty.
- When Microsoft refuses the secret as expired, tenant administrators are told whatever date is on the card.

### Allow posting to Teams

Both settings for posting are off by default.

| Setting | Effect |
|---|---|
| "**Allow posting to channels as the member**" | Sessions can ask to post. The member approves each post in the Console. Add `ChannelMessage.Send` to the app and grant consent before you turn it on. Members already connected sign in again |
| "**Let members permit posts without a confirmation**" | A member can permit a schedule to post to one channel or thread by itself, with a number of posts per run and an end date of at most 90 days. A member can also permit a session to answer the mentions of them in one channel it watches, for at most 30 days. Needs the setting above |

- Turning the second setting off, or removing or replacing the app, deletes the permissions members have given. Turning it on again does not bring them back.
- The audit log records each answer to a card and each post without one: who, which tool and where, never the text.
- What an agent reads can steer what it posts, and nobody reads the text of an automatic post first. Consider who can write into the sources your members' schedules read, and into the channels their sessions watch: there, anybody who mentions the member causes a reply.

> [!WARNING]
> The settings guard Agent Fleet's own tools. A program in a member's workspace that sets out to can take the sign-in and use it directly for anything the app was granted. If you do not accept that for posting, leave posting off and also withdraw `ChannelMessage.Send` in Entra, both from the app's permissions and from the consent already granted (**Enterprise applications** → the app → **Permissions**). An access token already issued can keep working for 60 to 90 minutes.

### Allow files on posts

"**Let posts carry files from the workspace**" is off by default, and needs posting to be allowed.

- A file is put into the channel's files and attached to the post. The member sees the files on the card and can open them before approving. A scheduled run that posts without a confirmation cannot attach files.
- Microsoft requires `Files.ReadWrite.All` to put a file into a channel. It covers every file the member can open in SharePoint and OneDrive, including changing and deleting them. Agent Fleet's own tools only add files.
- Add `Files.ReadWrite.All` to the app and grant consent before you turn the setting on. Members already connected sign in again.
- The warning above applies here too: a program in a member's workspace that sets out to can use the sign-in to read, change or delete those files. If you do not accept that, leave the setting off. If you turn it off later, also withdraw `Files.ReadWrite.All` in Entra.

### Allow the search for mentions

"**Let members search the channels for messages that mention them**" is off by default. Without it an agent can still read a channel or a thread it is pointed to.

- Microsoft requires `Chat.Read` for any search of messages, also when only channels are wanted. It covers the chats the member takes part in, including what others wrote there, and no one else's chats.
- Agent Fleet passes on mentions in channels only. A mention in a chat is counted, and its text is not given to a session. Reading chats is the setting below.
- Add `Chat.Read` to the app and grant consent before you turn the setting on. Members already connected sign in again.
- The warning above applies here too: a program in a member's workspace that sets out to can use the sign-in to read that member's chats. If you do not accept that, leave the setting off. If you turn it off later, also withdraw `Chat.Read` in Entra, unless you allow chats.

### Allow chats

"**Let sessions read members' chats and send messages to them**" is off by default.

- A session can list the member's direct and group chats, and read the one the member asks for. What it reads, including what others wrote there, goes to the agent's model provider without a confirmation. Check that this fits your organization's rules first.
- A session can ask to send a message, as the member, to a chat they already take part in. The member sees the people and the text on a card and approves each one. The audit log keeps the answer and the chat's ID, not the text.
- A session can send messages to the member's chat with themselves without a confirmation, in a scheduled run too. Nobody else sees them, and the audit log does not record them.
- Add `Chat.Read` and `ChatMessage.Send` to the app and grant consent before you turn the setting on. Members already connected sign in again.
- The warning above applies here too: a program in a member's workspace that sets out to can use the sign-in to read all of that member's chats, and to send messages to anybody in them as the member. If you do not accept that, leave the setting off. If you turn it off later, also withdraw `ChatMessage.Send` in Entra, and `Chat.Read` unless you allow the search for mentions.

## Related

- [Connect a Git service](../../user/code/connect-git.md)
- [Connect an issue tracker](../../user/integrations/issue-tracker.md)
- [Use Jira](../../user/integrations/jira.md)
- [Use Confluence](../../user/integrations/confluence.md)
- [Use Microsoft Teams](../../user/integrations/teams.md)
