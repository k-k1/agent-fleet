package pi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"golang.org/x/sys/unix"
)

const (
	piReadyTimeout = 15 * time.Second
	piEOFGrace     = 750 * time.Millisecond
	piTermGrace    = 3 * time.Second
	piReapWait     = 2 * time.Second
)

type conversation struct {
	ID   string `json:"id"`
	File string `json:"file"` // Relative to the native session directory.
}

type runtimeConfig struct {
	Name                string
	Bin                 string
	Dir                 string
	AgentDir            string // Parent for a transient route-specific agent directory.
	SessionDir          string
	Model               string
	Env                 []string
	MemberAPI           *memberAPIKey
	ChatGPT             *chatGPTRegistration
	Resume              *conversation
	NoTools             bool
	ApproveTools        bool
	FleetMCP            bool
	ManagedInstructions bool
}

type piRuntime struct {
	cmd          *exec.Cmd
	rpc          *rpcClient
	conversation conversation
	route        agents.RouteSelection
	authFile     string
	ui           <-chan extensionUIRequest
	uiOverflow   <-chan struct{}
	done         chan struct{}
	waitErr      error // Published by closing done after reaping.
	contextGauge *contextGauge
	modelWindow  int
	skills       []agents.AdvertisedCommand

	stopOnce sync.Once
	stopErr  error
	signalMu sync.Mutex
	exited   bool // Set before Wait releases the process ID.
}

func startRuntime(ctx context.Context, config runtimeConfig, onEvent func(string, json.RawMessage)) (*piRuntime, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, item := range []struct{ label, path string }{
		{"binary", config.Bin}, {"working directory", config.Dir},
		{"agent directory", config.AgentDir}, {"session directory", config.SessionDir},
	} {
		if !filepath.IsAbs(item.path) {
			return nil, fmt.Errorf("pi %s must be absolute", item.label)
		}
	}
	if config.Model == "" || config.Env == nil {
		return nil, errors.New("pi launch requires a model and prepared environment")
	}
	if config.FleetMCP && (!config.ApproveTools || config.NoTools) {
		return nil, errors.New("Pi's Agent Fleet MCP requires tool approvals")
	}
	sessionDir, err := filepath.EvalSymlinks(config.SessionDir)
	if err != nil {
		return nil, fmt.Errorf("resolve pi session directory: %w", err)
	}
	args := []string{"--mode", "rpc", "--no-approve", "--model", config.Model, "--session-dir", sessionDir}
	if config.NoTools {
		args = append(args, "--no-tools")
	}
	if config.Resume != nil {
		file, err := resumeFilename(sessionDir, *config.Resume)
		if err != nil {
			return nil, err
		}
		args = append(args, "--session", file)
	}
	agentDir, env := config.AgentDir, config.Env
	var removeAgentDir func()
	var route agents.RouteSelection
	authFile := ""
	if config.ChatGPT != nil && config.MemberAPI != nil {
		return nil, errors.New("Pi requires exactly one credential source")
	}
	if config.MemberAPI != nil {
		key := *config.MemberAPI
		route, err = key.bind(config.Model, config.Resume != nil)
		if err != nil {
			return nil, err
		}
		env = key.env(config.Env, config.Name)
	}
	if config.ChatGPT != nil {
		route, authFile = config.ChatGPT.bound, config.ChatGPT.authFile
		if route.Route != routes.RouteChatGPTSubscription || route.Connection == "" || !filepath.IsAbs(authFile) {
			return nil, errors.New("Pi requires a bound ChatGPT registration")
		}
		env = agents.WithSessionEnv(piSystemEnv(config.Env), config.Name)
	}
	if config.MemberAPI != nil || config.ChatGPT != nil {
		agentDir, removeAgentDir, err = privatePiAgentDir(agentDir, authFile)
		if err != nil {
			return nil, err
		}
	}
	memoryTool := ""
	if config.FleetMCP {
		env, memoryTool, err = prepareFleetMCP(agentDir, config.Name, config.Env, env)
		if err != nil {
			if removeAgentDir != nil {
				removeAgentDir()
			}
			return nil, fmt.Errorf("configure Pi Agent Fleet MCP: %w", err)
		}
	}
	var readyCommands []string
	if config.ManagedInstructions {
		path, err := installManagedResources(agentDir, memoryTool)
		if err != nil {
			if removeAgentDir != nil {
				removeAgentDir()
			}
			return nil, fmt.Errorf("install Pi instructions and skills: %w", err)
		}
		args = append(args, "-e", path)
		readyCommands = append(readyCommands, instructionsReadyCommand)
	}
	var ui chan extensionUIRequest
	var uiOverflow chan struct{}
	if config.ApproveTools {
		path := filepath.Join(agentDir, "af-approval.ts")
		if err := os.WriteFile(path, approvalExtension, 0600); err != nil {
			if removeAgentDir != nil {
				removeAgentDir()
			}
			return nil, fmt.Errorf("install Pi approval extension: %w", err)
		}
		args = append(args, "-e", path)
		readyCommands = append(readyCommands, approvalReadyCommand)
		ui, uiOverflow = make(chan extensionUIRequest, 32), make(chan struct{})
		forward := onEvent
		overflow := sync.OnceFunc(func() { close(uiOverflow) })
		onEvent = func(kind string, raw json.RawMessage) {
			if kind != "extension_ui_request" {
				if forward != nil {
					forward(kind, raw)
				}
				return
			}
			var req extensionUIRequest
			if json.Unmarshal(raw, &req) != nil {
				overflow()
				return
			}
			select {
			case ui <- req:
			default:
				overflow()
			}
		}
	}
	if err := ctx.Err(); err != nil {
		if removeAgentDir != nil {
			removeAgentDir()
		}
		return nil, err
	}
	// ctx bounds the handshake. A successful child belongs to the session,
	// so cancelling the request that started it must leave the child running.
	cmd := exec.Command(config.Bin, args...)
	cmd.Dir = config.Dir
	cmd.Env = append(append([]string(nil), env...),
		"PI_CODING_AGENT_DIR="+agentDir, "PI_SKIP_VERSION_CHECK=1", "PI_TELEMETRY=0")
	child, err := spawnRuntime(config.Name, cmd, onEvent, removeAgentDir)
	if err != nil {
		if removeAgentDir != nil {
			removeAgentDir()
		}
		return nil, err
	}
	ready, cancel := context.WithTimeout(ctx, piReadyTimeout)
	defer cancel()
	identity, err := child.readIdentity(ready, sessionDir, config.Model)
	if err == nil && config.Resume != nil && identity != *config.Resume {
		err = errors.New("pi resumed a different conversation")
	}
	if err == nil && len(readyCommands) != 0 {
		err = child.checkExtensions(ready, readyCommands)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("start pi runtime: %w", err), child.stop())
	}
	child.conversation = identity
	child.route, child.authFile = route, authFile
	child.ui, child.uiOverflow = ui, uiOverflow
	return child, nil
}

func (c *piRuntime) checkExtensions(ctx context.Context, names []string) error {
	var reply struct {
		Commands []struct{ Name, Source, Description string }
	}
	if err := c.rpc.call(ctx, rpcCommand{Type: "get_commands"}, &reply); err != nil {
		return err
	}
	loaded := make(map[string]bool)
	for _, command := range reply.Commands {
		if command.Source == "extension" {
			loaded[command.Name] = true
		}
		if name, ok := strings.CutPrefix(command.Name, "skill:"); command.Source == "skill" && ok && name != "" {
			c.skills = append(c.skills, agents.AdvertisedCommand{Name: name, Description: command.Description})
		}
	}
	for _, name := range names {
		if !loaded[name] {
			return fmt.Errorf("Pi's extension did not register %s", name)
		}
	}
	return nil
}

func privatePiAgentDir(parent, authFile string) (string, func(), error) {
	dir, err := os.MkdirTemp(parent, "run-")
	if err != nil {
		return "", nil, fmt.Errorf("create pi agent directory: %w", err)
	}
	cleanup := func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("clean up private pi agent directory: %v", err)
		}
	}
	const settings = `{"defaultProjectTrust":"never","enableInstallTelemetry":false}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0600); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("write pi settings: %w", err)
	}
	if authFile != "" {
		if err := os.Symlink(authFile, filepath.Join(dir, "auth.json")); err != nil {
			cleanup()
			return "", nil, fmt.Errorf("link Pi ChatGPT registration: %w", err)
		}
	}
	return dir, cleanup, nil
}

func resumeFilename(dir string, identity conversation) (string, error) {
	if !validConversation(identity) {
		return "", errors.New("invalid pi conversation reference")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	file, err := root.Lstat(identity.File)
	if err != nil {
		return "", fmt.Errorf("pi conversation file is unavailable: %w", err)
	}
	if !file.Mode().IsRegular() {
		return "", errors.New("pi conversation file must be a regular file")
	}
	return filepath.Join(dir, identity.File), nil
}

func validConversation(identity conversation) bool {
	return identity.ID != "" && filepath.IsLocal(identity.File) &&
		filepath.Clean(identity.File) == identity.File && filepath.Ext(identity.File) == ".jsonl"
}

func (c *piRuntime) readIdentity(ctx context.Context, dir, model string) (conversation, error) {
	var reply struct {
		SessionID   string `json:"sessionId"`
		SessionFile string `json:"sessionFile"`
		Model       struct {
			Provider, ID  string
			ContextWindow json.RawMessage
		}
	}
	if err := c.rpc.call(ctx, rpcCommand{Type: "get_state"}, &reply); err != nil {
		return conversation{}, err
	}
	if reply.Model.Provider+"/"+reply.Model.ID != model {
		return conversation{}, errors.New("pi did not select the requested model")
	}
	file, err := filepath.Rel(dir, reply.SessionFile)
	if err != nil || !filepath.IsLocal(file) || filepath.Ext(file) != ".jsonl" || reply.SessionID == "" {
		return conversation{}, errors.New("pi returned an invalid conversation identity")
	}
	_ = json.Unmarshal(reply.Model.ContextWindow, &c.modelWindow)
	return conversation{ID: reply.SessionID, File: file}, nil
}

func spawnRuntime(name string, cmd *exec.Cmd, onEvent func(string, json.RawMessage), cleanup func()) (*piRuntime, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// Keep the reader separate from exec.Cmd so Wait cannot close it while
	// the RPC client is draining the child's last frames.
	stdout, childOut, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	cmd.Stdout = childOut
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}

	child := &piRuntime{cmd: cmd, done: make(chan struct{})}
	started := make(chan error, 1)
	go func() {
		// Linux delivers Pdeathsig when the thread that called Start exits.
		runtime.LockOSThread()
		release := agents.TrackManagedChild(name, child.done)
		defer release()
		err := cmd.Start()
		// The process now owns its environment. Drop the launch credentials
		// before publishing the command to the session.
		cmd.Env = nil
		_ = childOut.Close()
		started <- err
		if err != nil {
			_ = stdin.Close()
			_ = stdout.Close()
			close(child.done)
			return
		}
		child.wait(cleanup)
	}()
	if err := <-started; err != nil {
		return nil, fmt.Errorf("launch pi: %w", err)
	}
	child.rpc = newRPCClient(stdin, stdout, onEvent)
	return child, nil
}

func (c *piRuntime) wait(cleanup func()) {
	pid := c.cmd.Process.Pid
	var info unix.Siginfo
	var err error
	for {
		err = unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if err != unix.EINTR {
			break
		}
	}
	c.signalMu.Lock()
	c.exited = true
	if err == nil {
		// While the leader is unreaped, its group number still belongs to
		// us. Clear any surviving group members before releasing that ID.
		_ = unix.Kill(-pid, unix.SIGKILL)
	}
	c.signalMu.Unlock()
	c.waitErr = c.cmd.Wait()
	if cleanup != nil {
		cleanup()
	}
	close(c.done)
}

func (c *piRuntime) signal(sig unix.Signal) {
	c.signalMu.Lock()
	defer c.signalMu.Unlock()
	if !c.exited {
		_ = unix.Kill(-c.cmd.Process.Pid, sig)
	}
}

func (c *piRuntime) interrupt(ctx context.Context) error {
	if err := c.rpc.call(ctx, rpcCommand{Type: "abort"}, nil); err != nil {
		return errors.Join(err, c.stop())
	}
	return nil
}

// stop asks pi to dispose of the session on EOF before escalating signals.
func (c *piRuntime) stop() error {
	c.stopOnce.Do(func() {
		defer c.rpc.close()
		_ = c.rpc.stdin.Close()
		if waitForProcess(c.done, piEOFGrace) {
			return
		}
		c.signal(unix.SIGTERM)
		if waitForProcess(c.done, piTermGrace) {
			return
		}
		c.signal(unix.SIGKILL)
		if !waitForProcess(c.done, piReapWait) {
			c.stopErr = errors.New("pi process did not exit after SIGKILL")
		}
	})
	return c.stopErr
}

func waitForProcess(done <-chan struct{}, timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}
