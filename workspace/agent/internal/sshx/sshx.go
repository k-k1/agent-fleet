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
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gorilla/websocket"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
)

const (
	// pingEvery and pongWait keep an idle stream alive through the ingress (its idle timeout is
	// 60 s) and end one whose peer has gone. Transport keepalives say nothing about the member
	// still being authorized; that is the Control Plane's lease.
	pingEvery = 20 * time.Second
	pongWait  = 60 * time.Second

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
	// StateDir holds the host key, the generated sshd_config and authorized_keys. It has to be
	// on storage that survives a Workspace restart: a host key that changes on restart makes
	// every client refuse the host.
	StateDir string
	// MaxStreams bounds concurrent connections; zero means defaultMaxStreams.
	MaxStreams int
}

// ConfigFromEnv reads the Agent's environment.
func ConfigFromEnv() Config {
	cfg := Config{
		Enabled:    os.Getenv("AF_WS_SSH") == "1",
		SSHD:       os.Getenv("AF_WS_SSHD"),
		SFTPServer: os.Getenv("AF_WS_SFTP_SERVER"),
		StateDir:   os.Getenv("AF_WS_SSH_DIR"),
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
}

// New returns a Server for cfg.
func New(cfg Config) *Server {
	if cfg.SSHD == "" {
		cfg.SSHD = "/usr/sbin/sshd"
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
	}
}

var (
	defaultOnce   sync.Once
	defaultServer *Server
)

// Handle serves GET /ws/ssh with the environment's configuration.
func Handle(w http.ResponseWriter, r *http.Request) {
	defaultOnce.Do(func() { defaultServer = New(ConfigFromEnv()) })
	defaultServer.Handle(w, r)
}

type stream struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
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
	if err := s.setup(); err != nil {
		log.Printf("sshx: setup: %v", err)
		httpx.WriteErr(w, http.StatusServiceUnavailable, "ssh_unavailable", "the SSH server could not be prepared")
		return
	}
	id := s.nextID.Add(1)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	cmd := exec.Command(s.cfg.SSHD, "-i", "-f", s.configPath())
	// The session's environment is sshd's own, built from scratch, so none of the Agent's
	// (AGENT_TOKEN above all) reaches it; sshd itself needs only these.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "LANG=" + os.Getenv("LANG")}
	// A process group so the kill reaches sshd's children (the privilege-separation monitor and
	// the session); Pdeathsig so an Agent that dies takes its sshd processes with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "ssh_unavailable", "stdin pipe")
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "ssh_unavailable", "stdout pipe")
		return
	}
	cmd.Stderr = &logWriter{prefix: fmt.Sprintf("sshx: sshd[%d]: ", id)}

	// Admission is counted before the upgrade so a refusal is a plain HTTP status.
	s.mu.Lock()
	if len(s.streams) >= s.cfg.MaxStreams {
		s.mu.Unlock()
		httpx.WriteErr(w, http.StatusServiceUnavailable, "ssh_busy", "too many SSH connections to this Workspace")
		return
	}
	st := &stream{cmd: cmd, cancel: cancel}
	s.streams[id] = st
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.streams, id)
		s.mu.Unlock()
	}()

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // the upgrader has answered
	}
	defer conn.Close()
	if err := cmd.Start(); err != nil {
		log.Printf("sshx: start sshd: %v", err)
		_ = conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseInternalServerErr, "ssh unavailable"), time.Now().Add(time.Second))
		return
	}
	killGroup := func() {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	waited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waited)
	}()
	defer func() {
		killGroup()
		<-waited
	}()

	var writeMu sync.Mutex
	write := func(mt int, data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteMessage(mt, data)
	}

	// sshd -> WebSocket. End of output means sshd is done with this connection.
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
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
				// ErrClosed is the pipe being closed by Wait after the stream was cancelled.
				if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) {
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
	_ = conn.SetReadDeadline(time.Now().Add(pongWait))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(pongWait)) })
	go func() {
		defer cancel()
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(pongWait))
			if mt != websocket.BinaryMessage {
				continue
			}
			if _, err := stdin.Write(data); err != nil {
				return
			}
		}
	}()

	tick := time.NewTicker(pingEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = stdin.Close()
			return
		case <-tick.C:
			if err := write(websocket.PingMessage, nil); err != nil {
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
