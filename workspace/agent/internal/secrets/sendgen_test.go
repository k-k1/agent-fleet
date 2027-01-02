package secrets

import (
	"errors"
	"os"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// A draft is judged from the registrations and sign-ins of this store, so a write of it moves the
// mark, one that fails too.
func TestAStoreWriteMovesTheDraftMark(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	was := writeTemp
	t.Cleanup(func() { writeTemp = was })
	for _, fail := range []bool{false, true} {
		if fail {
			writeTemp = func(*os.File, []byte) (int, error) { return 0, errors.New("disk full") }
		}
		mark := sendgen.Now()
		err := Update(func(*Data) error { return nil })
		if (err != nil) != fail {
			t.Fatalf("fail=%v: %v", fail, err)
		}
		if mark.Stayed() || sendgen.UnderWay() {
			t.Errorf("fail=%v: stayed %v, under way %v", fail, mark.Stayed(), sendgen.UnderWay())
		}
	}
}
