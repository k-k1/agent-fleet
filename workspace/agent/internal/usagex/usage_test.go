package usagex

import "testing"

func TestContextWindowGuess(t *testing.T) {
	cases := []struct {
		model string
		used  int
		want  int
	}{
		// Default 1M. Unknown future models land here too, so a missing entry is never
		// misread as 200k.
		{"claude-fable-5", 0, 1_000_000},
		{"claude-opus-4-8", 0, 1_000_000},
		{"claude-opus-4-6", 0, 1_000_000},
		{"claude-sonnet-4-6", 0, 1_000_000},
		{"claude-opus-5", 0, 1_000_000},
		{"claude-sonnet-5", 0, 1_000_000},
		{"anthropic/claude-sonnet-5", 0, 1_000_000}, // provider-prefixed, as opencode reports it
		{"claude-opus-9", 0, 1_000_000},             // unknown future model
		{"claude-haiku-5-5", 0, 1_000_000},          // the haiku line is 1M from 5.5 on
		{"claude-haiku-5.5", 0, 1_000_000},          // dotted spelling (copilot)
		{"anthropic/claude-haiku-5-5", 0, 1_000_000},
		{"us.anthropic.claude-haiku-5-5", 0, 1_000_000}, // Bedrock
		{"claude-haiku-5-5@default", 0, 1_000_000},      // Vertex
		{"claude-haiku-6", 0, 1_000_000},                // future haiku
		// The 200k exceptions. Do not mistake the generation number "4-5" for "5".
		{"claude-opus-4-5", 0, 200_000},
		{"claude-sonnet-4-5-20250929", 0, 200_000},
		{"claude-opus-4-1", 0, 200_000},
		{"claude-opus-4-20250514", 0, 200_000}, // dated id
		{"claude-3-5-sonnet-20241022", 0, 200_000},
		{"claude-3-7-sonnet", 0, 200_000},
		{"claude-haiku-4-5-20251001", 0, 200_000},
		{"claude-haiku-4-5", 0, 200_000},
		{"claude-haiku-4.5", 0, 200_000},
		{"claude-haiku-4", 0, 200_000},
		{"anthropic/claude-haiku-4-5", 0, 200_000},
		{"us.anthropic.claude-haiku-4-5-20251001-v1:0", 0, 200_000},
		{"claude-haiku-4-5@20251001", 0, 200_000},
		{"claude-3-haiku-20240307", 0, 200_000},
		{"claude-3-5-haiku-20241022", 0, 200_000},
		{"claude-haiku-3-5", 0, 200_000},
		{"haiku", 0, 200_000}, // bare alias: no generation to read, so the cautious 200k
		// gpt-5.x, plus non-Claude models of unknown provenance (widened once the
		// observed usage exceeds it).
		{"gpt-5.1-codex", 0, 272_000},
		{"some-unknown-model", 0, 200_000},
		{"some-unknown-model", 250_000, 1_000_000},
	}
	for _, c := range cases {
		if got := WindowGuess(c.model, c.used); got != c.want {
			t.Errorf("guess(%q, %d) = %d, want %d", c.model, c.used, got, c.want)
		}
	}
}

func TestCompactAwareWindow(t *testing.T) {
	cases := []struct {
		native, compactAt, used, want int
	}{
		{1_000_000, 400_000, 0, 400_000},
		{1_000_000, 400_000, 400_000, 400_000},
		{1_000_000, 400_000, 400_001, 1_000_000}, // did not compact at 400K: grow to the native window
		{1_000_000, 1_000_000, 10, 1_000_000},    // the lowered window switched off
		{1_000_000, 2_000_000, 10, 1_000_000},    // never above the model's own window
		{1_000_000, 0, 10, 1_000_000},            // unknown
		{200_000, 400_000, 10, 200_000},          // a 200k model is not lowered
	}
	for _, c := range cases {
		if got := CompactAwareWindow(c.native, c.compactAt, c.used); got != c.want {
			t.Errorf("CompactAwareWindow(%d, %d, %d) = %d, want %d", c.native, c.compactAt, c.used, got, c.want)
		}
	}
}
