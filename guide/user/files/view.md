---
audience: "users who want to view workspace documents, slides, diagrams, and PDFs in the Console"
source_of_truth: "the Console's file viewer"
---

# View documents and diagrams

English | [日本語](view.ja.md)

The file viewer renders code with syntax highlighting, formatted Markdown, Marp slide decks, and `.drawio` diagrams. PDFs and Office documents can also be read directly in the Console without downloading them.

All documents and diagrams are rendered locally inside your browser; no files are sent to external services.

## Open a file

Click a file in the **Files** view of the left pane to open it in the main viewer ([See and download files](browse.md)). The header displays the file name, format, size, and line count.

- Code is highlighted according to its detected language.
- Line numbers and minimap visibility are configured under **⚙ Settings → Display → File viewer**.
- Very large files or files with very long lines fall back to **Plain view** without syntax highlighting or line numbers.
- Files whose Git LFS content has not been fetched yet show an **LFS pointer** badge. See [Clone a repository](../code/clone.md#a-file-shows-lfs-pointer) for instructions on fetching them.

## Read Markdown

A `.md` file opens in formatted **Preview** mode. Use the control at the top to switch back to the raw text.

![checkout-flow.md opened in Preview: the Source and Preview switch at the top, and the front matter table, a heading and a Mermaid sequence diagram in the body](../../assets/files-view-en-light.webp)

| Mode | Display |
|---|---|
| Preview | Renders formatted Markdown. Mermaid code blocks render as diagrams. |
| Source (**Edit** when editable) | Displays the raw text. |
| Split | Available for editable files only. Shows raw text and preview side by side ([Edit a file](edit.md)). |

- Code blocks include a **Copy this code** button.
- Inside the preview, relative links resolve from the file's directory, and `#heading` links scroll within the page.

## Links in documents

Wherever the Console renders Markdown (file previews, session replies, assistant chats, and the document viewer), the following items become clickable links:

| Target | Click behavior |
|---|---|
| External URL | Opens in a new browser tab. |
| Workspace file or folder path (`[text](src/app.ts)` or `` `src/app.ts` ``) | Opens files in the viewer and folders in **Files**. |
| Image file path (`[figure](docs/flow.png)`) | Opens enlarged in the lightbox on screens that support it (session replies and mirror). Ctrl/⌘-click, Shift-click, Alt-click, middle-click, or the right-click menu opens it as a file. |
| `$AF_WORK_DIR/…` in a session reply | Opens that session's temporary work directory. Only existing paths become links. |
| Issue or ticket ID (`#956`, `owner/name#956`, Jira key) | Opens the issue details ([Start from an issue or a ticket](../sessions/from-issues.md#open-from-an-issue-number-in-the-conversation)). |
| `http://127.0.0.1:<port>/…`, `http://localhost:…`, `http://0.0.0.0:…` | Opens that port in a new lightweight preview tab (or subdomain if preview URLs are configured). Ctrl/⌘-click or middle-click opens the browser pane in a new Console tab, or the lightweight preview in a browser tab where panes are unavailable ([See a web app you started](../preview/browser-pane.md)). |

- Right-clicking (or long-pressing, or pressing the Menu key on) a file or folder link opens a non-destructive menu with **Open in pane**, **Open in new pane**, **Show in Files**, and read-only file actions.
- In a file preview, `#956` resolves against the working directory containing the file. This applies only to files under `~/repos/<name>/` whose origin remote is on `github.com` or `bitbucket.org`.
- Loopback URLs with no session listening on the target port appear dimmed, but can still be clicked to open.
- In shared session views, these links are inactive; paths and issue IDs render as plain text.

## View Marp slides

A `.md` file starting with `marp: true` opens as a slide deck. Inside the preview, a **Document** / **Slides** toggle appears.

- Navigate slides using the ◀ ▶ buttons or ←, →, PageUp, PageDown, Space, Home, and End.
- Click ⤢ to enter full-screen presentation mode.

## View diagrams

`.drawio` and `.dio` files, as well as `.xml` files containing `mxfile`, open as diagrams. Use **Diagram** and **Edit** (**Source** for read-only files) at the top to switch between the diagram and XML text.

![architecture.drawio opened as a diagram: the Diagram and Source switch and a 97% zoom at the top, zoom buttons below, and the architecture drawing](../../assets/files-drawio-en-light.webp)

- **Pages**: Multi-page diagrams show `1 / 2` style page indicators in the header. Use the top-left arrows to turn pages.
- **Zoom and pan**: Hold Ctrl (⌘) while scrolling, or pinch with two fingers, to zoom around the pointer. Scroll or drag normally to pan; double-click (or double-tap) to toggle between fit-to-screen and 100%.
- **Theme**: Switching the Console between light and dark themes redraws the diagram at the current page, zoom level, and scroll position.
- **Icons**: AWS, GCP, Azure, Kubernetes, and similar icon sets are fetched once and cached by the Control Plane. In environments with restricted outbound access, icons may fail to load, leaving only shape outlines, colors, and labels.

Diagrams cannot be edited visually on screen (moving shapes or drawing connectors). **Edit** modifies XML text only; use an external editor for visual editing.

## Read PDFs and Office documents

**PDF** files render page by page. The header shows `1 / 12` style page indicators, page navigation arrows, **Zoom in**, **Zoom out**, and **Fit width**. Japanese PDFs without embedded fonts render properly as well.

To search text in a PDF:

1. Click inside the PDF and press Ctrl+F (⌘+F on macOS), or click **Find in PDF** in the toolbar.
2. Enter the search term. All pages are searched, including words wrapped across line breaks.
3. Press Enter for the next match and Shift+Enter for the previous match. Press Esc to close the search bar.

**Word, Excel, and PowerPoint** files (`.docx`, `.xlsx`, `.pptx`, plus `.odt`, `.rtf`, `.epub`, and others) open in a simplified preview that extracts readable text. Formatting, shapes, and embedded images are not preserved; click **Download** at the top to inspect the original layout.

- Opening a document format for the first time may take a few seconds to load.
- Unreadable documents report the specific cause: password protection, file corruption, image-only pages (which require OCR, not supported here), or file size exceeding 40 MB.

## Related

- [See and download files](browse.md): locate and download files
- [Edit a file](edit.md): edit an open file in place
- [Hand a file to a session](send.md): send selected lines with instructions to an agent
