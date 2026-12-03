package mcpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// CPScheduleGet hands back the status itself and reports a body that did not arrive whole: a caller
// acting on the answer (the usage-limit resume's outcome) must not read a fragment as one.
func TestCPScheduleGetReportsStatusAndAWholeBodyOnly(t *testing.T) {
	const answer = `{"schedule_id":"sch_1","outcome":"fired"}`
	stop := make(chan struct{})
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/internal/schedules/sch_1/outcome":
			_, _ = w.Write([]byte(answer))
		case "/accepted":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(answer))
		case "/cut":
			// Declare more than is sent, then drop the connection after a complete JSON object.
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 4096\r\n\r\n" + answer)
			_ = buf.Flush()
			_ = conn.Close()
		case "/stall-at-cap":
			// Exactly the cap, then nothing more and no end until the test is over.
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 2097152\r\n\r\n" + strings.Repeat(" ", 1<<20))
			_ = buf.Flush()
			<-stop
			_ = conn.Close()
		case "/huge":
			_, _ = w.Write([]byte(strings.Repeat(" ", 1<<20) + answer))
		}
	}))
	t.Cleanup(cp.Close)
	t.Cleanup(func() { close(stop) }) // runs before cp.Close: frees the stalled handler
	t.Setenv("AF_CP_BASE_URL", "http://cp.invalid")
	t.Setenv("AF_CP_INTERNAL_URL", cp.URL)
	t.Setenv("AF_SCHEDULE_TOKEN", "tok")

	if code, body, err := CPScheduleGet("/internal/schedules/sch_1/outcome", 5*time.Second); err != nil || code != 200 || body != answer {
		t.Errorf("whole answer: %d %q %v", code, body, err)
	}
	if code, _, err := CPScheduleGet("/accepted", 5*time.Second); err != nil || code != http.StatusAccepted {
		t.Errorf("202: %d %v, want the status handed back", code, err)
	}
	if _, body, err := CPScheduleGet("/cut", 5*time.Second); err == nil {
		t.Errorf("a body cut off after %q came back without an error", body)
	}
	if _, _, err := CPScheduleGet("/huge", 5*time.Second); err == nil {
		t.Error("a body past the cap came back without an error")
	}
	// CPScheduleDo stops reading at the cap as it always did: a CP that stalls right there does not
	// hold a booking call until its timeout.
	start := time.Now()
	if b, err := CPScheduleDo(http.MethodGet, "/stall-at-cap", nil); err != nil || len(b) != 1<<20 {
		t.Errorf("CPScheduleDo stalled at the cap: len=%d err=%v", len(b), err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("CPScheduleDo waited %s past the cap", d)
	}
	// CPScheduleDo keeps answering as before: the capped body, no error.
	if b, err := CPScheduleDo(http.MethodGet, "/huge", nil); err != nil || len(b) != 1<<20 {
		t.Errorf("CPScheduleDo over the cap: len=%d err=%v", len(b), err)
	}
}
