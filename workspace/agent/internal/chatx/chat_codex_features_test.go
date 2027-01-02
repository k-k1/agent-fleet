package chatx

import (
	"slices"
	"testing"
)

// A codex chat switches the features off as global flags, ahead of exec.
func TestCodexChatArgsDisableFeatures(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	args := codexChatBaseArgs()
	exec := slices.Index(args, "exec")
	for _, f := range []string{"apps", "plugins", "multi_agent", "image_generation"} {
		i := slices.Index(args, f)
		if i < 1 || i > exec || args[i-1] != "--disable" {
			t.Errorf("%s is not disabled: %v", f, args)
		}
	}
}
