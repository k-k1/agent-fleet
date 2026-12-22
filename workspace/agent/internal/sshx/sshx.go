// Package sshx is the Workspace Agent's end of the Workspace SSH preview (ADR 0152): one
// WebSocket stream per SSH connection, wired to a private `sshd -i` that speaks to the stream
// on its standard input and output. Nothing here listens on a port.
//
// The Control Plane is the only caller and has already decided who may connect; this package
// decides nothing about the member. It authenticates the SSH client with the public keys in
// its own authorized_keys file and starts the remote process as the Agent's own user.
//
// The preview runs with the ordinary Workspace UID, on synthetic data only. Until the OS
// boundary the ADR requires exists, the SSH session can read everything that user can,
// including the Agent's own state.
package sshx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/sys/unix"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
)

const (
	// pingEvery and pongWait keep an idle stream alive through the ingress (its idle timeout is
	// 60 s) and end one whose peer has gone. Transport keepalives say nothing about the member
	// still being authorized; that is the Control Plane's lease.
	pingEvery = 20 * time.Second
	pongWait  = 60 * time.Second
	// drainWait is how long output is still read after sshd has exited.
	drainWait = 2 * time.Second

	// defaultMaxStreams bounds concurrent SSH connections to one Workspace. The clients measured
	// in ADR 0152 held at most two.
	defaultMaxStreams = 8
)

// Config is what the endpoint needs from its environment.
type Config struct {
	// Enabled is the Workspace-side switch (AF_WS_SSH=1). The Control Plane's own flags and the
	// tenant opt-in decide who is admitted; this one decides whether an SSH server may run here.
	Enabled bool
	// SSHD and SFTPServer are the OpenSSH server binaries; empty means the Debian locations.
	SSHD       string
	SFTPServer string
	// SSHKeygen is ssh-keygen by absolute path: the Agent's PATH starts with a directory the
	// Workspace's user can write to.
	SSHKeygen string
	// StateDir holds the host key, the generated sshd_config and the per-connection key files. It has to be
	// on storage that survives a Workspace restart: a host key that changes on restart makes
	// every client refuse the host.
	StateDir string
	// MaxStreams bounds concurrent connections; zero means defaultMaxStreams.
	MaxStreams int
	// Tenant, Deployment and ConsoleURL are what a login shell shows (workspace/shell-identity.sh).
	// sshd builds a session's environment from scratch, so they reach it only through SetEnv.
	Tenant, Deployment, ConsoleURL string
}

// ConfigFromEnv reads the Agent's environment.
func ConfigFromEnv() Config {
	cfg := Config{
		Enabled:    os.Getenv("AF_WS_SSH") == "1",
		SSHD:       os.Getenv("AF_WS_SSHD"),
		SFTPServer: os.Getenv("AF_WS_SFTP_SERVER"),
		StateDir:   os.Getenv("AF_WS_SSH_DIR"),
		Tenant:     os.Getenv("AF_WS_TENANT"),
		Deployment: os.Getenv("AF_WS_DEPLOYMENT"),
		ConsoleURL: os.Getenv("AF_WS_CONSOLE_URL"),
	}
	if cfg.StateDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			cfg.StateDir = filepath.Join(home, ".config", "agent-fleet", "ssh")
		}
	}
	return cfg
}

// Server is the endpoint. Its zero value is not usable; call New.
type Server struct {
	cfg      Config
	upgrader websocket.Upgrader

	setupMu sync.Mutex
	ready   bool

	mu      sync.Mutex
	streams map[uint64]*stream
	nextID  atomic.Uint64
	nonces  nonceCache
	// draining is set when the Agent is told to stop: nothing new is admitted from then on.
	draining atomic.Bool

	pingEvery, pongWait time.Duration

	// testAfterAdmit runs between a stream's admission and its registration. Tests only.
	testAfterAdmit func()
	// testAfterKey runs in the identity answer after the host key is read. Tests only.
	testAfterKey func()
}

// New returns a Server for cfg.
func New(cfg Config) *Server {
	if cfg.SSHD == "" {
		cfg.SSHD = "/usr/sbin/sshd"
	}
	if cfg.SSHKeygen == "" {
		cfg.SSHKeygen = "/usr/bin/ssh-keygen"
	}
	if cfg.SFTPServer == "" {
		cfg.SFTPServer = "/usr/lib/openssh/sftp-server"
	}
	if cfg.MaxStreams <= 0 {
		cfg.MaxStreams = defaultMaxStreams
	}
	return &Server{
		cfg:      cfg,
		upgrader: websocket.Upgrader{ReadBufferSize: 32 << 10, WriteBufferSize: 32 << 10},
		streams:  map[uint64]*stream{},

		pingEvery: pingEvery,
		pongWait:  pongWait,
	}
}

var (
	defaultOnce   sync.Once
	defaultServer *Server
)

func fromEnv() *Server {
	defaultOnce.Do(func() { defaultServer = New(ConfigFromEnv()) })
	return defaultServer
}

// Drain stops admitting streams and ends the open ones. The Agent calls it when it is told to
// stop (SIGTERM, which every way of stopping a Workspace sends first), so admission closes by
// the Agent's own hand whichever path the Control Plane's stop took.
func Drain() { fromEnv().Drain() }

// Drain: see the package function.
//
// The flag is set under the lock a stream registers under, so a stream either registered before
// and is in the list that is closed here, or finds the flag set when it tries to register.
func (s *Server) Drain() {
	s.mu.Lock()
	s.draining.Store(true)
	s.mu.Unlock()
	s.CloseAll()
}

// Handle serves GET /ws/ssh with the environment's configuration.
func Handle(w http.ResponseWriter, r *http.Request) { fromEnv().Handle(w, r) }

// Prepare creates the host key and configuration when SSH is enabled, so they exist from the
// Agent's start and not from the first connection.
func Prepare() {
	if s := fromEnv(); s.cfg.Enabled {
		if err := s.setup(); err != nil {
			log.Printf("sshx: setup: %v", err)
		}
	}
}

// HandleIdentity serves GET /ssh/identity with the environment's configuration.
func HandleIdentity(w http.ResponseWriter, r *http.Request) { fromEnv().HandleIdentity(w, r) }

// HandleIdentity tells the Control Plane which Agent process it is talking to and which host key
// the Workspace presents. Neither is secret. It creates the host key when there is none yet, so
// the Control Plane can record it before the first connection.
func (s *Server) HandleIdentity(w http.ResponseWriter, _ *http.Request) {
	if !s.cfg.Enabled {
		httpx.WriteErr(w, http.StatusNotFound, "ssh_disabled", "Workspace SSH is not enabled on this Workspace")
		return
	}
	if s.draining.Load() {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "ssh_draining", "this Workspace is stopping")
		return
	}
	pub, err := s.hostPublicKey()
	if err != nil {
		log.Printf("sshx: identity: %v", err)
		httpx.WriteErr(w, http.StatusServiceUnavailable, "ssh_unavailable", "the SSH server could not be prepared")
		return
	}
	if s.testAfterKey != nil {
		s.testAfterKey()
	}
	// Preparing may have taken a while: an answer that says "this is the current Agent" must not
	// go out after the Agent was told to stop.
	if s.draining.Load() {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "ssh_draining", "this Workspace is stopping")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, identity{BootID: bootID, HostKey: pub, Incarnation: os.Getenv(EnvIncarnation)})
}

// identity is what the Control Plane learns about this Agent process before it signs a stream.
// Incarnation is the one the Workspace was started with: the Control Plane compares it with
// the one it issued and refuses when they differ.
type identity struct {
	BootID      string `json:"bootId"`
	HostKey     string `json:"hostKey"`
	Incarnation string `json:"incarnation"`
}

type stream struct {
	cancel context.CancelFunc
}

// waitExited blocks until pid has exited and leaves it unreaped. A variable so that tests can
// have waitid refused, as a sandbox may.
var waitExited = func(pid int) error {
	var info unix.Siginfo
	for {
		if err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil); err != unix.EINTR {
			return err
		}
	}
}

// reap is the only place that signals sshd's process group or reaps sshd, in that order: the
// group id is sure to be ours only while the leader is unreaped. Ending a stream therefore kills
// sshd alone and lets this sweep the group. Without waitid the group is left alone, and the error
// is returned for the caller to log once nothing waits on it.
func reap(cmd *exec.Cmd) error {
	err := waitExited(cmd.Process.Pid)
	if err == nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if werr := cmd.Wait(); werr != nil {
		// A non-zero exit is how sshd ends a refused login; anything else is the wait itself failing.
		var exit *exec.ExitError
		if !errors.As(werr, &exit) && err == nil {
			err = werr
		}
	}
	return err
}

// waitidUsable reports whether this host lets the Agent call waitid: asked about the Agent's own
// pid, never its child, a working waitid answers ECHILD at once and a sandbox that refuses it does
// not. The flags are the ones reap and Go's cmd.Wait use, since a filter may treat them apart.
// Without waitid sshd could not be reaped. A variable for tests.
var waitidUsable = func() bool {
	var info unix.Siginfo
	for {
		if err := unix.Waitid(unix.P_PID, os.Getpid(), &info, unix.WEXITED|unix.WNOWAIT, nil); err != unix.EINTR {
			return err == unix.ECHILD
		}
	}
}

// pipes are the three pipes of one sshd. They are ours rather than exec's: Wait closes its own
// stdout pipe with output still unread, and waits for whoever else holds its stderr.
type pipes struct {
	stdin, stdout, stderr *os.File // our ends
	child                 [3]*os.File
}

func newPipes() (p *pipes, err error) {
	p = &pipes{}
	for i := range p.child {
		r, w, perr := os.Pipe()
		if perr != nil {
			p.close()
			return nil, perr
		}
		switch i {
		case 0:
			p.child[i], p.stdin = r, w
		case 1:
			p.stdout, p.child[i] = r, w
		case 2:
			p.stderr, p.child[i] = r, w
		}
	}
	return p, nil
}

// closeChild drops our copies of sshd's ends, which would otherwise keep EOF away.
func (p *pipes) closeChild() {
	for _, f := range p.child {
		if f != nil {
			_ = f.Close()
		}
	}
}

func (p *pipes) close() {
	p.closeChild()
	for _, f := range []*os.File{p.stdin, p.stdout, p.stderr} {
		if f != nil {
			_ = f.Close()
		}
	}
}

// Active reports how many SSH connections are open.
func (s *Server) Active() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.streams)
}

// CloseAll ends every open connection, killing the sshd of each. Revocation and Workspace stop
// call it; processes the SSH sessions detached from sshd are not reached by it.
func (s *Server) CloseAll() {
	s.mu.Lock()
	all := make([]*stream, 0, len(s.streams))
	for _, st := range s.streams {
		all = append(all, st)
	}
	s.mu.Unlock()
	for _, st := range all {
		st.cancel()
	}
}

// Handle bridges one WebSocket to one `sshd -i`.
func (s *Server) Handle(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Enabled {
		httpx.WriteErr(w, http.StatusNotFound, "ssh_disabled", "Workspace SSH is not enabled on this Workspace")
		return
	}
	if s.draining.Load() {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "ssh_draining", "this Workspace is stopping")
		return
	}
	claims, status, err := s.admit(r, time.Now())
	if err != nil {
		log.Printf("sshx: refused a stream: %v", err)
		code := "ssh_refused"
		if status == http.StatusServiceUnavailable {
			code = "ssh_unavailable"
		}
		httpx.WriteErr(w, status, code, err.Error())
		return
	}
	id := s.nextID.Add(1)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// Counted before anything is allocated, so a refusal costs nothing and is a plain HTTP status.
	if s.testAfterAdmit != nil {
		s.testAfterAdmit()
	}
	s.mu.Lock()
	if s.draining.Load() {
		s.mu.Unlock()
		httpx.WriteErr(w, http.StatusServiceUnavailable, "ssh_draining", "this Workspace is stopping")
		return
	}
	if len(s.streams) >= s.cfg.MaxStreams {
		s.mu.Unlock()
		httpx.WriteErr(w, http.StatusServiceUnavailable, "ssh_busy", "too many SSH connections to this Workspace")
		return
	}
	s.streams[id] = &stream{cancel: cancel}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.streams, id)
		s.mu.Unlock()
	}()

	// After the slot is held, so a CloseAll during a slow first setup still reaches this stream.
	if err := s.setup(); err != nil {
		log.Printf("sshx: setup: %v", err)
		httpx.WriteErr(w, http.StatusServiceUnavailable, "ssh_unavailable", "the SSH server could not be prepared")
		return
	}
	keyFile, removeKey, err := s.writeKeyFile(claims.Key)
	if err != nil {
		log.Printf("sshx: key file: %v", err)
		httpx.WriteErr(w, http.StatusServiceUnavailable, "ssh_unavailable", "the SSH server could not be prepared")
		return
	}
	defer removeKey()
	p, err := newPipes()
	if err != nil {
		log.Printf("sshx: pipes: %v", err)
		httpx.WriteErr(w, http.StatusServiceUnavailable, "ssh_unavailable", "the SSH server could not be prepared")
		return
	}
	defer p.close()

	// A command-line option wins over the file, which refuses every key on its own.
	cmd := exec.Command(s.cfg.SSHD, "-i", "-f", s.configPath(), "-o", "AuthorizedKeysFile="+keyFile)
	// The session's environment is sshd's own, built from scratch, so none of the Agent's
	// (AGENT_TOKEN above all) reaches it; sshd itself needs only these.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "LANG=" + os.Getenv("LANG")}
	// A process group so the kill reaches sshd's children (the privilege-separation monitor and
	// the session); Pdeathsig so an Agent that dies takes its sshd processes with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = p.child[0], p.child[1], p.child[2]

	// Preparing may have stalled: the signature has to be valid still, and the stream not closed.
	if time.Now().Unix() >= claims.Expires || ctx.Err() != nil {
		httpx.WriteErr(w, http.StatusForbidden, "ssh_refused", "expired while the connection was being prepared")
		return
	}
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // the upgrader has answered
	}
	defer conn.Close()
	started := time.Now()
	// Pdeathsig fires when the thread that started sshd ends, not when the Agent does. The thread
	// is held for as long as sshd runs: handed back to the scheduler it could be discarded by a
	// goroutine locked to it elsewhere in the Agent, and sshd would die with a live connection.
	startErr := make(chan error, 1)
	waited := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			startErr <- err
			return
		}
		p.closeChild()
		startErr <- nil
		err := reap(cmd)
		// A process that left sshd's group may still hold a pipe, so EOF is not waited for forever.
		_ = p.stdout.SetReadDeadline(time.Now().Add(drainWait))
		_ = p.stderr.SetReadDeadline(time.Now().Add(drainWait))
		close(waited)
		if err != nil {
			log.Printf("sshx: reaping sshd: %v; its process group may not have been swept", err)
		}
	}()
	if err := <-startErr; err != nil {
		log.Printf("sshx: start sshd: %v", err)
		_ = conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseInternalServerErr, "ssh unavailable"), time.Now().Add(time.Second))
		return
	}
	stdin, stdout := p.stdin, p.stdout

	logged := make(chan struct{})
	go func() {
		defer close(logged)
		_, _ = io.Copy(&logWriter{prefix: fmt.Sprintf("sshx: sshd[%d]: ", id)}, p.stderr)
	}()
	// Safe beside reap's Wait: the handle knows whether the process has been waited for.
	kill := func() { _ = cmd.Process.Kill() }
	defer func() {
		kill()
		<-waited
		// Bounded: a stalled log must not hold the stream's slot and key file.
		select {
		case <-logged:
		case <-time.After(drainWait):
		}
	}()

	var writeMu sync.Mutex
	write := func(mt int, data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteMessage(mt, data)
	}

	// Closing must not wait for the loops below: one may be blocked writing to sshd and another on
	// the socket, and a read deadline fires in neither case.
	var lastSeen atomic.Int64
	seen := func() { lastSeen.Store(int64(time.Since(started))) }
	seen()
	go func() {
		idle := time.NewTimer(s.pongWait)
		defer idle.Stop()
		silent := false
	wait:
		for {
			select {
			case <-ctx.Done():
				break wait
			case <-idle.C:
				// The deadline moves with the last response, so the timer is re-aimed at it.
				if rest := s.pongWait - (time.Since(started) - time.Duration(lastSeen.Load())); rest > 0 {
					idle.Reset(rest)
					continue
				}
				silent = true
				cancel()
				break wait
			}
		}
		_ = conn.Close()
		kill()
		if silent {
			log.Printf("sshx: stream %d: no response from the peer", id)
		}
	}()

	// sshd -> WebSocket. End of output means sshd is done with this connection.
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := stdout.Read(buf)
			if n > 0 {
				if werr := write(websocket.BinaryMessage, buf[:n]); werr != nil {
					cancel()
					return
				}
			}
			if err != nil {
				// ErrClosed is the pipe closed as the handler returns.
				if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) && !errors.Is(err, os.ErrDeadlineExceeded) {
					log.Printf("sshx: read sshd: %v", err)
				}
				_ = write(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "ssh closed"))
				cancel()
				return
			}
		}
	}()

	// WebSocket -> sshd.
	conn.SetReadLimit(1 << 20)
	conn.SetPongHandler(func(string) error { seen(); return nil })
	go func() {
		defer cancel()
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			seen()
			if mt != websocket.BinaryMessage {
				continue
			}
			if _, err := stdin.Write(data); err != nil {
				return
			}
		}
	}()

	tick := time.NewTicker(s.pingEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = stdin.Close()
			return
		case <-tick.C:
			if err := write(websocket.PingMessage, nil); err != nil {
				cancel() // closes the socket and kills sshd at once, ahead of the deferred waits
				return
			}
		}
	}
}

// logWriter sends sshd's diagnostics to the Agent's log, a line at a time.
type logWriter struct {
	prefix string
	mu     sync.Mutex
	buf    []byte
}

func (l *logWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			break
		}
		log.Print(l.prefix + string(l.buf[:i]))
		l.buf = l.buf[i+1:]
	}
	if len(l.buf) > 4096 {
		l.buf = l.buf[:0]
	}
	return len(p), nil
}
