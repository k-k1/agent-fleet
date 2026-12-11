---
audience: "users who want to browse workspace files in the Console or download them locally"
source_of_truth: "the Console's Files view in the left pane and its right-click menu"
---

# See and download files

English | [日本語](browse.ja.md)

Use the **Files** view in the left pane to browse the workspace and open files. From the right-click menu, you can download individual files or download an entire folder as a zip archive.

## Browse files

The **Files** view in the left pane displays the workspace contents as a tree.

- Repository entries collapse and expand with their triangle button. Collapse other entries when you want to focus on a single working directory.
- Nested levels that contain only a single subfolder collapse onto one line, such as `a/b/c`.
- On a repository entry, switch between **Tree** and **Changes** (changed files only). Changed files carry an `Untracked`, `Added`, `Modified`, `Renamed`, or `Deleted` badge.
- Ctrl-click (or middle-click) a file to open it in a new pane while keeping the current view open.

For details on how opened files are rendered, see [View documents and diagrams](view.md).

The Files filter searches paths under the selected repositories or home scope, including collapsed folders. `docs guide -draft` requires both positive terms and excludes paths containing `draft`. Full-width spaces separate terms too.

## Right-click menu

Right-click a file or folder to open its action menu. On a touch screen, long-press; on a keyboard, press the Menu key.

![The right-click menu of the folder docs: New file, New folder, Copy the name, Copy the relative path, Open shell here, Open in gallery, Download as zip, Rename and Delete](../../assets/files-menu-en-light.webp)

| Item | Action |
|---|---|
| New file, New folder | Creates a new file or folder in that location. |
| Copy the name, Copy the relative path | Copies the name or relative path to the clipboard. |
| Open shell here | Starts a shell session with that folder as its working directory ([Open a shell from a folder](#open-a-shell-from-a-folder)). |
| Download | Downloads a single file. |
| Download as zip | Downloads a folder as a zip archive ([Download a folder as zip](#download-a-folder-as-zip)). |
| Translate with assistant, Summarize with assistant | Sends the file to an assistant chat ([Hand a file to a session](send.md)). |
| Rename, Delete | Renames or deletes the item. Deleting a folder removes all of its contents and asks for confirmation first. |

Items to open a file in the reader or the gallery are also available. For the complete list of items and when they appear, see [Icons, badges and menus](../../ref/console-ui.md#files-and-folders).

## Add files

- Drag and drop files onto the **Files** tree to upload them.
- If a file with the same name already exists, a confirmation dialog asks whether to overwrite it.
- Use **New file** in the right-click menu to create an empty file.

## Open a shell from a folder

Right-click a folder and select **Open shell here** to start a shell session in that directory. The session is named `shell · <folder name>`.

- If the folder is inside a repository's working directory, the session belongs to that working directory.
- This also works for paths outside the home directory.

## Download a folder as zip

1. Right-click a folder and select **Download as zip**. The folder menu in the image gallery offers the same item.
2. The Console checks the folder and shows a toast with the file name, file count, size, and excluded items.
3. The browser saves `<folder name>.zip`.

Inside the zip archive, everything is placed under a top-level `<folder name>/` preserving the folder structure. Empty folders and non-ASCII file names are kept intact.

| Excluded from zip | Reason |
|---|---|
| `.git` and `node_modules` below the selected folder | Excluded because they tend to be large. Selecting those folders directly includes them in full. The menu tooltip states this as well. |
| Folders hidden from the file list | Excluded because they contain credentials and agent internal state ([Some folders are not shown](#some-folders-are-not-shown)). |
| Symbolic links, hard-linked files, and special files | The toast reports how many were skipped. |

- **Oversized folders are rejected.** Limits apply to file count, folder count, depth, total size, and read time. Exceeding any limit displays an error naming the limit, and the download does not start. See [Limits and defaults](../../ref/limits.md#product-limits).
- **One archive at a time.** A workspace builds only one zip archive at a time. Triggering another while one is building reports that it is busy.
- **The home directory itself** (the root of the tree) cannot be downloaded.

## Automatic tree refresh

The tree refreshes automatically, so manual reloads are rarely necessary.

- When a session finishes a turn and waits for input
- While a session is active (running working directories refresh every 20 seconds)
- When returning to the browser tab or window
- When reopening a collapsed folder
- Immediately after cloning or after starting or stopping the workspace

Automatically added file entries are highlighted for a few seconds. If none of these triggers apply, click the ⟳ button in the header to refresh manually.

## Troubleshooting

### Some folders are not shown

The tree intentionally hides folders containing agent login data and encrypted storage (such as credential files for claude, codex, and opencode, SSH keys, and Agent Fleet internal state). They are omitted from the list and cannot be opened directly. This is expected behavior.

### A zip download fails only in the browser's list

A full disk, read errors, files growing during archive creation, or timeouts on slow volumes cannot be detected during the Console's pre-check. When one occurs, the download fails and appears only in the browser's download list. Partial zip files are never delivered.

- A file disappearing or turning into a link during archive creation also causes failure. Retry the download.
- Files currently being written may be archived in a partial state. Download when no process is actively writing to the folder.

### Stopped on "a name that cannot go in a zip"

If a file name contains a backslash, a control character, or invalid UTF-8, the entire download stops with an error naming that file. Rename the file or select a folder that excludes it.

## Related

- [View documents and diagrams](view.md): read opened files
- [Edit a file](edit.md): edit an open file in place
- [Use the image gallery](../images/gallery.md): browse images in a folder side by side
- [Limits and defaults](../../ref/limits.md#product-limits): limits on zip downloads
