package sessionx

// A launch that was refused or failed before its meta was published leaves state of its own that
// nothing lists (agents.LaunchDiscarder, #6306): every give-up path must ask the kind to remove it.

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

type launchDiscardRecorder struct {
	agents.Agent
	discarded *[]string
}

func (a launchDiscardRecorder) DiscardUnpublishedLaunch(m session.Meta) error {
	*a.discarded = append(*a.discarded, m.Name)
	return nil
}

// recordLaunchDiscards swaps claude's agent for one that records the discards, and puts a tmux on
// PATH that lists no pane (a slot that is quiet).
func recordLaunchDiscards(t *testing.T) *[]string {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\ncase \"$*\" in *has-session*) exit 1 ;; esac\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	var got []string
	t.Cleanup(agentreg.SwapForTest(session.KindClaude, launchDiscardRecorder{Agent: agentreg.Of(session.KindClaude), discarded: &got}))
	return &got
}

func TestAbandonLaunchDiscardsTheLaunchState(t *testing.T) {
	got := recordLaunchDiscards(t)
	prev := stopUnpublishedLaunch
	stopUnpublishedLaunch = func(session.Meta) error { return nil }
	t.Cleanup(func() { stopUnpublishedLaunch = prev })
	abandonLaunch(session.Meta{Name: "abandon1", Dir: t.TempDir(), Kind: session.KindClaude})
	if len(*got) != 1 || (*got)[0] != "abandon1" {
		t.Fatalf("discarded = %v, want the refused launch", *got)
	}
}

func TestPersistLaunchedMetaDiscardsOnlyWhenTheWriteFails(t *testing.T) {
	got := recordLaunchDiscards(t)
	prev := stopUnpublishedLaunch
	stopUnpublishedLaunch = func(session.Meta) error { return nil }
	t.Cleanup(func() { stopUnpublishedLaunch = prev })
	m := session.Meta{Name: "persist1", Dir: t.TempDir(), Kind: session.KindClaude}
	if err := persistLaunchedMeta(m, func(session.Meta) error { return nil }); err != nil || len(*got) != 0 {
		t.Fatalf("a published launch: err=%v discarded=%v", err, *got)
	}
	if err := persistLaunchedMeta(m, func(session.Meta) error { return errors.New("no space left") }); err == nil {
		t.Fatal("the write failure was swallowed")
	}
	if len(*got) != 1 || (*got)[0] != "persist1" {
		t.Fatalf("discarded = %v, want the unpublished launch", *got)
	}
}

// What a pane that could not be stopped may still be writing to is not ours to delete.
func TestAbandonLaunchKeepsTheLaunchStateOfALiveSlot(t *testing.T) {
	got := recordLaunchDiscards(t)
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\ncase \"$*\" in *has-session*) exit 1 ;; *list-sessions*) printf '%s\\n' \"$AF_TEST_PANE\" ;; esac\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AF_TEST_PANE", session.TmuxName("abandon2"))
	prev := stopUnpublishedLaunch
	stopUnpublishedLaunch = func(session.Meta) error { return errors.New("tmux could not stop the session") }
	t.Cleanup(func() { stopUnpublishedLaunch = prev })
	abandonLaunch(session.Meta{Name: "abandon2", Dir: t.TempDir(), Kind: session.KindClaude})
	if len(*got) != 0 {
		t.Fatalf("discarded = %v under a pane that may be alive", *got)
	}
}

func TestFailedCreateStartDiscardsTheLaunchState(t *testing.T) {
	p := newCreateProbe(t)
	got := recordLaunchDiscards(t)
	t.Cleanup(WaitListBackground)
	w := p.post(map[string]any{"kind": "claude", "dir": p.repo}, "")
	if w.Code == http.StatusCreated {
		t.Fatalf("create = %d, want the probe's launch refusal", w.Code)
	}
	if len(*got) != 1 {
		t.Fatalf("discarded = %v, want the failed launch", *got)
	}
}

func TestFailedRecreateStartDiscardsTheSuccessorsLaunchState(t *testing.T) {
	const name = "recrdisc1"
	recreateRollbackEnv(t, name, false)
	got := recordLaunchDiscards(t)
	stubRecreateLaunch(t, errors.New("no tmux today"))
	if w := callHandler(HandleRecreateSession, http.MethodPost, name, ""); w.Code == http.StatusOK {
		t.Fatalf("recreate = 200, want the launch failure")
	}
	if len(*got) != 1 || (*got)[0] == name {
		t.Fatalf("discarded = %v, want the successor's slot and not the old one", *got)
	}
}
