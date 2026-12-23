package teamsx

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Finding the thread of a reply that a search named by its id alone. Graph lists a channel's threads
// with the latest activity first and can include their replies, so the thread of a reply sent at T is
// among those active since T.

const (
	// threadPage times 200, the replies Graph includes per thread, has to stay below graphMaxBody.
	threadPage = 20
	// channelPages and allPages bound the pages read for one channel and for one answer.
	channelPages = 6
	allPages     = 20
	// longThreads bounds the threads with more replies than included that are asked for one reply.
	longThreads = 5
	// hitLate allows for the time of a hit, which is seconds after the message's own (seen 2026-12-23).
	hitLate = 5 * time.Minute
)

const errNoThread = inputError("the thread of this reply was not found among the latest threads of the channel. Open the link in Teams, or ask the member for a link copied there")

type threadFinder struct {
	g        *graph
	channels map[string]*channelThreads
	pages    int
}

type channelThreads struct {
	next    string
	pages   int
	replies map[string]graphMessage
	// long are the threads whose replies are not all in replies.
	long []string
	// quiet is the latest activity on the last page read: every thread active after it is read. Zero
	// when that page does not tell.
	quiet time.Time
	err   error
}

type threadMessage struct {
	graphMessage
	// Modified also moves with an edit, a deletion and a reaction, which count for Graph's order.
	Modified string `json:"lastModifiedDateTime"`
}

type threadItem struct {
	threadMessage
	Replies []threadMessage `json:"replies"`
	More    string          `json:"replies@odata.nextLink"`
}

// reply finds the reply ref names, sent at the time given.
func (f *threadFinder) reply(ctx context.Context, ref messageRef, sent time.Time) (m graphMessage, _ error) {
	base := channelPath(ref.Team, ref.Channel) + "/messages"
	key := strings.ToLower(ref.Team) + "/" + ref.Channel
	c := f.channels[key]
	if c == nil {
		c = &channelThreads{next: graphBase + base + "?$top=" + strconv.Itoa(threadPage) + "&$expand=replies", replies: map[string]graphMessage{}}
		f.channels[key] = c
	}
	for {
		if m, ok := c.replies[ref.Message]; ok {
			return m, nil
		}
		if c.err != nil || c.next == "" || c.pages == channelPages || f.pages == allPages || !c.quiet.IsZero() && c.quiet.Before(sent.Add(-hitLate)) {
			break
		}
		f.read(ctx, c)
	}
	for _, root := range c.long[:min(len(c.long), longThreads)] {
		err := f.g.get(ctx, base+"/"+root+"/replies/"+ref.Message, &m)
		if err == nil && m.ID == ref.Message {
			return m, nil
		}
		var ge *GraphError
		if err != nil && (!errors.As(err, &ge) || ge.Status != http.StatusNotFound) {
			return m, err
		}
	}
	if c.err != nil {
		return m, c.err
	}
	return m, errNoThread
}

func (f *threadFinder) read(ctx context.Context, c *channelThreads) {
	var p page[threadItem]
	f.pages++
	c.pages++
	if c.err = f.g.getURL(ctx, c.next, &p); c.err != nil {
		return
	}
	var latest time.Time
	told := true
	for _, t := range p.Value {
		active := []string{t.Created, t.Modified}
		for _, r := range t.Replies {
			c.replies[r.ID] = r.graphMessage
			active = append(active, r.Created, r.Modified)
		}
		if t.More != "" {
			// What moved this thread up may be a reply that is not here.
			told = false
			if messageRE.MatchString(t.ID) {
				c.long = append(c.long, t.ID)
			}
		}
		for _, s := range active {
			if at, err := time.Parse(time.RFC3339, s); err == nil && at.After(latest) {
				latest = at
			}
		}
	}
	if c.quiet = latest; !told {
		c.quiet = time.Time{}
	}
	if p.Next == c.next || p.Next != "" && !onGraph(p.Next) {
		p.Next = ""
	}
	c.next = p.Next
}
