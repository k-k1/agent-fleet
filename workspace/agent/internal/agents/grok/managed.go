package grok

import (
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/acp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/managed"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/grokconfig"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var ledger = agents.NewMsgLedger("grok-msgledger")
var handlesMu sync.Mutex
var handles = map[string]*threadHandle{}
var lifecycle = managed.Lifecycle[*threadHandle]{
	Kind: Kind, Name: Kind, Ledger: ledger, Mu: &handlesMu, Handles: &handles,
}

func init() {
	lifecycle.Resume = func(m session.Meta) error {
		_, err := driver{}.Resume(m)
		return err
	}
}

// NewDriver returns the Managed Grok ACP driver.
func NewDriver() agents.Driver { return driver{} }

type driver struct{ agentImpl }

func (driver) Capabilities() agents.Capabilities {
	return agents.Capabilities{
		ProcessModel: "per-session-child",
		Steer:        true, Questions: true, DynamicMode: true,
	}
}

func (driver) Resume(m session.Meta) (agents.ThreadHandle, error) {
	if m.Kind != Kind {
		return nil, errors.New("Grok ドライバーは Grok セッション専用です")
	}
	if !session.DirExists(m.Dir) {
		return nil, agents.DirGoneErr(m.Dir)
	}
	h := lifecycle.GetOrAdd(m.Name, func() *threadHandle { return newThreadHandle(m) })
	if err := h.Start(m); err != nil {
		return nil, err
	}
	agents.DeliverHeld(m.Name, h)
	return h, nil
}

func (driver) LiveHandle(m session.Meta) (agents.ThreadHandle, bool) {
	h, ok := lifecycle.Get(m.Name)
	if !ok {
		return nil, false
	}
	return h, true
}

func (agentImpl) ManagedRuntime() agents.ManagedRuntimeOps {
	return agents.ManagedRuntimeOps{
		Alive: lifecycle.Alive, Busy: lifecycle.Busy, InFlight: lifecycle.InFlight,
		Drop: dropHandle, RemoveLedger: lifecycle.RemoveLedger,
	}
}

func (agentImpl) ManagedLifecycle() agents.ManagedLifecycle {
	return agents.ManagedLifecycle{Reconcile: ReconcileManaged, Abort: AbortManaged, Shutdown: Shutdown}
}

// ReconcileManaged adopts persisted Grok sessions after an Agent restart.
func ReconcileManaged(root string) { lifecycle.Reconcile(root) }

// AbortManaged stops pending Grok operations before shutdown.
func AbortManaged() { lifecycle.Abort() }

// Shutdown stops the managed Grok processes.
func Shutdown() { lifecycle.Shutdown() }

func dropHandle(name string) {
	if h, ok := lifecycle.Take(name); ok {
		h.Detach()
	}
}

type threadHandle struct{ *acp.Handle }

func newThreadHandle(m session.Meta) *threadHandle {
	h := &threadHandle{}
	h.Handle = acp.NewHandle(managedKind, acp.Hooks{
		OnNotify:      h.onNotify,
		Load:          h.load,
		OnPromptUsage: func(_ string, raw json.RawMessage) { recordManagedUsage(m, raw) },
	}, m.Name, m.CWD(), session.UUID(m.Dir, m.Name))
	return h
}

var managedKind = &acp.Kind{
	Name: Kind, StreamState: true, DynamicMode: true,
	NewClient: func(stdin io.Writer, stdout io.Reader) *acp.Client {
		return acp.NewClient(acp.Config{Runtime: Kind, ErrorData: true}, stdin, stdout)
	},
	Command:          managedCommand,
	StopChild:        stopChild,
	ExitRecordWait:   8 * time.Second,
	LoadFailed:       "Grok の会話を読み込めませんでした。別のプロセスで開いている場合は閉じてから再開してください",
	SettingsRejected: "Grok はモデルの稼働中変更に未対応です",
	Ledger:           ledger, Sids: sids,
	ModeID: toACPMode, ModeFromACP: fromACPMode,
	NormalizeMsgID:   agents.NormalizeMsgID,
	PermissionDetail: func(raw json.RawMessage) (string, bool) { return toolInfo(raw), true },
	BeforeSpawn: func(_ session.Meta, _ string) error {
		home := Home()
		return grokconfig.WithLock(home, func() error {
			return grokconfig.EditTOML(filepath.Join(home, "config.toml"), disableUpdater)
		})
	},
}

func managedCommand(h *acp.Handle, settings agents.ThreadSettings) *exec.Cmd {
	args := []string{disableAutoUpdate}
	if settings.Mode == "plan" {
		args = append(args, "--permission-mode", "plan")
	}
	args = append(args, "agent", "--model", modelID(settings.Model), "stdio")
	cmd := exec.Command(bin(), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = agents.WithSessionEnv(append(cliEnv(Home()), grokMCPEnv()...), h.SessionName())
	return cmd
}

func stopChild(cmd *exec.Cmd, stdin io.Closer) {
	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd == nil || cmd.Process == nil {
		return
	}
	// EOF releases the conversation lock. Escalate only if the process has not exited.
	time.AfterFunc(2*time.Second, func() {
		if cmd.Process.Signal(syscall.Signal(0)) != nil {
			return
		}
		if syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) != nil {
			return
		}
		time.AfterFunc(3*time.Second, func() {
			if cmd.Process.Signal(syscall.Signal(0)) == nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
		})
	})
}

func toACPMode(mode string) string {
	switch mode {
	case "plan", "ask":
		return mode
	default:
		return "default"
	}
}

func fromACPMode(mode string) string {
	if mode == "default" {
		return "normal"
	}
	return mode
}

func (h *threadHandle) load(cl *acp.Client, sid string) (json.RawMessage, error) {
	h.Buf().SetLoading(true)
	defer h.Buf().SetLoading(false)
	params := map[string]any{"sessionId": sid, "cwd": h.Dir(), "mcpServers": []any{}}
	const retries = 4
	for attempt := 0; ; attempt++ {
		h.Buf().Reset()
		result, err := cl.Call("session/load", params, 180*time.Second)
		if !heldByAnotherProcess(err) || attempt == retries {
			return result, err
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func heldByAnotherProcess(err error) bool {
	var rpc *acp.RPCError
	if !errors.As(err, &rpc) || rpc.Code != -32600 {
		return false
	}
	var data struct{ Code string }
	return json.Unmarshal(rpc.Data, &data) == nil && data.Code == "held_by_other_process"
}
