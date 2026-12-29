---
audience: "users cloning a repository into the workspace to start working"
source_of_truth: "\"Add\" in Repositories in the Sessions view of the Console's left pane"
---

# Clone a repository

English | [日本語](clone.ja.md)

Clone repositories from GitHub, Bitbucket, GitLab, Gitea, Forgejo, or the built-in Git into your workspace. Cloned repositories appear under **Repositories** in the Sessions view, where you can launch sessions from them.

Submodules and Git LFS content are fetched automatically on clone.

## Prerequisites

- Start the workspace. **Add** is disabled while the workspace is stopped.
- For private repositories, [connect a Git service](connect-git.md) first.

## Clone from a connection

1. Click **Add** under **Repositories** in the Sessions view to open **Add a repository**.
2. Set **Kind** to **Git** and **Source** to **Pick from connections**.
3. Select the tab for your service, then pick a repository and branch.
4. Click **Clone**.

The clone's progress, and then its outcome, stays under the filter box at the top of **Repositories** while you scroll the list.

!["Add a repository". Kind is Git and Source is "Pick from connections". On the Bitbucket tab acme/payments-api and main are picked; the GitHub and Internal tabs cannot be pressed. "New branch (optional)" and "Folder name" below](../../assets/code-clone-en-light.webp)

- Private repositories display a 🔒 icon.
- Tabs for unconnected services are disabled and show `Not connected (Settings → Git)`.
- Each connected GitLab, Gitea, or Forgejo server has its own tab. Connect the server first to see its repositories.
- The **Internal** tab lists repositories hosted in your tenant's [built-in Git](internal-git.md).

## Clone from a URL

To clone a repository without a configured connection, set **Source** to **Enter URL**.

| Field | Value |
|---|---|
| Clone URL | Enter the repository URL in `https://…` or `git@…` format. |
| Branch (optional) | Leave empty to use the default branch. |

## Start on a new branch

Enter a branch name in **New branch (optional)** to create and check out a new branch based on the selected branch. Leave it empty to stay on the base branch.

- Use **Folder name** to customize the directory name for the clone.
- If a working directory with the same name already exists, a non-conflicting folder name is filled in automatically.
- Folder names must start with an alphanumeric character and must not conflict with another working directory.

## Start from nothing

To initialize a brand-new repository with no remote source, set **Kind** to **New folder**, enter a name, and click **Create**.

- Creates an empty directory under `~/repos` and initializes it with `git init`.
- Adds the directory to **Repositories** in the left pane like any other repository.
- You can attach a remote later from a terminal using `git remote add`, or create a remote in the [built-in Git](internal-git.md).

You can also create one from **Start → Start in a new folder…**, which proceeds directly to the **Start working** screen after creation.

## Submodules and Git LFS

| Feature | Behavior |
|---|---|
| Submodules | Fetched after cloning and after creating a worktree. Submodules registered over SSH are fetched over HTTPS instead. |
| Git LFS | Fetched during clone and checkout. |

- Even if fetching a submodule fails, the parent repository clone still succeeds.
- If a Git LFS file cannot be downloaded during a clone (for example, the server has lost it), the clone is kept. The other LFS files are downloaded, and the ones that could not be remain as LFS pointers. A row under **Repositories** names them (up to the first 50) and stays until you dismiss it. The Console does not open the launch screen for such a clone by itself. Worktrees can still be created from it (next item).
- A worktree is also made when a Git LFS file cannot be downloaded while creating or recreating it. That file stays an LFS pointer; the others have their content.
- A row under **Repositories** names those files (up to the first 50) until you dismiss it, delete the worktree or restart the Workspace. They stay pointers until `git lfs pull` succeeds there.
- If a worktree cannot be created for another reason, the branch made for it is removed. A branch that was already there is kept.
- Because each worktree clones its submodules separately, large submodules may not finish before the session starts. You can begin working immediately while fetching continues in the background.

## Troubleshooting

### "Started work with submodules not checked out"

The submodule fetch did not finish before the session started. When it completes, a **Submodules are now checked out** notification appears.

- Click the notification to open that working directory's commit graph and inspect submodule fetch status.
- Interrupted submodule fetches are repaired automatically on the next session launch.
- To fetch immediately, navigate to the working directory in a terminal and run `git submodule update --init --recursive`.

### A file shows "LFS pointer"

Git LFS content has not been fetched in that working directory yet. Navigate to the repository in a terminal and run `git lfs pull`.

### A new folder offers no worktree

A new worktree cannot be created before the repository has an initial commit. Sessions launch directly in the folder, as noted on the launch screen. After the first commit, it supports worktrees like any other repository.

## Related

- [Connect a Git service](connect-git.md)
- [Launch a session from a repository](launch-from-repo.md)
- [Use a Subversion repository](svn.md): choose `Subversion` under **Kind**
- [Use the built-in Git](internal-git.md)
