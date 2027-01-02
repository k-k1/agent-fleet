package chatx

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Both ways a claude chat turn is run, new and resumed, name exactly the built-in tools a chat has.
func TestAClaudeChatHasOnlyTheListedTools(t *testing.T) {
	denyAllEnv(t)
	bin := t.TempDir()
	argv := filepath.Join(bin, "argv")
	script := "#!/bin/sh\ncat >/dev/null\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done >>'" + argv + "'\n" +
		`echo '{"type":"result","result":"ok","session_id":"s1"}'` + "\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	want := "Read,Glob,Grep,WebFetch,WebSearch,ToolSearch,ListMcpResourcesTool,ReadMcpResourceTool,ReadMcpResourceDirTool,McpTaskCheck"
	c := &ChatConversation{}
	for name, turn := range map[string]func() error{
		"send": func() error { _, err := (ClaudeChat{}).Send(context.Background(), c, "hi"); return err },
		"stream": func() error {
			_, _, err := (ClaudeChat{}).SendStream(context.Background(), c, "hi", func(ChatStreamEvent) {})
			return err
		},
	} {
		for _, session := range []string{"", "s1"} {
			_ = os.Remove(argv)
			c.ClaudeSessionID = session
			if err := turn(); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			raw, err := os.ReadFile(argv)
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
			if !hasFlagValue(args, "--tools", want) {
				t.Errorf("%s resume=%v: %q", name, session != "", args)
			}
			// This conversation has no server attached.
			if !slices.Contains(args, "--strict-mcp-config") || !hasFlagValue(args, "--mcp-config", claudeEmptyMCPConfig) {
				t.Errorf("%s resume=%v: servers nobody attached are not kept out: %q", name, session != "", args)
			}
			if !slices.Contains(args, "--no-chrome") {
				t.Errorf("%s resume=%v: the browser tools are not kept out: %q", name, session != "", args)
			}
		}
	}
}
