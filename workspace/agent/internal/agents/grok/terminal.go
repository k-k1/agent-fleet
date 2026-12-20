// Package grok implements the Grok Build CLI kind specified in ADR 0153.
package grok

import (
	"crypto/rand"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/grokconfig"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

const (
	Kind = session.KindGrok

	routeEnv          = "AF_GROK_ROUTE"
	defaultModel      = "grok-4.7"
	disableAutoUpdate = "--no-auto-update"
)

var sids = agents.NewSidStore("grok-sid")

// New returns the Grok agent implementation.
func New() agents.Agent { return agentImpl{} }

type agentImpl struct{}

func (agentImpl) Kind() string { return Kind }

func (agentImpl) Caps() agents.Caps {
	return agents.Caps{CanTranscript: true, ManagedDefault: true, MCPClient: agents.TriYes}
}

func (agentImpl) NoHeadlessChat() {}

func (agentImpl) MoveTarget() agents.MoveTargetState { return agents.MoveTargetUnmeasured }

// Home is the supported Grok state and credential root.
func Home() string { return grokconfig.Home() }

func bin() string {
	if p := os.Getenv("AGENT_GROK_BIN"); p != "" {
		return p
	}
	return "grok"
}

func modelID(model string) string {
	if model == "" {
		return defaultModel
	}
	return model
}

func (agentImpl) BuildLaunch(m session.Meta, _ agents.LaunchOpts) (agents.LaunchPlan, error) {
	if !session.DirExists(m.Dir) {
		return agents.LaunchPlan{}, agents.DirGoneErr(m.Dir)
	}
	cwd, err := filepath.Abs(m.CWD())
	if err != nil {
		return agents.LaunchPlan{}, err
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return agents.LaunchPlan{}, err
	}
	home := Home()
	if err := configureTerminal(home, cwd, paths.ConfigExePath()); err != nil {
		return agents.LaunchPlan{}, fmt.Errorf("Grok の起動設定を書き込めません: %w", err)
	}

	slot := session.UUID(m.Dir, m.Name)
	nonce := rand.Text()
	var sid string
	if err := withSlotLock(slot, func() error {
		sid = sids.Read(slot)
		return launches.Write(slot, terminalLaunch{Nonce: nonce})
	}); err != nil {
		return agents.LaunchPlan{}, fmt.Errorf("Grok の起動状態を書き込めません: %w", err)
	}
	program := session.ShellQuote(bin()) + " " + disableAutoUpdate + " --model " + session.ShellQuote(modelID(m.Model))
	if m.Mode == "plan" {
		program += " --permission-mode plan"
	}
	if sid != "" {
		program += " --resume " + session.ShellQuote(sid)
	}
	return agents.LaunchPlan{Program: program, Cwd: cwd,
		Env: append(grokMCPEnv(), "GROK_HOME="+home, "GROK_DISABLE_AUTOUPDATER=1", routeEnv+"="+nonce),
	}, nil
}

func grokMCPEnv() []string {
	env, err := mcpreg.GrokLaunchEnv()
	if err != nil {
		log.Printf("grok: cannot load MCP launch environment: %v", err)
	}
	// The other CLI configurations can point to the same servers and carry
	// credentials in their own format. Use Grok's native entries in this process.
	return append(env, "GROK_CURSOR_MCPS_ENABLED=false", "GROK_CLAUDE_MCPS_ENABLED=false")
}

func (agentImpl) ClearResume(slot string) {
	_ = withSlotLock(slot, func() error {
		launches.Remove(slot)
		sids.Remove(slot)
		return nil
	})
}

func (agentImpl) WireLive(m session.Meta, alive bool) agents.LiveInfo {
	info := agents.LiveInfo{Resumable: alive || session.DirExists(m.Dir)}
	if m.DriverKind() == session.DriverManaged {
		if h, ok := lifecycle.Get(m.Name); ok && alive {
			info.State = h.LiveState()
		}
		return info
	}
	if alive {
		info.State = TerminalLiveState(m)
	}
	return info
}

func (agentImpl) LiveStateTraits() agents.LiveStateTraits {
	return agents.LiveStateTraits{State: TerminalLiveState}
}

// TerminalLiveState reads the hooks shared by the mirror and the interrupt guard.
func TerminalLiveState(m session.Meta) string {
	if m.DriverKind() == session.DriverManaged {
		return ""
	}
	state := terminalHookState(m)
	if state == "working" {
		if modal := (agentImpl{}).PromptModal(m); modal != "" {
			return modal
		}
	}
	return state
}

func terminalHookState(m session.Meta) string {
	slot := session.UUID(m.Dir, m.Name)
	state, known := status.LiveStateKnown(slot)
	if !known || state != "working" {
		return state
	}
	// The old status file can still say working after a stopped pane is relaunched.
	// Ctrl+C would clear the prompt unless a hook marked this launch active.
	launch, ok := launches.Read(slot)
	if !ok {
		return ""
	}
	if !launch.Active {
		return "idle"
	}
	return "working"
}

func (agentImpl) PaneMode(pane string) string {
	tail := agents.PaneTail(pane, 6)
	for _, line := range strings.Split(tail, "\n") {
		if strings.Contains(line, "Shift+Tab:mode") && strings.Contains(line, "Ctrl+x:shortcuts") {
			return "Default"
		}
	}
	// The first prompt on 2.0.21 draws the input box before it draws the shortcuts.
	if strings.Contains(tail, "│ ❯") && strings.Contains(tail, "─╯") && strings.Contains(tail, "[unified]") {
		return "Default"
	}
	return ""
}

func (agentImpl) SendWaitsForComposer() bool { return true }

func (agentImpl) PromptModal(m session.Meta) string {
	return paneModal(tmuxx.CapturePane(session.TmuxName(m.Name)))
}

func paneModal(pane string) string {
	tail := agents.PaneTail(pane, 12)
	if strings.Contains(tail, "A permission rule asks before this action.") && strings.Contains(tail, "Tab:next option") {
		return "permission"
	}
	return ""
}

func (agentImpl) TUIInterrupt(func() bool) agents.TUIInterruptTraits {
	return agents.TUIInterruptCtrlC()
}

func (a agentImpl) GracefulStop(m session.Meta) bool {
	tn := session.TmuxName(m.Name)
	paneID := tmuxx.SessionPaneID(tn)
	if paneID == "" {
		return false
	}
	pane := tmuxx.CapturePaneID(paneID)
	// Enter can answer a permission dialog. Only issue /quit at an idle composer.
	if a.PaneMode(pane) == "" || paneModal(pane) != "" ||
		terminalHookState(m) != "idle" {
		return false
	}
	if err := tmuxx.Cmd("send-keys", "-t", paneID, "C-c").Run(); err != nil {
		return false
	}
	if err := tmuxx.Cmd("send-keys", "-t", paneID, "-l", "/quit").Run(); err != nil {
		return false
	}
	if err := tmuxx.Cmd("send-keys", "-t", paneID, "Enter").Run(); err != nil {
		return !tmuxx.HasSession(tn)
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if !tmuxx.HasSession(tn) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}
