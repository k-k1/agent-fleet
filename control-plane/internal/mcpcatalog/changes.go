package mcpcatalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

const (
	// maxChangesBytes caps /v0/changes.json, which can reach about 20 MiB (the Registry's
	// first publication lists every remote as added), against DefaultMaxBytes for the files
	// read whole. It is decoded as a stream and only the names are kept, so the cap bounds the
	// bytes read, not the memory held.
	maxChangesBytes = 32 << 20
	// changesTimeout bounds the request, body included: DefaultTimeout is for files of
	// kilobytes.
	changesTimeout = 60 * time.Second
	// maxChangedNames bounds the names kept; a publication naming more is treated as unreadable.
	maxChangedNames = 200_000
)

// OriginChanges is what /v0/changes.json says about one publication of mcporigin: which names
// have a remote that was added, removed or changed (tier, relativeTo, unconfirmedBy, warningBy)
// since the previous publication. Only the names are kept: a caller that re-reads a name reads
// its verdicts from the lookup.
type OriginChanges struct {
	GeneratedAt time.Time
	// Compared is false when mcporigin had no previous publication to compare against, in which
	// case Names says nothing.
	Compared bool
	// PreviousGeneratedAt is the publication this one was compared with; zero when none.
	PreviousGeneratedAt time.Time
	// RowsOmitted is set when the file says it left rows out: Names is then not every name that
	// changed.
	RowsOmitted bool
	Names       map[string]struct{}
}

// Complete reports whether Names is every name that changed since PreviousGeneratedAt.
func (c OriginChanges) Complete() bool {
	return c.Compared && !c.RowsOmitted && !c.PreviousGeneratedAt.IsZero()
}

// wireChangesInfo is info of changes.json: the info every file has, and what only this one says
// of the comparison.
type wireChangesInfo struct {
	wireInfo
	Compared bool `json:"compared"`
	Previous *struct {
		GeneratedAt string `json:"generatedAt"`
	} `json:"previous"`
	RowsOmitted json.RawMessage `json:"rowsOmitted"`
}

// omittedFlag reads a rowsOmitted value, a count or a flag, by what it says and not by its type:
// anything but absent, null, false, 0 or "" is rows left out. A shape this client does not know
// therefore reads as a gap, never as a complete list.
func omittedFlag(raw json.RawMessage) bool {
	switch string(bytes.TrimSpace(raw)) {
	case "", "null", "false", "0", `""`:
		return false
	}
	return true
}

// Changes reads /v0/changes.json. The file is decoded as a stream, so a 20 MiB publication
// costs the names it holds and not its size. Anything this client cannot vouch for is an
// error (ErrMalformed, ErrTooLarge, the transport's), and the caller falls back to reading
// every name: a list that may be incomplete must never be taken for a complete one.
func (c *OriginClient) Changes(ctx context.Context) (OriginChanges, error) {
	u, err := c.f.endpoint(nil, "v0", "changes.json")
	if err != nil {
		return OriginChanges{}, err
	}
	resp, cancel, err := c.f.open(ctx, u, true, changesTimeout)
	if err != nil {
		return OriginChanges{}, err
	}
	defer cancel()
	defer resp.Body.Close()
	return decodeChanges(&capReader{r: resp.Body, left: maxChangesBytes})
}

// capReader fails with ErrTooLarge once more than left bytes were asked for and available, so
// a body over the cap is an error, never a truncated list that decodes as far as it goes.
type capReader struct {
	r    io.Reader
	left int64
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, ErrTooLarge
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return 0, ErrTooLarge
	}
	return n, err
}

func malformedChanges(err error) error {
	if errors.Is(err, ErrTooLarge) {
		return err
	}
	var se *json.SyntaxError
	var ue *json.UnmarshalTypeError
	if errors.As(err, &se) || errors.As(err, &ue) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: changes: %v", ErrMalformed, err)
	}
	return err
}

// decodeChanges reads changes.json token by token: info and summary whole, and from changes the
// name of each row alone. The keys may come in any order.
func decodeChanges(r io.Reader) (OriginChanges, error) {
	dec := json.NewDecoder(r)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		if err == nil {
			return OriginChanges{}, fmt.Errorf("%w: changes is not an object", ErrMalformed)
		}
		return OriginChanges{}, malformedChanges(err)
	}
	var (
		out        = OriginChanges{Names: map[string]struct{}{}}
		info       *wireChangesInfo
		omittedIn  bool
		sawChanges bool
	)
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return OriginChanges{}, malformedChanges(err)
		}
		key, _ := kt.(string)
		switch key {
		case "info":
			var w wireChangesInfo
			if err := dec.Decode(&w); err != nil {
				return OriginChanges{}, malformedChanges(err)
			}
			info = &w
		case "summary":
			var w struct {
				RowsOmitted json.RawMessage `json:"rowsOmitted"`
			}
			if err := dec.Decode(&w); err != nil {
				return OriginChanges{}, malformedChanges(err)
			}
			omittedIn = omittedIn || omittedFlag(w.RowsOmitted)
		case "rowsOmitted":
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return OriginChanges{}, malformedChanges(err)
			}
			omittedIn = omittedIn || omittedFlag(raw)
		case "changes":
			sawChanges = true
			if err := decodeChangeRows(dec, out.Names); err != nil {
				return OriginChanges{}, err
			}
		default:
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return OriginChanges{}, malformedChanges(err)
			}
		}
	}
	if _, err := dec.Token(); err != nil {
		return OriginChanges{}, malformedChanges(err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return OriginChanges{}, fmt.Errorf("%w: changes: data after the object", ErrMalformed)
	}
	// A file with no rows says "changes":[]; a missing key is a file this client does not
	// understand, and must not read as a complete list of nothing.
	if !sawChanges {
		return OriginChanges{}, fmt.Errorf("%w: changes without a changes list", ErrMalformed)
	}
	if info == nil {
		return OriginChanges{}, fmt.Errorf("%w: changes without info", ErrMalformed)
	}
	oi, err := validInfo(info.wireInfo)
	if err != nil {
		return OriginChanges{}, err
	}
	out.GeneratedAt, out.Compared = oi.GeneratedAt, info.Compared
	out.RowsOmitted = omittedIn || omittedFlag(info.RowsOmitted)
	if info.Previous != nil {
		t, err := time.Parse(time.RFC3339, info.Previous.GeneratedAt)
		if err != nil {
			return OriginChanges{}, fmt.Errorf("%w: previous.generatedAt: %v", ErrMalformed, err)
		}
		out.PreviousGeneratedAt = t
	}
	return out, nil
}

// decodeChangeRows reads the array of rows after its key, adding each row's name to names. A
// name that is no lookup key (empty, or over maxIDBytes) names nothing a caller holds.
func decodeChangeRows(dec *json.Decoder, names map[string]struct{}) error {
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		if err == nil {
			return fmt.Errorf("%w: changes is not an array", ErrMalformed)
		}
		return malformedChanges(err)
	}
	for dec.More() {
		var row struct {
			Name string `json:"name"`
		}
		if err := dec.Decode(&row); err != nil {
			return malformedChanges(err)
		}
		if row.Name == "" || len(row.Name) > maxIDBytes {
			continue
		}
		if _, ok := names[row.Name]; !ok && len(names) >= maxChangedNames {
			return fmt.Errorf("%w: changes names more than %d servers", ErrTooLarge, maxChangedNames)
		}
		names[row.Name] = struct{}{}
	}
	if _, err := dec.Token(); err != nil {
		return malformedChanges(err)
	}
	return nil
}
