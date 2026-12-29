// Package cpuprof takes a CPU profile of the running Agent.
//
// The Agent is one process for every session of the workspace, and a poll that grew too expensive
// shows only as a busy host: /proc says how much CPU it uses, not on what (#7430). The profile holds
// function names and sample counts, nothing of the member's data. That is why a session's shell may
// ask for one, and why there is no route for a heap profile or a goroutine dump here.
package cpuprof

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime/pprof"
	"strconv"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
)

const (
	defaultSeconds = 30
	maxSeconds     = 60
)

// Handle answers GET /agents/cpu-profile?seconds=N with a profile in pprof's format, taken over the
// next N seconds. The runtime takes one at a time; a second caller is refused.
func Handle(w http.ResponseWriter, r *http.Request) {
	secs := defaultSeconds
	if v := r.URL.Query().Get("seconds"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxSeconds {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_seconds", fmt.Sprintf("seconds must be 1 to %d", maxSeconds))
			return
		}
		secs = n
	}
	b, err := take(r.Context(), time.Duration(secs)*time.Second)
	switch {
	case r.Context().Err() != nil:
		return
	case err != nil:
		httpx.WriteErr(w, http.StatusConflict, "profile_running", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(b)
}

// take profiles for d, or until ctx ends: a caller that went away must not keep the profiler from
// the next one.
func take(ctx context.Context, d time.Duration) ([]byte, error) {
	var b bytes.Buffer
	if err := pprof.StartCPUProfile(&b); err != nil {
		return nil, err
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
	pprof.StopCPUProfile()
	return b.Bytes(), nil
}

// Run is `workspace-agent cpu-profile`.
func Run(args []string) {
	port := "7700"
	if _, p, err := net.SplitHostPort(os.Getenv("AGENT_ADDR")); err == nil && p != "" {
		port = p
	}
	os.Exit(run("http://127.0.0.1:"+port, os.Getenv("AGENT_TOKEN"), args, os.Stdout, os.Stderr))
}

func run(base, token string, args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("cpu-profile", flag.ContinueOnError)
	fs.SetOutput(errw)
	secs := fs.Int("seconds", defaultSeconds, fmt.Sprintf("how long to profile, 1 to %d", maxSeconds))
	file := fs.String("o", "agent-cpu.pprof", "the file to write; it must not exist")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 || *secs < 1 || *secs > maxSeconds {
		fs.Usage()
		return 2
	}
	if err := record(base, token, *secs, *file); err != nil {
		fmt.Fprintln(errw, "cpu-profile:", err)
		return 1
	}
	fmt.Fprintf(out, "wrote %s; read it with: go tool pprof -top -cum %s\n", *file, *file)
	return 0
}

// record creates the file before it asks, so that a name it cannot use is refused at once and not
// after the wait, and removes it again when anything fails.
func record(base, token string, secs int, file string) (err error) {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(file)
		}
	}()
	req, err := http.NewRequest(http.MethodGet, base+"/agents/cpu-profile?"+url.Values{"seconds": {strconv.Itoa(secs)}}.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: time.Duration(secs)*time.Second + 30*time.Second}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return fmt.Errorf("the Agent answered %d: %s", res.StatusCode, bytes.TrimSpace(b))
	}
	_, err = io.Copy(f, res.Body)
	return err
}
