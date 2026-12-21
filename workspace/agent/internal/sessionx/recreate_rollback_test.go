package sessionx

// What a recreate whose successor fails to launch gives back of the old slot (#6306): its held
// input, and nothing it did not take (a slot that was on the shelf already stays there).

import (
	"errors"
	"net/http"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func recreateRollbackEnv(t *testing.T, name string, archived bool) {
	t.Helper()
	home := writebackEnv(t)
	m := session.Meta{Name: name, Dir: home, Kind: session.KindClaude}
	if archived {
		markArchived(&m)
	}
	session.WriteMeta(m)
	holdPeerMessage(t, name)
	t.Cleanup(func() { agents.DropHeld(name, agents.DropArchived) })
}

func TestFailedRecreateKeepsTheOldSlotsHeldInput(t *testing.T) {
	const name = "recrheld1"
	recreateRollbackEnv(t, name, false)
	stubRecreateLaunch(t, errors.New("no tmux today"))

	if w := callHandler(HandleRecreateSession, http.MethodPost, name, ""); w.Code == http.StatusOK {
		t.Fatalf("recreate = 200, want the launch failure")
	}
	if cur, _ := session.ReadMeta(name); cur.Archived {
		t.Fatal("the old slot stayed on the shelf")
	}
	if n := agents.HeldCount(name); n != 1 {
		t.Fatalf("held input of the restored slot = %d, want 1", n)
	}
}

// A launched successor is what ends the old slot's held input: nothing starts the slot again to
// deliver it.
func TestRecreateDropsTheOldSlotsHeldInputOnceTheSuccessorLaunched(t *testing.T) {
	const name = "recrheld2"
	recreateRollbackEnv(t, name, false)
	stubRecreateLaunch(t, nil)

	if w := callHandler(HandleRecreateSession, http.MethodPost, name, ""); w.Code != http.StatusOK {
		t.Fatalf("recreate = %d %s", w.Code, w.Body)
	}
	if n := agents.HeldCount(name); n != 0 {
		t.Fatalf("held input of the shelved slot = %d, want 0", n)
	}
}

func TestFailedRecreateLeavesAShelvedSourceOnTheShelf(t *testing.T) {
	const name = "recrshelf1"
	recreateRollbackEnv(t, name, true)
	stubRecreateLaunch(t, errors.New("no tmux today"))

	if w := callHandler(HandleRecreateSession, http.MethodPost, name, ""); w.Code == http.StatusOK {
		t.Fatalf("recreate = 200, want the launch failure")
	}
	cur, ok := session.ReadMeta(name)
	if !ok || !cur.Archived {
		t.Fatalf("a slot that was shelved before the recreate was put on the active list: %+v", cur)
	}
	if shelvedProvisionally(name) {
		t.Fatal("the failed recreate still holds the provisional shelf mark")
	}
}
