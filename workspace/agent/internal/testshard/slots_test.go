package testshard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSlotsAreSharedAndComeBack(t *testing.T) {
	dir := t.TempDir()
	a, b := &slots{dir}, &slots{dir} // two runs
	var held []func()
	for i := range hostSlots {
		s := a
		if i%2 == 1 {
			s = b
		}
		r := s.try()
		if r == nil {
			t.Fatalf("slot %d of %d refused", i+1, hostSlots)
		}
		held = append(held, r)
	}
	if a.try() != nil || b.try() != nil {
		t.Fatal("more slots than hostSlots")
	}
	held[1]()
	r := a.try()
	if r == nil {
		t.Fatal("a slot given back is not free")
	}
	r()
	held[0]()
	held[2]()
}

func TestWhichRunsShareSlots(t *testing.T) {
	if hostSlotsFor("", "", "") == nil {
		t.Error("a plain local run does not share")
	}
	if hostSlotsFor("", "4", "") != nil {
		t.Error("a chosen count is limited")
	}
	if hostSlotsFor("", "", "true") != nil {
		t.Error("CI is limited")
	}
	for _, s := range []*slots{nil, {"/nonexistent/dir"}} {
		for range hostSlots + 2 {
			if s.try() == nil {
				t.Fatalf("%v: refused without usable slots", s)
			}
		}
	}
}

// slotRun runs the probes in the given mode as a plain local run, with taken slots held by others.
func slotRun(t *testing.T, mode string, taken int) (out, log string, code int) {
	t.Helper()
	s := &slots{t.TempDir()}
	for range taken {
		r := s.try()
		if r == nil {
			t.Fatal("no slot")
		}
		defer r()
	}
	file := filepath.Join(t.TempDir(), "log")
	cmd := shardProbeCmd(mode)
	cmd.Env = append(cmd.Env, shardsEnv+"=4", slotsDirEnv+"="+s.dir, shardProbePidsEnv+"="+file)
	b, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	l, _ := os.ReadFile(file)
	return string(b), string(l), code
}

func TestARunWithoutAFreeSlotGoesOnAlone(t *testing.T) {
	out, log, code := slotRun(t, "alone", hostSlots)
	if want := strings.Repeat("start\nend\n", len(shardProbes)); code != 0 || log != want {
		t.Errorf("exit %d, the children ran as %q, want one after another\n%s", code, log, out)
	}
}

func TestARunWithAFreeSlotRunsTwoAtOnce(t *testing.T) {
	if out, _, code := slotRun(t, "together", hostSlots-1); code != 0 {
		t.Errorf("exit %d\n%s", code, out)
	}
}
