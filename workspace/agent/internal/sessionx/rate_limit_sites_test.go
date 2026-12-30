package sessionx

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The usage-limit resume keeps its episode, its lock and its cancellation ledger to itself. A caller
// that reads the record or takes the lock depends on the order of the writes inside, which is what
// tied move, route switch and retire to it (#7443). Add an entry point to rate_limit_lifecycle.go or
// rate_limit_readers.go instead of a name here.
var rateLimitInternals = regexp.MustCompile(`\b(RateLimitStates|rateLimitState|rateLimitEpisodeLocks?|rateLimitCleanups|rateLimitCleanupMu|recordRateLimitCancel\w*|finishRateLimitCancels?|unknownBookings|bookingOpKey|pendingRateLimitCleanups|cancelsLeavingPaused|rateLimitCancelRecorded|cancelRateLimitSchedule)\b`)

func TestRateLimitInternalsStayInTheirFiles(t *testing.T) {
	root := writeSitesModuleRoot(t)
	inside := 0
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		own := strings.HasPrefix(filepath.Base(p), "rate_limit_")
		for i, ln := range strings.Split(string(b), "\n") {
			code, _, _ := strings.Cut(ln, "//")
			name := rateLimitInternals.FindString(code)
			switch {
			case name == "":
			case own:
				inside++
			default:
				t.Errorf("%s:%d uses %s of the usage-limit resume: %s", p, i+1, name, strings.TrimSpace(ln))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if inside == 0 {
		t.Fatal("the scan found none of the names in the family's own files: it reads nothing, or they were renamed")
	}
}
