---
audience: "users who want agents to work in a Subversion repository"
source_of_truth: "Subversion in the Console's \"Add a repository\", and the svn entry's menu"
---

# Use a Subversion repository

English | [日本語](svn.ja.md)

In addition to Git, you can check out Subversion (SVN) repositories and work in them from agent sessions. Once credentials are saved, `svn update` and `svn commit` inside a session run without password prompts.

- SVN does not support worktrees. Sessions launched from an svn entry run directly in that working copy.
- Branch switching and the **Changes** pane are Git-only. Commit changes by running `svn commit` inside a session.

## Check out

1. Click **Add** under **Repositories** in the Sessions view.
2. Set **Kind** to **Subversion**.
3. Fill in the fields and click **Check out**.

!["Add a repository" on the Subversion kind: Repository URL, path trunk, username taro, password, the "Save credentials" and "Trust self-signed certificate" checkboxes, folder name design, and the "Check out" button](../../assets/code-svn-en-light.webp)

| Field | Value |
|---|---|
| Repository URL | Enter the URL of the repository. |
| Path (optional) | Specify the subtree to check out (such as `trunk` or `branches/x`). Leave empty for the full URL. |
| Username (optional), Password (optional) | Enter credentials for HTTP Basic authentication. |
| Save credentials | Appears once a username is entered. Check to store credentials encrypted and reuse them for future updates. |
| Trust self-signed certificate | Disables TLS certificate verification for that server. |
| Folder name | Specify the directory name for the working copy. |

- To work on multiple tasks in parallel, check out another path into a separate folder. Each checkout is isolated like separate Git clones.
- Passwords never appear in process arguments or plaintext caches.

## Enter credentials later

If you did not save credentials during checkout, you do not need to check out again.

- Select **Re-authenticate (svn)** from the svn entry's right-click menu, enter your username and password, and click **Authenticate and save**.
- Entered credentials are verified against the server before saving.
- If an update fails due to authentication, this dialog opens automatically.

Saved credentials are listed on the Subversion card under **⚙ Settings → Connections → Subversion**.

- Add new entries or click **Disconnect** from that card.
- URLs can be registered at either the repository level or the server level. Longest-prefix matching applies, so repository-specific credentials take precedence over server-wide entries.

## Use a server with a self-signed certificate

For internal servers whose certificates cannot be verified by default CAs, select **Trust self-signed certificate** during checkout.

- Disables certificate checks for that server, allowing self-signed certificates, unknown CAs, and hostname mismatches.
- Saved per server and persisted across subsequent updates.
- Intended for development servers.

## Update and view logs

Each svn entry displays its current revision (such as `r1234`). The right-click menu provides the following actions:

| Item | Action |
|---|---|
| Update (svn) | Updates the working copy to the latest revision. |
| Clean up lock (svn) | Removes a working-copy lock left by an interrupted operation. |
| Re-authenticate (svn) | Updates stored credentials. |
| Show log | Lists revisions in reverse chronological order. |
| Local changes | Displays `svn status`. Click a file to view its diff. |

- Logs can be filtered by path, and **Load more** fetches older revisions. Revisions newer than the working copy are marked **not updated yet**.
- Select a revision to view its changed paths and diffs.
- Right-clicking a folder or file inside the working copy in **Files** and choosing **Show log** opens the log filtered to that path.
- Logs are fetched from the server only when opened or when **Load more** is clicked.
- Both the log view and local changes view are read-only.

## Use svn in a session

Saved credentials apply automatically to `svn` commands inside sessions. `svn update` and `svn commit -m "…"` do not require `--username`.

Password prompts occur only in two cases:

- Running `svn commit` without `-m` (`svn` opens an editor, so the prompt appears in the terminal).
- Explicitly passing `--username` or `--password` on the command line (explicit flags override saved credentials).

## Troubleshooting

### Update fails with an error asking for "svn cleanup"

The working copy is locked. Checkout and update attempt one automatic cleanup; if the lock persists, select **Clean up lock (svn)** from the entry's menu.

### "The server rejected these credentials. …"

The username or password is incorrect. Verify and re-enter your credentials.

### Opening the log prompts for re-authentication

The server requires authentication. Enter your credentials to load the log.

## Related

- [Clone a repository](clone.md)
- [Connect a Git service](connect-git.md): GitHub and Bitbucket settings on the same tab
