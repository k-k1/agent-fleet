package teamsx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// Posting to a channel (ADR 0154 decision 5). The member approves each post on a card, and an
// approval starts exactly one request: Graph has no idempotency for these calls, so nothing here
// ever sends a second one, and an outcome that is not known is reported as such.

const (
	postMaxRequest = 256 << 10
	// postMaxUnits is the limit of the text as it is sent (postHTML), in UTF-16 units. Teams refuses a message of about 28 KB,
	// counted in UTF-16 with what it adds itself.
	postMaxUnits   = 12_000
	postMaxSubject = 200
	postTimeout    = 30 * time.Second
	postPrepare    = 45 * time.Second
	rootExcerpt    = 300
)

// postClient sends a post once: no redirect, and no pooled connection, whose loss would leave it
// open whether the request arrived.
var postClient = &http.Client{
	Timeout:       postTimeout,
	Transport:     postTransport(),
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func postTransport() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableKeepAlives = true
	return t
}

type postIn struct {
	Tool    string `json:"tool"`
	Link    string `json:"link"`
	Team    string `json:"team"`
	Channel string `json:"channel"`
	Message string `json:"message"`
	Subject string `json:"subject"`
	Text    string `json:"text"`
	// Files are absolute paths in the workspace.
	Files []string `json:"files"`
}

type postOut struct {
	Posted bool   `json:"posted"`
	ID     string `json:"id"`
	Link   string `json:"link,omitempty"`
	// Files are the names the attached files got in the channel.
	Files []string `json:"files,omitempty"`
}

// The tools that post. The name decides what is allowed in the request, so a reply that lost its
// thread cannot become a new post.
const (
	ToolPost  = "post_message"
	ToolReply = "reply_to_thread"
	// ToolNothing is offered to a scheduled run that may post without a card.
	ToolNothing = "nothing_to_post"
	// ToolReplies asks the member to allow the replies to a watch's mentions beforehand.
	ToolReplies = "allow_replies"
)

// postError is a refusal of Agent Fleet itself, already worded: mostly an ending without a post, or
// without knowing of one.
type postError refusal

func (e postError) Error() string { return e.msg }

var (
	errPostingOff = postError{http.StatusForbidden, "teams_posting_off", "posting to Teams is switched off for this tenant. Only a tenant administrator can allow it. Nothing was posted"}
	errNoPost     = postError{http.StatusForbidden, "teams_posting_not_granted", "the member's Teams sign-in does not include posting. If the tenant allows posting, the member has to connect Teams again in Settings. Nothing was posted"}
	errDeclined   = postError{http.StatusConflict, "teams_post_declined", "the member declined this post. Nothing was posted. Do not ask again unless the member tells you to"}
	errNoAnswer   = postError{http.StatusConflict, "teams_post_unanswered", "nobody answered the confirmation in time. Nothing was posted"}
	errClosed     = postError{http.StatusConflict, "teams_post_closed", "the Teams connection changed while the post waited for confirmation. Nothing was posted"}
	errGone       = postError{http.StatusRequestTimeout, "teams_post_cancelled", "the call was cancelled while the post waited for confirmation. Nothing was posted"}
	errTwice      = postError{http.StatusConflict, "teams_post_waiting", "the same post is already waiting for the member's confirmation"}
	errNotVouched = postError{http.StatusForbidden, "teams_post_not_permitted", "Agent Fleet could not tell that this call came from the scheduled run itself. Nothing was posted"}
	errUnknown    = postError{http.StatusBadGateway, "teams_post_unknown", "the post may or may not have arrived: Microsoft's answer was lost. Do NOT send it again. Tell the member to look in the channel"}
)

// holdPost puts the card to the member; a test replaces it.
var holdPost = mcpreg.HoldPost

// waiting are the posts on a card now, so a client that gave up on a call and repeats it does not
// put the same post to the member twice.
var waiting sync.Map

// HandlePost — POST /connections/teams/post, for `mcp-run teams`. It answers once the post was sent
// or the card ended another way.
func HandlePost(w http.ResponseWriter, r *http.Request) { answerSend(w, r, post) }

func answerSend[T any](w http.ResponseWriter, r *http.Request, do func(*http.Request, T) (postOut, error)) {
	answerCall(w, r, do)
}

func answerCall[T, O any](w http.ResponseWriter, r *http.Request, do func(*http.Request, T) (O, error)) {
	r.Body = http.MaxBytesReader(w, r.Body, postMaxRequest)
	var in T
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	// The body is read to its end here, or the server would not notice the caller leaving.
	_, _ = io.Copy(io.Discard, r.Body)
	out, err := do(r, in)
	if err != nil {
		e := describe(err)
		httpx.WriteErr(w, e.status, e.code, e.msg)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func post(r *http.Request, in postIn) (postOut, error) {
	subject, text, err := checkText(in)
	if err != nil {
		return postOut{}, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), postPrepare)
	defer cancel()
	g, err := newGraph(ctx)
	if err != nil {
		return postOut{}, err
	}
	if err := mayPost(ctx, g.grant); err != nil {
		return postOut{}, err
	}
	ref, err := postTarget(in, g.grant.DirectoryID)
	if err != nil {
		return postOut{}, err
	}
	if name, verified := callerSession(r); name != "" {
		if run, open := openRun(name); open {
			if !verified {
				return postOut{}, errNotVouched
			}
			if len(in.Files) > 0 {
				return postOut{}, errFilesRun
			}
			return postPermitted(r, g, ref, name, run, subject, text)
		}
		if n, open := openNotice(name); open && verified && in.Tool == ToolReply && len(in.Files) == 0 {
			// Anything the member did not allow for this turn is put to them below, like every post.
			if out, tried, err := replyPermitted(r, g, ref, name, n, text); tried {
				return out, err
			}
		}
	}
	var files []attachment
	var to folder
	if len(in.Files) > 0 {
		if err := mayAttach(ctx, g.grant); err != nil {
			return postOut{}, err
		}
		if files, err = readFiles(in.Files); err != nil {
			return postOut{}, err
		}
		if to, err = filesFolder(ctx, g, ref); err != nil {
			return postOut{}, err
		}
	}
	card, err := describeTarget(ctx, g, ref)
	if err != nil {
		return postOut{}, err
	}
	card.Account = accountLabel(&g.grant)
	card.Subject, card.Text, card.HTML, card.Files = subject, text, postHTML(text), held(files)

	key := strings.Join([]string{card.TeamID, card.ChannelID, card.RootID, subject, text}, "\x00")
	for _, f := range files {
		key += "\x00" + f.Path + string(f.sum[:])
	}
	done, err := waitOnce(key)
	if err != nil {
		return postOut{}, err
	}
	defer done()
	held, err := askMember(r, in.Tool, struct {
		Team    string            `json:"team"`
		Channel string            `json:"channel"`
		ReplyTo string            `json:"replyTo,omitempty"`
		Subject string            `json:"subject,omitempty"`
		Text    string            `json:"text"`
		Files   []mcpreg.HeldFile `json:"files,omitempty"`
	}{card.Team, card.Channel, card.RootID, subject, text, card.Files}, card)
	if err != nil {
		return postOut{}, err
	}

	// Approved: the caller leaving no longer stops it, or the member's yes would be lost unsaid.
	ctx, cancel = context.WithTimeout(context.WithoutCancel(r.Context()), sendBudget(len(files)))
	defer cancel()
	now, err := sameSignIn(ctx, g.grant)
	if err != nil {
		return postOut{}, err
	}
	if err := mayPost(ctx, now); err != nil {
		return postOut{}, err
	}
	var refs []uploaded
	if len(files) > 0 {
		if err := mayAttach(ctx, now); err != nil {
			return postOut{}, err
		}
		if refs, err = upload(ctx, now, to, files); err != nil {
			return postOut{}, leftBehind(err, refs)
		}
	}
	out, _, err := send(ctx, now, card, refs, held.ID, false, nil)
	return out, leftBehind(err, refs)
}

// waitOnce takes key, which makes two calls the same post, until done: through the send, so that a
// repeated call cannot ask again while the first one is on its way.
func waitOnce(key string) (done func(), _ error) {
	if _, dup := waiting.LoadOrStore(key, true); dup {
		return nil, errTwice
	}
	return func() { waiting.Delete(key) }, nil
}

// askMember puts the card to the member and returns without an error only when they approved it. args
// is the call for a Console that does not know posts.
func askMember(r *http.Request, tool string, args any, card mcpreg.HeldPost) (mcpreg.PendingElicitation, error) {
	var none mcpreg.PendingElicitation
	raw, err := json.Marshal(args)
	if err != nil {
		return none, err
	}
	server := mcpreg.ServerDef{ID: mcpreg.BuiltinTeams, Name: mcpreg.BuiltinTeams, Label: "Microsoft Teams"}
	end, held, err := holdPost(r, server, tool, raw, card)
	if err != nil {
		return none, postError{http.StatusConflict, "teams_post_not_asked", err.Error()}
	}
	switch end {
	case mcpreg.HoldApproved:
		return held, nil
	case mcpreg.HoldDeclined:
		return none, errDeclined
	case mcpreg.HoldTimedOut:
		return none, errNoAnswer
	case mcpreg.HoldClosed:
		return none, errClosed
	}
	return none, errGone
}

// sameSignIn is the grant to send with, if it is still the one the card named.
func sameSignIn(ctx context.Context, shown secrets.TeamsGrant) (secrets.TeamsGrant, error) {
	now, err := Token(ctx)
	if err == nil && now.SignInID != shown.SignInID {
		err = errClosed
	}
	return now, err
}

// sendBudget is the time after an approval.
func sendBudget(files int) time.Duration {
	d := renewBudget + postTimeout + 20*time.Second
	if files > 0 {
		d += uploadBudget
	}
	return d
}

func checkText(in postIn) (subject, text string, _ error) {
	text = strings.TrimSpace(strings.ReplaceAll(in.Text, "\r\n", "\n"))
	subject = strings.TrimSpace(in.Subject)
	bad := func(s string, breaks bool) bool {
		return !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool {
			return unicode.IsControl(r) && !(breaks && (r == '\n' || r == '\t'))
		})
	}
	switch {
	case text == "":
		return "", "", inputError("text is empty")
	case bad(text, true) || bad(subject, false):
		return "", "", inputError("text and subject must not contain control characters")
	case len(utf16.Encode([]rune(postHTML(text)))) > postMaxUnits:
		return "", "", inputError(fmt.Sprintf("text is too long for one Teams message; keep it well under %d characters. Formatting counts too: a line break as 4, a web address more than twice", postMaxUnits))
	case utf8.RuneCountInString(subject) > postMaxSubject:
		return "", "", inputError(fmt.Sprintf("subject must be at most %d characters", postMaxSubject))
	}
	return subject, text, nil
}

func postTarget(in postIn, directory string) (messageRef, error) {
	ref := messageRef{Team: in.Team, Channel: in.Channel, Message: in.Message}
	switch in.Tool {
	case ToolPost:
		if in.Link != "" || in.Message != "" {
			return ref, inputError("post_message starts a new thread and takes no message; to answer in a thread use reply_to_thread")
		}
		if err := checkTeam(ref.Team); err != nil {
			return ref, err
		}
		return ref, checkChannel(ref.Channel)
	case ToolReply:
		if in.Subject != "" {
			return ref, inputError("a reply has no subject")
		}
		if in.Link == "" {
			return ref, ref.check()
		}
		if ref != (messageRef{}) {
			return ref, inputError("give either link, or team, channel and message")
		}
		return parseLink(in.Link, directory)
	}
	return ref, inputError("unknown tool")
}

// tenantApp is the tenant's app as the Control Plane states it now. A grant given earlier does not
// follow the tenant's switches, so they are asked for on each use.
type tenantApp struct {
	ClientID    string `json:"clientId"`
	DirectoryID string `json:"directoryId"`
	Post        bool   `json:"post"`
	Mentions    bool   `json:"mentions"`
	Files       bool   `json:"files"`
	Chats       bool   `json:"chats"`
	Unattended  bool   `json:"unattended"`
}

func readApp(ctx context.Context) (app tenantApp, err error) {
	err = callBridge(ctx, http.MethodGet, "/internal/teams/app", nil, &app)
	return app, err
}

func (a tenantApp) gave(g secrets.TeamsGrant) bool {
	return a.ClientID == g.ClientID && a.DirectoryID == g.DirectoryID
}

// mayPost checks the grant and the tenant's switch.
func mayPost(ctx context.Context, g secrets.TeamsGrant) error {
	if !hasScope(g.Scope, postScope) {
		return errNoPost
	}
	app, err := readApp(ctx)
	var be *BridgeError
	switch {
	case errors.As(err, &be) && be.Code == "not_configured":
		return errPostingOff
	case err != nil:
		return postError{http.StatusBadGateway, "teams_post_not_checked", "Agent Fleet could not check whether posting is allowed. Nothing was posted"}
	case !app.Post:
		return errPostingOff
	case !app.gave(g):
		return ErrSignInAgain
	}
	return nil
}

// excerpt is enough of s to recognise a thread by, and says when there is more.
func excerpt(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= rootExcerpt {
		return s
	}
	return strings.TrimSpace(clip(s, rootExcerpt)) + "…"
}

// describeTarget reads the names the member decides on from Graph, never from the caller. A reply
// always goes to the root of its thread.
func describeTarget(ctx context.Context, g *graph, ref messageRef) (mcpreg.HeldPost, error) {
	card := mcpreg.HeldPost{TeamID: ref.Team, ChannelID: ref.Channel}
	var team, channel struct {
		Name       string `json:"displayName"`
		Membership string `json:"membershipType"`
	}
	if err := g.get(ctx, "/teams/"+ref.Team+"?$select=id,displayName", &team); err != nil {
		return card, err
	}
	if err := g.get(ctx, channelPath(ref.Team, ref.Channel)+"?$select=id,displayName,membershipType", &channel); err != nil {
		return card, err
	}
	card.Team, card.Channel = clip(team.Name, 300), clip(channel.Name, 300)
	// An unfamiliar kind is shown as shared too: that is the careful reading of it.
	card.Shared = channel.Membership != "standard" && channel.Membership != "private"
	if ref.Message == "" {
		return card, nil
	}
	root, err := findRoot(ctx, g, ref)
	if err != nil {
		return card, err
	}
	if root.Deleted != "" {
		return card, inputError("the thread's first message was deleted, so there is nothing to reply to")
	}
	m := root.out()
	card.RootID, card.RootFrom = root.ID, clip(m.From, 300)
	card.RootSubject = excerpt(m.Subject)
	// The subject heads the text too: a Console that does not know RootSubject shows only the text.
	card.RootText = strings.TrimSpace(card.RootSubject + "\n" + excerpt(m.Text))
	if card.RootText == "" {
		card.RootText = "—"
	}
	return card, nil
}

// sending is how a send ended: the state of its record, and Graph's status when it answered.
type sending struct {
	state  string
	status int
}

// reason is the ending as the Control Plane keeps it.
func (s sending) reason() string {
	switch {
	case s.status != 0:
		return fmt.Sprintf("graph_%d", s.status)
	case s.state == postUnknown:
		return "no_answer"
	}
	return "unreachable"
}

// fileRef is Graph's attachment of a file that is already in SharePoint.
type fileRef struct {
	ID          string `json:"id"`
	ContentType string `json:"contentType"`
	ContentURL  string `json:"contentUrl"`
	Name        string `json:"name"`
}

// send starts the one request of an approval, or of a claim, with the files that are in the channel's
// folder by now. For a claim, leaving is called when the
// request is about to leave, and settled says that the Control Plane tells the member of an unknown
// outcome. The record comes first: without it a crash during the request would leave
// nobody knowing that a post may be there.
func send(ctx context.Context, g secrets.TeamsGrant, card mcpreg.HeldPost, files []uploaded, id string, settled bool, leaving func()) (postOut, sending, error) {
	unsent := sending{state: postFailed}
	body, err := messageBody(card, files)
	if err != nil {
		return postOut{}, unsent, err
	}
	u := graphBase
	switch {
	case card.TeamID == chatTeam || card.ChannelID == selfChat:
		u += chatPath(card.ChannelID) + "/messages"
		if card.RootID != "" {
			u += "/replyWithQuote"
			if body, err = json.Marshal(quoteReply{[]string{card.RootID}, body}); err != nil {
				return postOut{}, unsent, err
			}
		}
	default:
		u += channelPath(card.TeamID, card.ChannelID) + "/messages"
		if card.RootID != "" {
			u += "/" + card.RootID + "/replies"
		}
	}
	rec := postRecord{ID: id, Account: g.ObjectID, Directory: g.DirectoryID, Team: card.TeamID, Channel: card.ChannelID, Root: card.RootID, At: time.Now().Unix(), State: postOpen, Permitted: settled}
	if err := putRecord(rec); err != nil {
		log.Printf("teams post: the record could not be stored: %v", err)
		return postOut{}, unsent, postError{http.StatusInternalServerError, "teams_post_not_recorded", "the workspace could not store its record of the post. Nothing was posted"}
	}
	if leaving != nil {
		leaving()
	}
	out, sent, err := sendOnce(ctx, g.AccessToken, u, body)
	rec.State, rec.MessageID = sent.state, out.ID
	if out.Posted {
		for _, f := range files {
			out.Files = append(out.Files, f.name)
		}
	}
	// The member is told first: a record still open is told again at the next start, a closed one never.
	if sent.state == postUnknown && noticeUnknown(rec) != nil {
		return out, sent, err
	}
	if perr := putRecord(rec); perr != nil {
		log.Printf("teams post: the outcome could not be stored: %v", perr)
	}
	return out, sent, err
}

func sendOnce(ctx context.Context, token, u string, body []byte) (postOut, sending, error) {
	// Until a connection is up nothing can have left; from then on it may have.
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return postOut{}, sending{state: postFailed}, err
	}
	// Without GetBody the transport cannot send the body a second time on its own.
	req.GetBody = nil
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := postClient.Do(req)
	if err != nil {
		if connected.Load() {
			return postOut{}, sending{state: postUnknown}, errUnknown
		}
		return postOut{}, sending{state: postFailed}, errUnreachable
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusOK:
		// The status alone says it is there; an answer cut short only costs the link.
		var m graphMessage
		_ = json.Unmarshal(b, &m)
		return postOut{Posted: true, ID: m.ID, Link: m.WebURL}, sending{postSent, resp.StatusCode}, nil
	case resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout:
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		return postOut{}, sending{postFailed, resp.StatusCode}, postError{http.StatusBadGateway, "teams_post_refused",
			fmt.Sprintf("Microsoft refused the post (%d %s). Nothing was posted", resp.StatusCode, clip(e.Error.Code, 100))}
	}
	// A server error can come after the message was stored.
	return postOut{}, sending{postUnknown, resp.StatusCode}, errUnknown
}

type toolsOut struct {
	Post bool `json:"post"`
	// Run: the session is a scheduled run that may post without a card, to a channel or to the own chat.
	Run bool `json:"run,omitempty"`
	// Mentions: the search for mentions works.
	Mentions bool `json:"mentions,omitempty"`
	// Files: a post that waits for a card can carry files.
	Files bool `json:"files,omitempty"`
	// Chats: chats can be listed and read; Self: the member's own chat takes messages.
	Chats bool `json:"chats,omitempty"`
	Self  bool `json:"self,omitempty"`
	// ChatSend: other chats take messages that wait for a card.
	ChatSend bool `json:"chatSend,omitempty"`
	// Replies: the member can allow replies to the mentions of a watch beforehand.
	Replies bool `json:"replies,omitempty"`
}

// HandleTools — GET /connections/teams/tools: whether to offer the tools that post, and the search. A
// tenant that does not allow one never shows it to a session.
func HandleTools(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	data, err := secrets.LoadContext(ctx)
	var out toolsOut
	if err == nil && data.Teams != nil && !data.Teams.SignInAgain {
		if app, err := readApp(ctx); err == nil && app.gave(*data.Teams) {
			out.Post = app.Post && hasScope(data.Teams.Scope, postScope)
			out.Files = out.Post && app.Files && hasScope(data.Teams.Scope, filesScope)
			out.Chats = app.Chats && hasScope(data.Teams.Scope, chatReadScope)
			out.Self = app.Chats && hasScope(data.Teams.Scope, chatSendScope)
			out.Mentions = app.Mentions && hasScope(data.Teams.Scope, searchScope)
			out.Replies = out.Post && app.Unattended
		}
	}
	if out.Post || out.Self {
		// The tools are listed while the session starts, before the turn that makes the run usable.
		name, verified := callerSession(r)
		run, armed := runs.Read(name)
		out.Run = name != "" && verified && armed && !run.Closed && !status.FirstTurnOver(run.SID)
		out.Files = out.Files && !out.Run
		out.ChatSend = out.Chats && out.Self && !out.Run
		out.Replies = out.Replies && !out.Run && verified && Watches != nil && Watches.TellsTurns(name)
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
