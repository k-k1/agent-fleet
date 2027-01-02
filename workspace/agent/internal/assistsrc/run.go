package assistsrc

// The service, the bounded call every reading goes through, and what the member is shown of a server.

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpc"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

const (
	maxPreview = 2000 // runes of one record shown to the member
)

// Service keeps the member's sources and reads them.
type Service struct {
	Dir string
	Now func() time.Time
	// Allowed is the tenant switch. It is checked before every call and watched during it; an
	// unset hook is off.
	Allowed func() bool
	// Servers lists what a source may name (mcpreg.SourceServers).
	Servers func() (map[string]mcpreg.SourceServer, error)
	// Problem finds a secret in a text ("" for none).
	Problem func(string) string
	// Zone is the member's time zone, for the date placeholders.
	Zone func() *time.Location
	// Vendor is whose model a planning call would reach now; ok is false while that cannot be told.
	Vendor func() (Vendor, bool)
	// Write makes the planning call; without it no plan is made. byMember says whose change the
	// call follows.
	Write func(byMember bool) ModelCall
	// Language the model is asked to describe its calls in.
	Language func() string

	mu      sync.Mutex      // the store and the fields below; never held across a call
	reading map[string]bool // sources being read
	// giving are the servers a consent is being given for right now, so that one taken back
	// meanwhile is not undone.
	giving   map[string]*giving
	planning map[string]bool // servers a plan is being made for
	// jobs are the plans that wait for the member's changes to end, planState what the screen says
	// of the latest attempt.
	jobs      map[string]*planJob
	planState map[string]string
	swept     bool // unnamed results were removed
}

// Preview is one record as shown.
type Preview struct {
	Key      string `json:"key"`
	Text     string `json:"text,omitempty"`
	Withheld bool   `json:"withheld,omitempty"`
}

// Errors of the member's own request.
var (
	ErrNotFound = errors.New("no such source")
	ErrSecret   = errors.New("the arguments hold what looks like a secret")
	ErrRequest  = errors.New("serverId and tool are required")
)

func (s *Service) now() time.Time { return s.Now() }

func (s *Service) logf(format string, args ...any) { log.Printf("assistant sources: "+format, args...) }

func (s *Service) allowed() bool { return s.Allowed != nil && s.Allowed() }

func (s *Service) server(id string) (mcpreg.SourceServer, error) {
	all, err := s.Servers()
	if err != nil {
		return mcpreg.SourceServer{}, err
	}
	srv, ok := all[id]
	if !ok {
		return mcpreg.SourceServer{}, Failure(ReasonUnavailable)
	}
	return srv, nil
}

// session opens a bounded connection for one call. The connection is dropped when the tenant
// switch goes off, and closed by the returned func.
func (s *Service) session(ctx context.Context, srv mcpreg.SourceServer) (context.Context, *mcpc.Server, func(), error) {
	if !s.allowed() {
		return ctx, nil, nil, Failure(ReasonTenantOff)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	poll := switchPoll
	go func() {
		t := time.NewTicker(poll)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if !s.allowed() {
					cancel(Failure(ReasonTenantOff))
					return
				}
			}
		}
	}()
	stop := func() { close(done); cancel(nil) }
	hctx, hcancel := context.WithTimeout(ctx, callTimeout)
	defer hcancel()
	c, err := mcpc.ConnectBounded(hctx, srv.Dial, maxMessage)
	if err != nil {
		stop()
		return ctx, nil, nil, cause(ctx, err)
	}
	return ctx, c, func() { _ = c.Close(); stop() }, nil
}

// cause prefers why ctx was cancelled over the error that followed from it.
func cause(ctx context.Context, err error) error {
	var f Failure
	if errors.As(context.Cause(ctx), &f) {
		return f
	}
	return err
}

// read calls tool with the dated arguments after check has accepted the tool's definition as this
// connection lists it. pin is the last look before the arguments are sent: the server and sign-in
// may have changed since the caller took srv.
func (s *Service) read(ctx context.Context, srv mcpreg.SourceServer, tool string, args json.RawMessage, check func(def json.RawMessage) error, pin func(context.Context) error) (mcpc.Answer, error) {
	var none mcpc.Answer
	ctx, c, done, err := s.session(ctx, srv)
	if err != nil {
		return none, err
	}
	defer done()
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	// settle checks the tool in the list as it stands, fetched again when the server said it
	// changed.
	settle := func() error {
		for i := 0; ; i++ {
			def, ok := c.Tool(tool)
			if !ok {
				return Failure(ReasonNoTool)
			}
			if err := check(def); err != nil {
				return err
			}
			if !c.ListChanged() {
				return nil
			}
			if i == 2 {
				return Failure(ReasonFailed) // it does not hold still
			}
			if err := c.Reload(cctx); err != nil {
				return cause(ctx, err)
			}
		}
	}
	if err := settle(); err != nil {
		return none, err
	}
	// Nothing after it: it is the last look, at the switch too.
	if err := pin(cctx); err != nil {
		return none, err
	}
	c.LimitCall(maxCallMessage)
	a, err := c.ReadTool(cctx, tool, args)
	if err == nil && c.ListChanged() {
		// Announced while the call ran: the answer counts only if the tool is still the same.
		c.LimitCall(maxMessage)
		if err := c.Reload(cctx); err != nil {
			return none, cause(ctx, err)
		}
		if err := settle(); err != nil {
			return none, err
		}
	}
	switch {
	case err != nil:
		return none, cause(ctx, err)
	case !s.allowed():
		return none, Failure(ReasonTenantOff)
	case a.IsError:
		return none, Failure(ReasonToolError)
	case len(a.Text)+len(a.Structured) > maxResult:
		return none, Failure(ReasonTooLarge)
	}
	return a, nil
}

// bound is the last look of a Refresh: the server as it was bound, and the switch.
func (s *Service) bound(serverID, hash, signIn string) error {
	if err := s.same(serverID, hash, signIn); err != nil {
		return err
	}
	if !s.allowed() {
		return Failure(ReasonTenantOff)
	}
	return nil
}

// same reports whether the server is still as it was bound.
func (s *Service) same(serverID, hash, signIn string) error {
	srv, err := s.server(serverID)
	switch {
	case err != nil:
		return err
	case serverHash(srv.Def) != hash:
		return Failure(ReasonServer)
	case srv.SignIn != signIn:
		return Failure(ReasonSignIn)
	}
	return nil
}

// current is the last look before something is shown or published: the binding as the registry
// holds it now, then the switch, with nothing slow after it.
func (s *Service) current(serverID, hash, signIn string) (mcpreg.SourceServer, error) {
	srv, err := s.server(serverID)
	switch {
	case err != nil:
		return srv, err
	case serverHash(srv.Def) != hash:
		return srv, Failure(ReasonServer)
	case srv.SignIn != signIn:
		return srv, Failure(ReasonSignIn)
	case !s.allowed():
		return srv, Failure(ReasonTenantOff)
	}
	return srv, nil
}

// preview scans a record whole before it is cut, because a cut can hide a secret from the scan.
func (s *Service) preview(r Record) Preview {
	text := string(r.body)
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "�")
	}
	for _, part := range append([][]byte{r.body}, r.parts...) {
		if s.secret(part) {
			return Preview{Key: r.Key, Withheld: true}
		}
	}
	if rs := []rune(text); len(rs) > maxPreview {
		text = string(rs[:maxPreview]) + "…"
	}
	return Preview{Key: r.Key, Text: text}
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Delete forgets a source and its result.
func (s *Service) Delete(id string) error {
	defer sendgen.Decide()()
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	i := f.index(id)
	if i < 0 || f.Sources[i].Planned {
		return ErrNotFound
	}
	f.Sources = slices.Delete(f.Sources, i, i+1)
	if err := s.saveLocked(f); err != nil {
		return err
	}
	s.dropResult(id)
	return nil
}

// listingKey seals what a tool list was made from. A plain digest of a definition would let a
// guessed secret of it be checked outside the Agent.
var listingKey = func() (k [32]byte) {
	_, _ = rand.Read(k[:])
	return k
}()

func sealed(what, v string) string {
	m := hmac.New(sha256.New, listingKey[:])
	m.Write([]byte(digest([]byte(what), []byte(v))))
	return hex.EncodeToString(m.Sum(nil)[:16])
}

// listing is ToolView.Listed: good until the Agent restarts.
type listing struct{ server, signIn, tool string }

func (l listing) String() string { return l.server + "." + l.signIn + "." + l.tool }

func parseListing(s string) listing {
	p := strings.SplitN(s, ".", 3)
	if len(p) != 3 {
		return listing{}
	}
	return listing{p[0], p[1], p[2]}
}

// ServerView is a server the member may turn on. It names nothing of the definition that
// can hold a secret.
type ServerView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// RefreshOnly is why a source of it never runs in the daily run.
	RefreshOnly string `json:"refreshOnly,omitempty"`
	// Listed goes back when the tools are asked for: they come only from the server as this entry
	// names it.
	Listed string `json:"listed"`
}

// bindingOf is the part of a listing that stands for the server and its sign-in.
func bindingOf(srv mcpreg.SourceServer) listing {
	return listing{server: sealed("server", serverHash(srv.Def)), signIn: sealed("signin", srv.SignIn)}
}

// changed is why the server is no longer the one listed, nil when it is.
func (l listing) changed(srv mcpreg.SourceServer) error {
	switch now := bindingOf(srv); {
	case l.server != now.server:
		return Failure(ReasonServer)
	case l.signIn != now.signIn:
		return Failure(ReasonSignIn)
	}
	return nil
}

// offered lists the servers the member may turn on, by name.
func offered(all map[string]mcpreg.SourceServer) []ServerView {
	out := []ServerView{}
	for id, srv := range all {
		out = append(out, ServerView{ID: id, Name: srv.Def.Name, RefreshOnly: refreshOnly(srv.Def), Listed: bindingOf(srv).String()})
	}
	slices.SortFunc(out, func(a, b ServerView) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	return out
}

// ToolView is one tool of a server as the member picks from it.
type ToolView struct {
	Name     string `json:"name"`
	Declared string `json:"declared"`
	// Listed goes back with an allowance. It says nothing about the definitions.
	Listed string `json:"listed,omitempty"`
	// Allowed: the member's allowance is of this very definition. Outdated: it is of another, and
	// counts for nothing.
	Allowed  bool `json:"allowed,omitempty"`
	Outdated bool `json:"outdated,omitempty"`
}

// Tools lists the tools of a server. One that declares it writes cannot be allowed: it is
// listed by name so that the member sees why it is not offered. listed is ServerView.Listed, if the
// screen has one.
func (s *Service) Tools(ctx context.Context, serverID, listed string) ([]ToolView, error) {
	srv, err := s.server(serverID)
	if err != nil {
		return nil, err
	}
	// Before a connection is opened: a changed server must not even be started for this.
	if listed != "" {
		if err := parseListing(listed).changed(srv); err != nil {
			return nil, err
		}
	}
	_, c, done, err := s.session(ctx, srv)
	if err != nil {
		return nil, Failure(reasonOf(err))
	}
	defer done()
	s.mu.Lock()
	switches, err := s.loadSwitchesLocked()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	allowed := switches.Servers[serverID].Allowed
	out := []ToolView{}
	for _, name := range c.Tools() {
		def, ok := c.Tool(name)
		if !ok {
			continue
		}
		if toolMode(def) == ToolWrites {
			out = append(out, ToolView{Name: name, Declared: ToolWrites})
			continue
		}
		view := ToolView{Name: name, Declared: toolMode(def)}
		if b, err := canonical(def); err == nil {
			l := bindingOf(srv)
			l.tool = sealed("tool", digest(b))
			view.Listed = l.String()
			if was, ok := allowed[name]; ok && view.Declared == ToolUndeclared {
				view.Allowed, view.Outdated = was == digest(b), was != digest(b)
			}
		}
		out = append(out, view)
	}
	return out, nil
}
