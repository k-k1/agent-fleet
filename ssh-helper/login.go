package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// cmdLogin signs this machine in: it makes a key, sends the member to a Console page to approve
// it, receives the one-time code on a loopback port, and exchanges the code with a signature by
// the same key (ADR 0152, "Sign-in").
func (a *app) cmdLogin(ctx context.Context, args []string) error {
	pos, err := parseFlags(args, nil, nil)
	if err != nil {
		return err
	}
	arg, err := oneOrigin(pos)
	if err != nil || arg == "" {
		return failf(exitUsage, "usage: af-ssh-helper login <origin>")
	}
	origin, err := normalizeOrigin(arg)
	if err != nil {
		return failf(exitUsage, "%v", err)
	}
	if err := checkOrigin(origin); err != nil {
		return failf(exitUsage, "%v", err)
	}
	// One login per origin at a time: two would register two devices and could leave a key from
	// one with the record of the other.
	if err := a.store.ensureDirs(origin); err != nil {
		return failf(exitNotReady, "%v", err)
	}
	release, err := a.store.lock(a.store.originDir(origin), "login.lock", 0)
	if errors.Is(err, errLocked) {
		return failf(exitFailed, "another login to %s is in progress", origin)
	}
	if err != nil {
		return err
	}
	defer release()
	if _, err := a.store.loadDevice(origin); err == nil {
		return failf(exitFailed, "already signed in to %s; run: af-ssh-helper logout %s (or logout --local) first", origin, origin)
	} else if !errors.Is(err, errNotSignedIn) {
		return err
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	state, err := randomURLString(32)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("cannot listen on this machine for the sign-in: %w", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	ctx, cancel := context.WithTimeout(ctx, a.loginTimeout)
	defer cancel()
	codes := make(chan string, 1)
	srv := &http.Server{Handler: callbackHandler(state, port, codes), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	q := url.Values{
		"pubkey":   {sshPublicLine(pub)},
		"state":    {state},
		"callback": {"http://127.0.0.1:" + strconv.Itoa(port) + "/callback"},
		"name":     {cleanDeviceName(a.hostname())},
		"os":       {a.goos},
		"version":  {a.version},
	}
	page := origin + "/ssh/login?" + q.Encode()
	fmt.Fprintf(a.stdout, "Opening your browser to approve this device on %s.\n", origin)
	if err := a.openBrowser(page); err != nil {
		fmt.Fprintf(a.stdout, "Could not open a browser (%v).\n", err)
	}
	// Printed on success too: a started opener proves nothing (xdg-open exits 0 in a headless
	// shell and shows nothing), and without the address the member only sees a silent wait.
	// The address holds state, the only value guarding the loopback callback: whoever reads this
	// output and can reach 127.0.0.1 here can send the first callback with a junk code and make
	// this login fail. That is denial only (the exchange is signed by the private key, so no
	// device can be registered or taken over), but the output is as sensitive as the page address.
	fmt.Fprintf(a.stdout, "If no page appears, open this address in a browser on this computer, within a few minutes:\n%s\n", page)
	if a.inRemoteShell() {
		a.printRemoteShellHint(port)
	}
	fmt.Fprintf(a.stdout, "It must be this computer: the approval comes back to 127.0.0.1:%d. In a remote shell, run login on the computer you sit at instead.\n", port)
	fmt.Fprintln(a.stdout, "Press \"Allow\" only if you just ran this command. Waiting...")

	var code string
	select {
	case code = <-codes:
	case <-ctx.Done():
		return failf(exitFailed, "timed out waiting for the approval; run login again")
	}
	// Let the browser's answer finish before the listener goes away.
	shut, stop := context.WithTimeout(context.Background(), 3*time.Second)
	_ = srv.Shutdown(shut)
	stop()

	d, err := a.exchange(ctx, origin, code, pub, priv)
	if err != nil {
		return err
	}
	if err := a.store.saveDevice(d, priv); err != nil {
		return fmt.Errorf("cannot store the device key: %w", err)
	}
	fmt.Fprintf(a.stdout, "Signed in: device %q (%s).\n", d.Name, d.Fingerprint)
	a.afterLogin(ctx, d, priv)
	return nil
}

// inRemoteShell reports whether this process was started from an SSH session: sshd sets
// SSH_CONNECTION (and SSH_TTY when it gave the session a terminal). Only a hint rests on it, so
// a false answer (a container or cloud desktop that sets neither) costs a missing line, and a
// stale variable inherited into a local shell costs one extra line; nothing else changes.
func (a *app) inRemoteShell() bool {
	getenv := a.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	return getenv("SSH_CONNECTION") != "" || getenv("SSH_TTY") != ""
}

// printRemoteShellHint says what a member in a remote shell cannot guess from the browser's
// "Unable to connect": the approval returns to 127.0.0.1 of this machine, and the one supported
// way to complete it from another computer is a tunnel to that port. The member's login name and
// the name they use for this host are not known here, hence the placeholders. The tunnel must
// listen on the member's own loopback only: the bind address is written out because a bare
// -L follows GatewayPorts, and a GatewayPorts yes in the member's ssh_config would open the
// callback port to the network. The guide says so too.
func (a *app) printRemoteShellHint(port int) {
	fmt.Fprintf(a.stdout, "This looks like a remote shell (SSH_CONNECTION or SSH_TTY is set). The approval comes back to 127.0.0.1:%d on THIS machine, so a browser on another computer cannot finish it unless that port is forwarded.\n", port)
	fmt.Fprintf(a.stdout, "From your own computer, run: ssh -L 127.0.0.1:%d:127.0.0.1:%d <user>@<this host>\n", port, port)
	fmt.Fprintln(a.stdout, "Then open the address above in the browser on your own computer and press \"Allow\". End that tunnel afterwards, and never add -g to it. Use this only on a machine that nobody else logs in to.")
}

// afterLogin pins the host key when the server already knows it and nothing is pinned, and prints
// what to do next. It never changes an existing pin: only `trust --replace` does.
func (a *app) afterLogin(ctx context.Context, d device, priv ed25519.PrivateKey) {
	pinned := false
	ans, err := a.fetchHostKey(ctx, d, priv)
	if err == nil && ans.state == "trusted" {
		if err := a.store.pin(d.Alias, ans.key, nil); err == nil {
			fmt.Fprintf(a.stdout, "Pinned the Workspace's host key %s.\n", ans.fingerprint)
			pinned = true
		} else if errors.Is(err, errAlreadyPinned) {
			pinned = true
		}
	}
	// The sign-in itself worked, so login still ends 0; only the reason it did not pin is added.
	var ee *exitError
	if errors.As(err, &ee) && (ee.code == exitNotReady || errors.Is(err, errHostKeyInterrupted)) {
		fmt.Fprintln(a.stdout, ee.msg)
	}
	if !pinned {
		fmt.Fprintf(a.stdout, "Next: start your Workspace once if it has never run, then run: af-ssh-helper trust %s\n", d.Origin)
	}
	fmt.Fprintf(a.stdout, "Then add it to OpenSSH: af-ssh-helper config %s --write\n", d.Origin)
}

// exchange trades the approval code for a registered device, signing the request so the code
// alone is no use to anyone who saw it.
func (a *app) exchange(ctx context.Context, origin, code string, pub ed25519.PublicKey, priv ed25519.PrivateKey) (device, error) {
	if err := checkOrigin(origin); err != nil {
		return device{}, failf(exitUsage, "refusing to send the sign-in signature: %v", err)
	}
	sig := ed25519.Sign(priv, signinMessage(code, origin))
	body, _ := json.Marshal(map[string]string{
		"code":       code,
		"public_key": sshPublicLine(pub),
		"signature":  base64.StdEncoding.EncodeToString(sig),
	})
	res, err := a.send(ctx, http.MethodPost, origin+"/ssh/login/exchange", nil, body)
	if err != nil {
		var old *tooOldError
		if errors.As(err, &old) {
			return device{}, failf(exitTooOld, "%v", err)
		}
		return device{}, failf(exitNetwork, "cannot reach %s: %v", origin, err)
	}
	if res.status != http.StatusOK {
		switch res.code() {
		case "invalid_code", "invalid_request":
			return device{}, failf(exitRefused, "the approval was not accepted (it lives 30 seconds and works once); run login again")
		}
		return device{}, explainRefusal("sign-in", res)
	}
	var out struct {
		DeviceID    string `json:"device_id"`
		Name        string `json:"name"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.Unmarshal(res.body, &out); err != nil || !validDeviceID(out.DeviceID) {
		return device{}, failf(exitFailed, "the server's sign-in answer is not understood")
	}
	if want := fingerprintOf(sshKeyBlob("ssh-ed25519", pub)); out.Fingerprint != want {
		return device{}, failf(exitFailed, "the server registered a different key than ours; not storing it")
	}
	return device{Origin: origin, DeviceID: out.DeviceID, Name: cleanDeviceName(out.Name), Fingerprint: out.Fingerprint,
		Alias: hostAlias(origin), Created: a.now().UTC()}, nil
}

// validDeviceID keeps an id that goes into a header and a file to a plain token.
func validDeviceID(id string) bool {
	return id != "" && len(id) <= 64 && strings.Trim(id, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-.") == ""
}

func cleanDeviceName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 64 {
		s = string(r[:64])
	}
	if s == "" {
		s = "device"
	}
	return s
}

func randomURLString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// callbackHandler accepts exactly one valid GET /callback on this loopback port: the right host
// header (a DNS-rebinding page would send another), the state of this attempt, and a code.
// Anything else is refused and the wait goes on, so a stray request cannot cancel the sign-in.
func callbackHandler(state string, port int, out chan<- string) http.Handler {
	wantHost := "127.0.0.1:" + strconv.Itoa(port)
	var mu sync.Mutex
	received := false
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/callback" || r.Host != wantHost ||
			len(q["state"]) != 1 || len(q["code"]) != 1 ||
			subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 ||
			!plausibleCode(q.Get("code")) {
			http.Error(w, "not a sign-in for this helper", http.StatusBadRequest)
			return
		}
		// The first valid callback moves the state once; every later one is refused, whatever
		// the channel is doing.
		mu.Lock()
		first := !received
		received = true
		mu.Unlock()
		if !first {
			http.Error(w, "already received", http.StatusConflict)
			return
		}
		fmt.Fprintln(w, "Signed in. You can close this tab and go back to the terminal.")
		out <- q.Get("code")
	})
}

func plausibleCode(c string) bool {
	return c != "" && len(c) <= 512 && strings.Trim(c, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-.~") == ""
}

// openBrowser starts the system's URL handler without a shell, so the address is one argument.
func openBrowser(target string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	case "darwin":
		cmd = exec.Command("open", target)
	default:
		cmd = exec.Command("xdg-open", target)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
