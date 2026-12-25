package sessionx

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

func rateLimitResumePrompt() string {
	return rateLimitResumePromptFor(uiprefs.Locale())
}

func rateLimitResumePromptFor(locale string) string {
	return rateLimitResumeNotice + rateLimitResumeBodyFor(locale)
}

// The resume reaches the session behind the notice line, in both locales and whether the session
// was started by its user or by a message queue (whose first prompt is a queue envelope): without
// the line the nudge reads as the member's own instruction.
func TestRateLimitResumeInputCarriesTheNotice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		queued bool
		prompt string
	}{
		{"user session ja", false, rateLimitResumeBodyFor("ja")},
		{"user session en", false, rateLimitResumeBodyFor("en")},
		{"queue session previous CP", true, rateLimitResumePromptFor("en")},
		{"queue session older Agent", true, rateLimitResumeBodies[3]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, m := useOriginFake(t, "resume_dst")
			if tc.queued {
				m.Origin, m.QueueCategoryID = session.OriginQueue, "cat-1"
				session.WriteMeta(m)
			}
			const id = "sch_resume"
			resumeAt := time.Now().UTC().Format(time.RFC3339)
			if err := RateLimitStates.Write(m.Name, rateLimitState{ScheduleID: id, ResumeAt: resumeAt}); err != nil {
				t.Fatal(err)
			}
			send := func(scheduleID string) string {
				t.Helper()
				body, _ := json.Marshal(map[string]string{"prompt": tc.prompt, "source": "schedule", "schedule_id": scheduleID})
				if rec := postInput(t, m.Name, string(body)); rec.Code != http.StatusOK {
					t.Fatalf("status %d %s", rec.Code, rec.Body.String())
				}
				return h.next(t).Prompt
			}
			if got := send("sch_other"); got != tc.prompt {
				t.Fatalf("different booking's prompt changed: %q", got)
			}
			if got := notice.List(); len(got) != 0 {
				t.Fatalf("different booking raised notices: %+v", got)
			}
			want := rateLimitResumeNotice + strings.TrimPrefix(tc.prompt, rateLimitResumeNotice)
			if got := send(id); got != want {
				t.Fatalf("injected %q, want %q", got, want)
			}
			if got := notice.List(); len(got) != 1 || got[0].Kind != rateLimitNoticeResumed || got[0].Payload["resumeAt"] != resumeAt {
				t.Fatalf("matching booking notices: %+v", got)
			}
		})
	}
}

func TestTerminalRateLimitResumeNoticeMatchesTheDeliveredBooking(t *testing.T) {
	withTempHome(t)
	bin, config := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	m := rlMeta()
	m.Dir = t.TempDir()
	session.WriteMeta(m)
	const id = "sch_resume"
	if err := RateLimitStates.Write(m.Name, rateLimitState{ScheduleID: id}); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(config, "projects", "p", session.UUID(m.Dir, m.Name)+".jsonl")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AF_TEST_RESUME_LOG", logPath)
	logLine, err := json.Marshal(map[string]any{
		"type":    "user",
		"message": map[string]string{"role": "user", "content": rateLimitResumePromptFor("en")},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AF_TEST_RESUME_TURN", string(logLine))
	script := `#!/bin/sh
case "$1" in
  list-panes) printf '1 %%3\n' ;;
  load-buffer) /bin/cat > /dev/null ;;
  send-keys)
    case "$*" in
      *" Enter") printf '%s\n' "$AF_TEST_RESUME_TURN" >> "$AF_TEST_RESUME_LOG" ;;
    esac ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, prompt string
		notices    int
	}{
		{"sch_other", rateLimitResumePromptFor("en"), 0},
		{id, rateLimitResumeBodyFor("en"), 1},
	} {
		body, _ := json.Marshal(map[string]any{"prompt": tc.prompt, "source": "schedule", "schedule_id": tc.id, "confirm": true})
		if rec := postInput(t, m.Name, string(body)); rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d %s", tc.id, rec.Code, rec.Body.String())
		}
		if got := notice.List(); len(got) != tc.notices || tc.notices == 1 && got[0].Kind != rateLimitNoticeResumed {
			t.Fatalf("%s: notices = %+v, want %d resumed notices", tc.id, got, tc.notices)
		}
	}
}

// Wordings booked before the notice line still count as a resume (a booking spans an upgrade).
func TestRateLimitResumeRecognisesTheUnprefixedWording(t *testing.T) {
	for _, l := range []string{"ja", "en"} {
		if !isRateLimitResumePrompt(rateLimitResumeBodyFor(l)) {
			t.Errorf("%s: the headerless wording is not recognised", l)
		}
	}
}

// A CP without the dedicated route answers 404 or 405 for it; the booking then goes the old way.
// Any other failure is not retried on the generic route, which could create a second row.
func TestCreateRateLimitScheduleFallsBackOnlyWhenTheRouteIsAbsent(t *testing.T) {
	m := rlMeta()
	for _, tc := range []struct {
		name      string
		status    int
		wantPaths []string
	}{
		{"route absent 404", 404, []string{"/internal/schedules/limit-resume", "/internal/schedules"}},
		{"route absent 405", 405, []string{"/internal/schedules/limit-resume", "/internal/schedules"}},
		{"server error", 500, []string{"/internal/schedules/limit-resume"}},
		{"forbidden", 403, []string{"/internal/schedules/limit-resume"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			var legacy map[string]any
			prev := scheduleDo
			t.Cleanup(func() { scheduleDo = prev })
			scheduleDo = func(method, path string, body []byte) (string, error) {
				paths = append(paths, path)
				if path == "/internal/schedules/limit-resume" {
					return "", &mcpx.CPScheduleError{Status: tc.status}
				}
				_ = json.Unmarshal(body, &legacy)
				return `{"id":"sch_1"}`, nil
			}
			id, err := createRateLimitSchedule(m, time.Now().Add(time.Hour), "")
			if strings.Join(paths, ",") != strings.Join(tc.wantPaths, ",") {
				t.Fatalf("calls %v, want %v", paths, tc.wantPaths)
			}
			if len(tc.wantPaths) == 2 {
				if err != nil || id != "sch_1" || legacy["reuse_target"] != m.Name || legacy["session_mode"] != "reuse" ||
					legacy["prompt"] != rateLimitResumeBodyFor(uiprefs.Locale()) || !isRateLimitResumePrompt(legacy["prompt"].(string)) {
					t.Fatalf("fallback id=%q err=%v body=%v", id, err, legacy)
				}
			} else if err == nil {
				t.Fatal("a failure other than a missing route was swallowed")
			}
		})
	}
}
