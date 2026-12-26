package opencode

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// Every tmux call behind a pane's environment has a bound: a start leaves one that hangs behind,
// and it must end some day.
func TestPaneEnvEndsWhenTmuxHangs(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in *list-panes*) echo '1 %0' ;; *) exec sleep 20 ;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := tmuxx.OneShotTimeout
	tmuxx.OneShotTimeout = time.Second
	t.Cleanup(func() { tmuxx.OneShotTimeout = old })
	begun := time.Now()
	if _, ok := paneEnv("slot"); ok {
		t.Error("an environment was read from a tmux that did not answer")
	}
	if d := time.Since(begun); d > 10*time.Second {
		t.Errorf("the read took %v", d)
	}
}
