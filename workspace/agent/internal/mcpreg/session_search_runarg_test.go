package mcpreg

import "testing"

// Past-session search reaches the session-side server only through --session-search (ADR 0110
// decision 6). The preference defaults on in uiprefs, but an unwired hook here still reads off.
func TestSessionSearchRunArg(t *testing.T) {
	old := SessionSearchEnabled
	t.Cleanup(func() { SessionSearchEnabled = old })

	for _, c := range []struct {
		name string
		hook func() bool
		want bool
	}{
		{"no hook", nil, false},
		{"off", func() bool { return false }, false},
		{"on", func() bool { return true }, true},
	} {
		SessionSearchEnabled = c.hook
		args, _ := BuiltinRunArgs(BuiltinAF)
		if contains(args, "--session-search") != c.want {
			t.Errorf("%s: args = %v", c.name, args)
		}
	}
	SessionSearchEnabled = func() bool { return true }
	if args, _ := BuiltinRunArgs(BuiltinPagerDuty); contains(args, "--session-search") {
		t.Fatalf("a non-af builtin took the flag: %v", args)
	}
}

// AF memory (ADR 0108) reaches the session-side server only through --agent-memory, and an
// unwired hook reads off like the preference's own default.
func TestAgentMemoryRunArg(t *testing.T) {
	old := AgentMemoryEnabled
	t.Cleanup(func() { AgentMemoryEnabled = old })
	for _, c := range []struct {
		name string
		hook func() bool
		want bool
	}{
		{"no hook", nil, false},
		{"off", func() bool { return false }, false},
		{"on", func() bool { return true }, true},
	} {
		AgentMemoryEnabled = c.hook
		args, _ := BuiltinRunArgs(BuiltinAF)
		if contains(args, "--agent-memory") != c.want {
			t.Errorf("%s: args = %v", c.name, args)
		}
	}
	AgentMemoryEnabled = func() bool { return true }
	if args, _ := BuiltinRunArgs(BuiltinPagerDuty); contains(args, "--agent-memory") {
		t.Fatalf("a non-af builtin took the flag: %v", args)
	}
}
