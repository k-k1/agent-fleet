package sessionx

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The Console's composer sends through /turn. A pane whose input box is not the conversation's
// takes the text as something else there too, so /turn answers as /input does.
func TestTurnRefusesAPaneThatTakesTheTextAsSomethingElse(t *testing.T) {
	for frame, want := range map[string]string{
		"modal_rate_limit.txt":           "rate_limit_modal",
		"agents_rail_agent_selected.txt": "agents_view",
		"agents_rail_scrolled.txt":       "agents_view",
	} {
		for _, op := range []string{"start", "steer"} {
			for _, confirm := range []string{"", `,"confirm_submit":true`} {
				t.Run(want+" "+op+confirm, func(t *testing.T) {
					withTempHome(t)
					isolateAgentConfigDirs(t)
					t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
					b, err := os.ReadFile(filepath.Join("..", "tmuxx", "testdata", "footers", frame))
					if err != nil {
						t.Fatal(err)
					}
					typed := inputPane{frame: string(b)}.install(t)
					t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
					session.WriteMeta(session.Meta{Name: "turn_guard", Dir: t.TempDir(), Kind: session.KindClaude})
					rec := postTurn(t, "turn_guard", `{"op":"`+op+`","prompt":"go on"`+confirm+`}`)
					if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"`+want+`"`) {
						t.Errorf("%d %s, want 409 %s", rec.Code, strings.TrimSpace(rec.Body.String()), want)
					}
					if got := strings.Join(typed(), "\n"); strings.Contains(got, "buffer") {
						t.Errorf("the prompt was typed:\n%s", got)
					}
				})
			}
		}
	}
}

// A stopped session that a retire marked says so to a message, as on /input: the Console then tells
// the member to start it first. A stop has nothing to stop there and stays not_running.
func TestTurnToAStoppedTerminalSession(t *testing.T) {
	for _, c := range []struct{ op, retiredAt, want string }{
		{"start", "", "not_running"},
		{"start", "2026-12-01T00:00:00Z", "session_retired"},
		{"steer", "2026-12-01T00:00:00Z", "session_retired"},
		{"interrupt", "2026-12-01T00:00:00Z", "not_running"},
	} {
		t.Run(c.op+" "+c.want, func(t *testing.T) {
			withTempHome(t)
			inputPane{stopped: true}.install(t)
			t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
			session.WriteMeta(session.Meta{Name: "turn_stopped", Dir: t.TempDir(), Kind: session.KindClaude, RetiredAt: c.retiredAt})
			rec := postTurn(t, "turn_stopped", `{"op":"`+c.op+`","prompt":"go on"}`)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"`+c.want+`"`) {
				t.Errorf("%d %s, want 409 %s", rec.Code, strings.TrimSpace(rec.Body.String()), c.want)
			}
		})
	}
}
