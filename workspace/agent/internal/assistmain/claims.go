package assistmain

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
)

const maxClaims = 1000

// claim says that the model call for a message was made or may have been, or that a press was taken.
type claim struct {
	ID    string `json:"id"`
	Day   string `json:"day,omitempty"`
	Press string `json:"press,omitempty"`
	// Sources: the claim is of the call for the MCP sources, the second of a summary.
	Sources bool `json:"sources,omitempty"`
}

// sources is the claim of the call for the sources that stands in the way of a summary of day and
// press: one a day, and one a press. By date and press and not by id, so that a conversation that
// started over does not call again.
func (c claims) sources(day, press string) (claim, bool) {
	i := slices.IndexFunc(c, func(x claim) bool {
		return x.Sources && (day != "" && x.Day == day || press != "" && x.Press == press)
	})
	if i < 0 {
		return claim{}, false
	}
	return c[i], true
}

// claims are kept apart from the conversation, which starts over when it is damaged, drops its oldest
// messages, and loses every field that an older Agent does not know when that one saves it.
type claims []claim

func (c claims) pressed(press string) bool {
	return press != "" && slices.ContainsFunc(c, func(x claim) bool { return x.Press == press })
}

func (c claims) day(day string) bool {
	return day != "" && slices.ContainsFunc(c, func(x claim) bool { return x.Day == day && !x.Sources })
}

func (k *Keeper) claimsPath() string { return filepath.Join(filepath.Dir(k.Path()), "claims.json") }

// claims fails on a file it cannot read in full: without a claim its call could be made again.
func (k *Keeper) claims() (claims, error) {
	b, err := os.ReadFile(k.claimsPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out claims
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err == nil && (out == nil || slices.ContainsFunc(out, func(c claim) bool { return c.ID == "" || c.Day == "" && c.Press == "" })) {
		err = errors.New("a claim is missing or does not say what it is for")
	}
	if err != nil {
		return nil, fmt.Errorf("the claims of the summaries could not be read, so no model writes one: %w", err)
	}
	return out, nil
}

func (k *Keeper) saveClaims(c claims) error {
	b, err := json.Marshal(append(claims{}, c[max(0, len(c)-maxClaims):]...)) // never null
	if err == nil {
		err = fstore.WriteFileAtomic(k.claimsPath(), b, 0o600)
	}
	if err != nil {
		return fmt.Errorf("the claims of the summaries could not be written: %w", err)
	}
	return nil
}
