package routegw

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// fakeProcTCP builds a /proc with one net/tcp table and the given processes, each holding the
// listed socket inodes.
func fakeProcTCP(t *testing.T, tcp, tcp6 string, holders map[int][]string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "net"), 0o755); err != nil {
		t.Fatal(err)
	}
	hdr := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	_ = os.WriteFile(filepath.Join(root, "net", "tcp"), []byte(hdr+tcp), 0o644)
	_ = os.WriteFile(filepath.Join(root, "net", "tcp6"), []byte(hdr+tcp6), 0o644)
	for pid, inodes := range holders {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		stat := strconv.Itoa(pid) + " (opencode) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 5000 0 0"
		_ = os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644)
		_ = os.Symlink("/dev/null", filepath.Join(dir, "fd", "0"))
		for i, ino := range inodes {
			_ = os.Symlink("socket:["+ino+"]", filepath.Join(dir, "fd", strconv.Itoa(10+i)))
		}
	}
	return root
}

// The gateway listens on 127.0.0.1:43011 (A803) and the client connected from port 51234 (C822).
// The client's row has local=client, remote=gateway; the gateway's own accepted row is the
// reverse and must not be taken for it.
const (
	rowClient  = "   0: 0100007F:C822 0100007F:A803 01 00000000:00000000 00:00000000 00000000  1000        0 777001 1\n"
	rowGateway = "   1: 0100007F:A803 0100007F:C822 01 00000000:00000000 00:00000000 00000000  1000        0 777002 1\n"
	// rowClient as tcp6 lists a dual-stack client: IPv4-mapped addresses.
	rowMapped = "   0: 0000000000000000FFFF00000100007F:C822 0000000000000000FFFF00000100007F:A803 01 00000000:00000000 00:00000000 00000000  1000        0 777001 1\n"
)

var (
	gwAddr     = &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0xA803}
	clientAddr = &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0xC822}
)

func TestTCPPeerIsTheOneProcessHoldingTheClientSocket(t *testing.T) {
	root := fakeProcTCP(t, rowClient+rowGateway, "", map[int][]string{4242: {"777001"}, 99: {"777002"}})
	id, ok := tcpPeer(root, gwAddr, clientAddr)
	if !ok || id.pid != 4242 || id.start != 5000 {
		t.Fatalf("tcpPeer = %+v %v, want pid 4242 start 5000", id, ok)
	}
}

func TestTCPPeerRefusesWhatItCannotProve(t *testing.T) {
	cases := map[string]struct {
		tcp, tcp6 string
		holders   map[int][]string
		remote    *net.TCPAddr
		wantPID   int
	}{
		"socket held by two processes (inherited across fork)": {tcp: rowClient, holders: map[int][]string{4242: {"777001"}, 4343: {"777001"}}},
		"no process holds it (another user's, or gone)":        {tcp: rowClient, holders: map[int][]string{4242: {"1"}}},
		"no such connection": {tcp: rowGateway, holders: map[int][]string{4242: {"777002"}}},
		"not established":    {tcp: strings.Replace(rowClient, " 01 ", " 06 ", 1), holders: map[int][]string{4242: {"777001"}}},
		"inode 0":            {tcp: strings.Replace(rowClient, " 777001 ", " 0 ", 1), holders: map[int][]string{4242: {"0"}}},
		"not a loopback client": {tcp: rowClient, holders: map[int][]string{4242: {"777001"}},
			remote: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 5), Port: 0xC822}},
		"the same connection in both tables": {tcp: rowClient, tcp6: rowMapped, holders: map[int][]string{4242: {"777001"}}},
		// The positive control for the IPv6 table: an IPv4-mapped client is the same address.
		"v4-mapped in tcp6": {tcp6: rowMapped, holders: map[int][]string{4242: {"777001"}}, wantPID: 4242},
	}
	for name, c := range cases {
		root := fakeProcTCP(t, c.tcp, c.tcp6, c.holders)
		remote := c.remote
		if remote == nil {
			remote = clientAddr
		}
		id, ok := tcpPeer(root, gwAddr, remote)
		if c.wantPID != 0 {
			if !ok || id.pid != c.wantPID {
				t.Errorf("%s: tcpPeer = %+v %v, want %d", name, id, ok, c.wantPID)
			}
			continue
		}
		if ok {
			t.Errorf("%s: attributed to %+v, want a refusal", name, id)
		}
	}
}

// One /proc/net/tcp pass can list a socket twice while other connections come and go. Rows
// with the same addresses and inode are that one socket; anything else that matches twice is
// ambiguous and refused, whatever follows it or the other table says.
func TestTCPPeerCountsRowsOfOneSocketOnce(t *testing.T) {
	other := strings.Replace(rowClient, " 777001 ", " 777003 ", 1)
	zero := strings.Replace(rowClient, " 777001 ", " 0 ", 1)
	// A second listing has moved in the enumeration, so its sl differs.
	again := strings.Replace(rowClient, "   0:", "   7:", 1)
	mappedOther := strings.Replace(rowMapped, " 777001 ", " 777003 ", 1)
	mappedZero := strings.Replace(rowMapped, " 777001 ", " 0 ", 1)
	one := map[int][]string{4242: {"777001"}}
	both := map[int][]string{4242: {"777001"}, 4343: {"777003"}}
	cases := map[string]struct {
		tcp, tcp6 string
		holders   map[int][]string
		wantPID   int
	}{
		"the same row twice":                 {tcp: rowClient + rowGateway + again, holders: one, wantPID: 4242},
		"two inodes":                         {tcp: rowClient + other, holders: both},
		"two inodes, the other order":        {tcp: other + rowClient, holders: both},
		"a repeat before the second inode":   {tcp: rowClient + again + other, holders: both},
		"inode 0 after a real inode":         {tcp: rowClient + zero, holders: one},
		"inode 0 before a real inode":        {tcp: zero + rowClient, holders: one},
		"a repeated row, two holders":        {tcp: rowClient + again, holders: map[int][]string{4242: {"777001"}, 4343: {"777001"}}},
		"ambiguous tcp, a match in tcp6":     {tcp: rowClient + other, tcp6: rowMapped, holders: both},
		"a match in tcp, ambiguous tcp6":     {tcp: rowClient, tcp6: rowMapped + mappedOther, holders: both},
		"inode 0 in tcp, a match in tcp6":    {tcp: zero, tcp6: rowMapped, holders: one},
		"a match in tcp, inode 0 in tcp6":    {tcp: rowClient, tcp6: mappedZero, holders: one},
		"a repeated row and a match in tcp6": {tcp: rowClient + again, tcp6: rowMapped, holders: one},
	}
	for name, c := range cases {
		id, ok := tcpPeer(fakeProcTCP(t, c.tcp, c.tcp6, c.holders), gwAddr, clientAddr)
		if c.wantPID != 0 {
			if !ok || id.pid != c.wantPID {
				t.Errorf("%s: tcpPeer = %+v %v, want pid %d", name, id, ok, c.wantPID)
			}
		} else if ok {
			t.Errorf("%s: attributed to %+v, want a refusal", name, id)
		}
	}
}

// A table that is not there lists nobody; one that is there and cannot be read to its end may
// hold a second socket, so it refuses the call even when a candidate was found.
func TestTCPPeerRefusesATableItCannotRead(t *testing.T) {
	holders := map[int][]string{4242: {"777001"}}
	// Past bufio.Scanner's line limit: the scan stops with an error after the rows before it.
	tooLong := strings.Repeat("x", bufio.MaxScanTokenSize+1) + "\n"
	table := func(root, name string) string { return filepath.Join(root, "net", name) }
	replace := func(t *testing.T, path string, with func() error) {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if with != nil {
			if err := with(); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, name := range []string{"tcp", "tcp6"} {
		// The other table holds the one good row.
		other, row, good := "tcp6", rowClient, rowMapped
		if name == "tcp6" {
			other, row, good = "tcp", rowMapped, rowClient
		}
		tables := func() string {
			root := fakeProcTCP(t, "", "", holders)
			b, err := os.ReadFile(table(root, other))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(table(root, other), append(b, good...), 0o644); err != nil {
				t.Fatal(err)
			}
			return root
		}

		root := tables()
		replace(t, table(root, name), nil)
		if id, ok := tcpPeer(root, gwAddr, clientAddr); !ok || id.pid != 4242 {
			t.Errorf("%s missing: tcpPeer = %+v %v, want pid 4242", name, id, ok)
		}

		// A symlink loop fails to open with an error other than "not exist", also as root.
		root = tables()
		path := table(root, name)
		replace(t, path, func() error { return os.Symlink(path, path) })
		if id, ok := tcpPeer(root, gwAddr, clientAddr); ok {
			t.Errorf("%s cannot be opened: attributed to %+v", name, id)
		}

		// A directory opens and then fails to read.
		root = tables()
		path = table(root, name)
		replace(t, path, func() error { return os.Mkdir(path, 0o755) })
		if id, ok := tcpPeer(root, gwAddr, clientAddr); ok {
			t.Errorf("%s cannot be read: attributed to %+v", name, id)
		}

		root = fakeProcTCP(t, "", "", holders)
		if err := os.WriteFile(table(root, name), []byte("header\n"+row+tooLong), 0o644); err != nil {
			t.Fatal(err)
		}
		if id, ok := tcpPeer(root, gwAddr, clientAddr); ok {
			t.Errorf("%s cut short after a match: attributed to %+v", name, id)
		}
	}
}

// The holder's pid is reused between its fd table and its start time being read (the old
// process exited, a new one took the pid): the old socket must not be lent to the new process.
func TestTCPPeerRefusesAHolderReplacedDuringTheScan(t *testing.T) {
	root := fakeProcTCP(t, rowClient, "", map[int][]string{4242: {"777001"}})
	if _, ok := tcpPeer(root, gwAddr, clientAddr); !ok {
		t.Fatal("positive control: the unchanged holder is attributed")
	}
	prev := afterFDScan
	afterFDScan = func(pid int) {
		stat := strconv.Itoa(pid) + " (child) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 9000 0 0"
		_ = os.WriteFile(filepath.Join(root, strconv.Itoa(pid), "stat"), []byte(stat), 0o644)
	}
	t.Cleanup(func() { afterFDScan = prev })
	if id, ok := tcpPeer(root, gwAddr, clientAddr); ok {
		t.Fatalf("attributed to %+v across a pid reuse", id)
	}
}

// serveOnLoopback serves g on a loopback port the way Start does and returns its base URL.
func serveOnLoopback(t *testing.T, g *Gateway) string {
	t.Helper()
	ln, err := listenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	srv := newServer(g)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return "http://" + ln.Addr().String()
}

func loopbackCall(t *testing.T, base, token, path string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", base+path, strings.NewReader(`{"messages":[]}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

func converseStreamPath() string { return "/model/" + testModel + "/converse-stream" }

// A loopback token is served on the loopback port to the owner's tree, read through the real
// /proc; it is refused on the socket, and a socket token is refused on the port. The call is
// Converse (what opencode sends) and its ledger row carries the metadata event's counts.
func TestLoopbackTokenIsServedOnTheLoopbackPortOnly(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the peer is read from /proc")
	}
	e := newEnv(t)
	base := serveOnLoopback(t, e.g)
	e.g.d.Loopback = func() string { return base }
	e.upFn = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		_, _ = w.Write(esFrame("messageStart", []byte(`{"role":"assistant"}`)))
		_, _ = w.Write(esFrame("metadata", []byte(`{"usage":{"inputTokens":11,"outputTokens":3,"cacheReadInputTokens":2}}`)))
	}
	m := e.session("oc", "p1", "")
	m.Kind = session.KindOpencode
	e.mu.Lock()
	e.metas["oc"] = m
	e.mu.Unlock()
	is, ref := e.g.IssueLoopback(m)
	if ref != nil {
		t.Fatalf("IssueLoopback: %+v", ref)
	}
	if is.Socket != "" || is.BaseURL != base {
		t.Fatalf("loopback grant = socket %q base %q, want no socket and %q", is.Socket, is.BaseURL, base)
	}
	resp, body := loopbackCall(t, base, is.Token, converseStreamPath())
	if resp.StatusCode != 200 {
		t.Fatalf("owner on the loopback port = %d %s", resp.StatusCode, body)
	}
	rows := e.waitRows(1)
	if r := rows[0]; r.In != 11 || r.Out != 3 || r.CacheRead != 2 || r.Kind != session.KindOpencode || r.Ref != "oc" {
		t.Fatalf("ledger row = %+v", r)
	}
	// The same token on the socket: refused, and not revoked.
	if resp, _ := e.call(is.Token, converseStreamPath(), `{}`); resp.StatusCode != 401 || resp.Header.Get("X-Amzn-Errortype") != "route_caller_forbidden" {
		t.Fatalf("loopback token on the socket = %d %q", resp.StatusCode, resp.Header.Get("X-Amzn-Errortype"))
	}
	if resp, _ := loopbackCall(t, base, is.Token, converseStreamPath()); resp.StatusCode != 200 {
		// route_caller_forbidden here is a refused caller, not a revocation (route_token_invalid).
		t.Fatalf("owner after a call on the wrong transport = %d %q", resp.StatusCode, resp.Header.Get("X-Amzn-Errortype"))
	}
	// A socket token on the loopback port: refused.
	sock := e.issue(e.session("cl", "p1", ""))
	if resp, _ := loopbackCall(t, base, sock, converseStreamPath()); resp.StatusCode != 401 || resp.Header.Get("X-Amzn-Errortype") != "route_caller_forbidden" {
		t.Fatalf("socket token on the loopback port = %d %q", resp.StatusCode, resp.Header.Get("X-Amzn-Errortype"))
	}
	// A caller outside the owner's tree on the loopback port: refused before any upstream call.
	e.mu.Lock()
	e.roots["oc"] = []int{1 << 30}
	before := len(e.upReqs)
	e.mu.Unlock()
	if resp, _ := loopbackCall(t, base, is.Token, converseStreamPath()); resp.StatusCode != 401 || resp.Header.Get("X-Amzn-Errortype") != "route_caller_forbidden" {
		t.Fatalf("foreign caller on the loopback port = %d %q", resp.StatusCode, resp.Header.Get("X-Amzn-Errortype"))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.upReqs) != before {
		t.Fatal("a refused loopback call reached the upstream")
	}
}

func TestIssueLoopbackRefusesWithoutALoopbackListener(t *testing.T) {
	e := newEnv(t)
	e.g.d.Loopback = func() string { return "" }
	if _, ref := e.g.IssueLoopback(e.session("s1", "p1", "")); ref == nil || e.g.Registry().Len() != 0 {
		t.Fatalf("IssueLoopback without a listener = %+v, tokens held %d", ref, e.g.Registry().Len())
	}
	e.g.d.Loopback = nil
	if _, ref := e.g.IssueLoopback(e.session("s2", "p1", "")); ref == nil {
		t.Fatal("IssueLoopback with no loopback at all was accepted")
	}
}

// On the real /proc the client end of a loopback connection this process opened is this process.
func TestLoopbackPeerPIDOnTheRealProc(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	proc, ok := LoopbackPeer(server.LocalAddr().(*net.TCPAddr), server.RemoteAddr().(*net.TCPAddr))
	if !ok || proc.PID != os.Getpid() || proc.Start == 0 || !ProcRunning(proc) {
		t.Fatalf("proc %+v ok %v, want pid %d with its start time", proc, ok, os.Getpid())
	}
	// An address with no connection names nobody.
	if _, ok := LoopbackPeer(server.LocalAddr().(*net.TCPAddr), &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}); ok {
		t.Fatal("an address with no connection was attributed")
	}
}

// A process that is not in a live session's tree (here, this test's, for a session that does not
// exist) is not placed in it.
func TestPIDInSessionRefusesAProcessOutsideTheSession(t *testing.T) {
	self := mcpreg.CallerProc{PID: os.Getpid(), Start: selfStart(t)}
	if PIDInSession("no-such-session", self) {
		t.Fatal("a process was placed in a session that does not exist")
	}
	if PIDInSession("no-such-session", mcpreg.CallerProc{}) {
		t.Fatal("pid 0 was placed in a session")
	}
}

func selfStart(t *testing.T) uint64 {
	t.Helper()
	info, ok := readProc("/proc", os.Getpid())
	if !ok {
		t.Skip("cannot read /proc")
	}
	return info.StartTicks
}

// A process under a known root is placed in its session as the very process that was found: the
// same pid with another start time (a reused pid) is not.
func TestPIDInRootsPinsTheProcessFound(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	start := selfStart(t)
	self := mcpreg.CallerProc{PID: os.Getpid(), Start: start}
	if !pidInRoots("/proc", []int{os.Getpid()}, self) {
		t.Fatal("a process was not placed under a root it is")
	}
	// A child of this process descends from it.
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	info, ok := readProc("/proc", cmd.Process.Pid)
	if !ok {
		t.Fatal("child unreadable")
	}
	child := mcpreg.CallerProc{PID: cmd.Process.Pid, Start: info.StartTicks}
	if !pidInRoots("/proc", []int{os.Getpid()}, child) || !procRunningAt("/proc", child) {
		t.Fatal("a child was not placed under its parent's root")
	}
	// The same pid, found as a different process (its start time differs): refused, and no
	// longer the process that was found.
	stale := mcpreg.CallerProc{PID: child.PID, Start: child.Start + 1}
	if pidInRoots("/proc", []int{os.Getpid()}, stale) || procRunningAt("/proc", stale) {
		t.Fatal("a pid whose start time changed was still taken for the process found")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if procRunningAt("/proc", child) || pidInRoots("/proc", []int{os.Getpid()}, child) {
		t.Fatal("an exited process was still taken for the one found")
	}
}
