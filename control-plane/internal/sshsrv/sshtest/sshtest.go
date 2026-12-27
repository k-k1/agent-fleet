// Package sshtest is what the tests of Workspace SSH on both sides of the seam share: a device's
// key and requests, and an Agent that answers the relay. It does not import sshsrv, whose own tests
// use it, so the strings a device signs are written out here as the ADR (0152) gives them.
package sshtest

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Callback is where the helper of these tests waits for the code.
const Callback = "http://127.0.0.1:53682/callback"

// Key is a device's key. Line is the public half in the OpenSSH text form.
type Key struct {
	Pub  ed25519.PublicKey
	Priv ed25519.PrivateKey
	Line string
}

func NewKey(t *testing.T) Key {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var blob []byte
	for _, part := range [][]byte{[]byte("ssh-ed25519"), pub} {
		blob = binary.BigEndian.AppendUint32(blob, uint32(len(part)))
		blob = append(blob, part...)
	}
	return Key{pub, priv, "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob)}
}

// LoginQuery is the path and query `af-ssh-helper login` opens for k.
func LoginQuery(k Key, mod func(url.Values)) string {
	q := url.Values{"pubkey": {k.Line}, "state": {"0123456789abcdef0123"}, "callback": {Callback},
		"name": {"laptop"}, "os": {"windows"}, "version": {"1.0"}}
	if mod != nil {
		mod(q)
	}
	return "/ssh/login?" + q.Encode()
}

var (
	TicketRE     = regexp.MustCompile(`name="ticket" value="([^"]+)"`)
	MembershipRE = regexp.MustCompile(`name="membership" value="([^"]+)"`)
)

// AllowForm is what the Allow button of an approval page posts, "" for a page without one.
func AllowForm(page string) string {
	ticket, mem := TicketRE.FindStringSubmatch(page), MembershipRE.FindStringSubmatch(page)
	if ticket == nil || mem == nil {
		return ""
	}
	return url.Values{"ticket": {ticket[1]}, "membership": {mem[1]}}.Encode()
}

// ExchangeBody is the helper's request that turns code into a device of k at origin.
func ExchangeBody(k Key, code, origin string) string {
	b, _ := json.Marshal(map[string]string{"code": code, "public_key": k.Line,
		"signature": base64.StdEncoding.EncodeToString(ed25519.Sign(k.Priv, []byte("af-ssh-signin/v1\n"+code+"\n"+origin)))})
	return string(b)
}

func FreshNonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// StreamHeader and HostKeyHeader are a request device signs now with k, for the route each names.
func StreamHeader(k Key, origin, device string) http.Header {
	return signed(k, "af-ssh-connect/v1\n", origin, "GET /ssh/stream", device)
}

func HostKeyHeader(k Key, origin, device string) http.Header {
	return signed(k, "af-ssh-trust/v1\n", origin, "GET /ssh/hostkey", device)
}

func signed(k Key, prefix, origin, route, device string) http.Header {
	nonce, expires := FreshNonce(), strconv.FormatInt(time.Now().Add(20*time.Second).Unix(), 10)
	msg := prefix + origin + "\n" + route + "\n" + device + "\n" + nonce + "\n" + expires
	h := http.Header{}
	h.Set("X-AF-SSH-Device", device)
	h.Set("X-AF-SSH-Nonce", nonce)
	h.Set("X-AF-SSH-Expires", expires)
	h.Set("X-AF-SSH-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(k.Priv, []byte(msg))))
	return h
}

// AgentToken is the token an Agent of these tests asks for.
const AgentToken = "tok"

// Agent answers /ssh/identity and /ws/ssh the way the Agent does, and echoes every binary frame
// back. It keeps the stream headers it was given.
type Agent struct {
	Srv           *httptest.Server
	IdentityReads atomic.Int64
	Dials         atomic.Int32
	Ended         atomic.Int32  // /ws/ssh handlers that have returned: the Agent's side of a stream is gone
	Handoff       time.Duration // delay before /ws/ssh answers
	RefuseWS      int           // when set, /ws/ssh answers with this status

	Mu          sync.Mutex // guards what follows
	Incarnation string
	HostKey     string
	Headers     []string
}

func NewAgent(t *testing.T, incarnation, hostKey string) *Agent {
	t.Helper()
	f := &Agent{Incarnation: incarnation, HostKey: hostKey}
	up := websocket.Upgrader{}
	f.Srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+AgentToken {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/ssh/identity":
			f.IdentityReads.Add(1)
			f.Mu.Lock()
			defer f.Mu.Unlock()
			_ = json.NewEncoder(w).Encode(struct {
				BootID      string `json:"bootId"`
				HostKey     string `json:"hostKey"`
				Incarnation string `json:"incarnation"`
			}{"boot-1", f.HostKey, f.Incarnation})
		case "/ws/ssh":
			f.Dials.Add(1)
			if f.Handoff > 0 {
				time.Sleep(f.Handoff)
			}
			if f.RefuseWS != 0 {
				http.Error(w, "no", f.RefuseWS)
				return
			}
			f.Mu.Lock()
			f.Headers = append(f.Headers, r.Header.Get("X-AF-SSH-Stream"))
			f.Mu.Unlock()
			c, err := up.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
			defer f.Ended.Add(1)
			for {
				mt, data, err := c.ReadMessage()
				if err != nil {
					return
				}
				if mt == websocket.BinaryMessage {
					if c.WriteMessage(websocket.BinaryMessage, data) != nil {
						return
					}
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Srv.Close)
	return f
}

// Set changes what the Agent reports as its incarnation and host key.
func (f *Agent) Set(incarnation, hostKey string) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Incarnation, f.HostKey = incarnation, hostKey
}

// Echoes fails the test unless msg comes back over the stream.
func Echoes(t *testing.T, c *websocket.Conn, msg string) {
	t.Helper()
	_ = c.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if err := c.WriteMessage(websocket.BinaryMessage, []byte(msg)); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	mt, data, err := c.ReadMessage()
	if err != nil || mt != websocket.BinaryMessage || string(data) != msg {
		t.Fatalf("echo = %d %q %v, want %q", mt, data, err, msg)
	}
}

// Ends reports whether the connection is closed from the other side within d.
func Ends(c *websocket.Conn, d time.Duration) bool {
	ne, timeout := ReadEnd(c, d).(interface{ Timeout() bool })
	return !(timeout && ne.Timeout())
}

// ReadEnd reads until the connection ends, or for d, and returns why it stopped.
func ReadEnd(c *websocket.Conn, d time.Duration) error {
	_ = c.SetReadDeadline(time.Now().Add(d))
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			return err
		}
	}
}

// Wait polls ok for up to five seconds.
func Wait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
