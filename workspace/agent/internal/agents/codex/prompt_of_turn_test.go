package codex

import (
	"fmt"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// The logged turn of an input with attachments, built as buildInput sends it and as codex 0.180.0
// writes it to the rollout (measured: one tag pair of two text items around each picture), must
// give the prompt back (#7455).
func TestPromptOfTurnTakesOffTheAttachments(t *testing.T) {
	const prompt = "[block]\nbody\n[/block]\n\nWhat is in the picture?"
	for _, c := range []struct {
		name        string
		attachments []string
	}{
		{"one picture", []string{"/p/paste-1.png"}},
		{"two pictures", []string{"/p/paste-1.png", "/p/paste-2.jpg"}},
		{"a file", []string{"/p/paste-1-a.txt"}},
		{"files and pictures", []string{"/p/paste-1-a.txt", "/p/paste-2.png", "/p/paste-3-b.csv"}},
		{"nothing", nil},
	} {
		var content []map[string]string
		pictures := 0
		for _, item := range buildInput(agents.TurnInput{Prompt: prompt, Attachments: c.attachments}) {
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
			t.Fatalf("%s: turns %+v", c.name, turns)
		}
		if got := (agentImpl{}).PromptOfTurn(turns[0].Text); got != prompt {
			t.Errorf("%s: the prompt of %q is %q", c.name, turns[0].Text, got)
		}
	}
}

// Only a tail is taken off: the same marks before other words are the member's.
func TestPromptOfTurnKeepsWhatIsNotATail(t *testing.T) {
	for _, text := range []string{
		`why does <image name=[Image #1] path="/p/a.png"></image> show up?`,
		"the heading is\n\n添付ファイル:\n/p/a.txt\nand then more",
		"see\n\n添付ファイル:\nnot a path",
		"<image>a</image>",
	} {
		if got := (agentImpl{}).PromptOfTurn(text); got != text {
			t.Errorf("%q became %q", text, got)
		}
	}
}
