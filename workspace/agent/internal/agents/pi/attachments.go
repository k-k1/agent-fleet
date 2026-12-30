package pi

import (
	"path/filepath"
	"slices"
	"strings"
)

// attachmentInstruction is FILE_PROMPT_GENERIC in console/src/lib/pastedImages.ts. The Console
// strips that exact wording and the paths after it from the bubble and draws thumbnails and file
// chips, so a different spelling here shows the member raw paths.
const attachmentInstruction = "Look at the following file(s):"

// promptMessage is the text Pi receives for one input. Attached files are named by path and Pi
// opens them with its read tool, so every one of them goes through the same approval card as any
// other tool call; read returns an image as an image block, which reaches the model. The queue
// keeps the member's text and the paths apart, so this is composed only for the wire and for the
// proofs that compare against Pi's history.
func promptMessage(prompt string, attachments []string) string {
	var paths []string
	for _, p := range attachments {
		if strings.TrimSpace(p) != "" {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return prompt
	}
	tail := attachmentInstruction + " " + strings.Join(paths, " ")
	if prompt == "" {
		return tail
	}
	return prompt + " " + tail
}

// PromptOfTurn is agents.AttachmentEcho: the text without the line promptMessage put after the
// prompt. Only a last line of absolute paths counts, so the same words before other text stay.
func (agentImpl) PromptOfTurn(text string) string {
	i := strings.LastIndex(text, attachmentInstruction)
	if i < 0 {
		return text
	}
	paths := strings.Fields(text[i+len(attachmentInstruction):])
	if len(paths) == 0 || slices.ContainsFunc(paths, func(p string) bool { return !filepath.IsAbs(p) }) {
		return text
	}
	return strings.TrimSpace(text[:i])
}
