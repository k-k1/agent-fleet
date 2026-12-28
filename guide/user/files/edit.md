---
audience: "users who want to make small edits directly without starting a session"
source_of_truth: "the editor in the Console's file viewer"
---

# Edit a file

English | [日本語](edit.ja.md)

Files open in the viewer can be edited and saved in place without waking a session. Even if an agent modifies the same file concurrently, your edits are never silently overwritten.

## Switch to editing

Open the file and switch the view mode control at the top to editing.

| File type | View controls |
|---|---|
| Markdown | **Edit**, **Preview**, **Split**. Split displays text and preview side by side with synchronized scrolling. |
| `.drawio` diagrams | **Diagram**, **Edit**. Edit modifies the underlying XML as plain text. |
| Other text files | **View**, **Edit**. |

![checkout-flow.md in Split: Save, AI suggest, Edit, Preview and Split at the top, the text on the left and the preview on the right](../../assets/files-edit-en-light.webp)

Files without an editing switch cannot be edited from the Console.

Switching to another tab in the same cell and returning preserves the selected view mode, scroll position, and any unsaved edits. Reloading the browser resets to the initial state.

## Save

Press Ctrl+S (⌘+S on macOS) or click **Save**. The status indicator at the top transitions from **Unsaved changes** to **Saving** to **Saved**.

- Navigating away, moving the pane, reloading, or logging out with unsaved changes prompts for confirmation. Choose **Save and continue** or **Discard and continue**.
- If another user signs in while unsaved changes are on screen, those changes cannot be saved as the new user. The Console names the user who wrote them. Sign in as that user again to save, or copy what you need and discard the changes.
- Files with unsaved changes cannot be detached to another browser tab. Save or discard changes first.

## Have an AI propose a change

1. Select the range to modify. With no selection, the entire file is targeted.
2. Click **AI suggest**.
3. Describe the desired change and press Ctrl+Enter or **Generate**.
4. Review the generated diff and click **Apply** or **Reject**.

- Proposals are never applied automatically.
- If the file changes after a proposal is generated, that proposal can no longer be applied. Generate a new proposal instead.
- This button appears only when **Edit suggestions (editor)** is enabled under **⚙ Settings → AI assistance**.
- Token usage is recorded under **⚙ Settings → Agent usage** as `Edit suggestions (editor)` ([Check prices and usage](../agents/usage.md#token-usage-breakdown)).

## Troubleshooting

### "The file was changed outside this editor"

An agent or another session modified the same file. Click **Check diff** to compare changes before loading the external version.

### "Remote changes conflict with yours"

At save time, the file on disk had already changed. Your local edits (`mine`) are preserved.

| Option | Action |
|---|---|
| Adopt remote | Replaces editor content with the version on disk and discards your edits. |
| Discard mine | Discards your edits. |
| Use remote as base for manual merge | Loads the version on disk as the base so you can re-apply your edits manually. Your pre-save text remains visible for reference. |

If the save outcome is uncertain, both `mine` and the submitted content are preserved. Resolve the state with **Fetch again** or **Explicitly re-save**.

### Save fails

Files with the following characteristics cannot be saved:

- Changes exceeding 2 MiB
- Content containing NUL bytes
- CR or CRLF line endings (only LF is supported)
- Invalid Unicode sequences

## Related

- [View documents and diagrams](view.md): inspect files before editing
- [Hand a file to a session](send.md): delegate larger changes to an agent
- [Commit in the commit graph](../code/commit.md): commit edited files
