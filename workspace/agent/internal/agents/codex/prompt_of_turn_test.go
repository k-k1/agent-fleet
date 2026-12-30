package codex

import (
	"fmt"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// loggedTurn is the user turn of an input with attachments, built as buildInput sends it and as
// codex 0.180.0 writes it to the rollout (measured: one tag pair of two text items around each
// picture).
func loggedTurn(t *testing.T, prompt string, attachments []string) string {
	t.Helper()
	var content []map[string]string
	pictures := 0
	for _, item := range buildInput(agents.TurnInput{Prompt: prompt, Attachments: attachments}) {
		if item["type"] != "localImage" {
			content = append(content, map[string]string{"type": "input_text", "text": item["text"].(string)})
			continue
		}
		pictures++
		content = append(content,
			map[string]string{"type": "input_text", "text": fmt.Sprintf("<image name=[Image #%d] path=%q>", pictures, item["path"])},
			map[string]string{"type": "input_image", "image_url": "data:image/png;base64,AAAA"},
			map[string]string{"type": "input_text", "text": "</image>"})
	}
	turns, _ := parseRollout([][]byte{wrapItem(t, map[string]any{"type": "message", "role": "user", "content": content})})
	if len(turns) != 1 {
		t.Fatalf("turns %+v", turns)
	}
	return turns[0].Text
}

// What the attachments added comes off and gives the prompt back (#7455), also when the prompt
// itself ends like an attachment: only one input's own tail is taken off.
func TestPromptOfTurnTakesOffTheAttachments(t *testing.T) {
	const plain = "[block]\nbody\n[/block]\n\nWhat is in the picture?"
	for _, prompt := range []string{
		plain,
		plain + "\n\n添付ファイル:\n/w/existing.txt",
		plain + `<image name=[Image #1] path="/w/existing.png"></image>`,
	} {
		for _, attachments := range [][]string{
			{"/p/paste-1.png"},
			{"/p/paste-1.png", "/p/paste-2.jpg"},
			{"/p/paste-1-a.txt"},
			{"/p/paste-1-a.txt", "/p/paste-2.png", "/p/paste-3-b.csv"},
		} {
			logged := loggedTurn(t, prompt, attachments)
			if got, ok := (agentImpl{}).PromptOfTurn(logged, attachments); !ok || got != prompt {
				t.Errorf("%v: the prompt of %q is %q, %v", attachments, logged, got, ok)
			}
		}
	}
}

// A tail these attachments did not add stays: other files, or none at all.
func TestPromptOfTurnLeavesOtherTails(t *testing.T) {
	logged := loggedTurn(t, "look", []string{"/p/paste-1-a.txt", "/p/paste-2.png"})
	for _, attachments := range [][]string{
		nil,
		{""},
		{"/p/paste-9.png"},
		{"/p/paste-2.png", "/p/paste-9-z.txt"},
		{"/p/paste-1-a.txt"},
	} {
		if got, ok := (agentImpl{}).PromptOfTurn(logged, attachments); ok {
			t.Errorf("%v took %q off %q", attachments, got, logged)
		}
	}
}
