package chatx

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Every headless claude goes through chatClaudeCmd (turns, one-shots, the deny-all probe), and
// each can be cut by a stop or a timeout: none of them may be killed mid token refresh.
func TestChatClaudeOutlivesItsContextDuringARefresh(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	script := `#!/bin/sh
sleep 1
echo rotated > "$CLAUDE_CONFIG_DIR/saved"
rmdir "$CLAUDE_CONFIG_DIR/.oauth_refresh.lock"
`
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, ".oauth_refresh.lock"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_ = chatClaudeCmd(ctx).Run()
	if _, err := os.Stat(filepath.Join(dir, "saved")); err != nil {
		t.Fatal("the run was killed before the rotated token was saved")
	}
}
