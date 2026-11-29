package mcpreg

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const disabledSentence = `Docs MCP API has not been used in project 123456 before or it is disabled. Enable it by visiting ` +
	`https://console.developers.google.com/apis/api/docsmcp.googleapis.com/overview?project=123456 then retry. ` +
	`If you enabled this API recently, wait a few minutes.`

// jsonrpcDisabledAnswers are the shapes a disabled Google service answers with in a 200, by id.
var jsonrpcDisabledAnswers = map[string]string{
	"isError result": `{"jsonrpc":"2.0","id":7,"result":{"isError":true,"content":[{"type":"text","text":"` + disabledSentence + `"}]}}`,
	"error ErrorInfo": `{"jsonrpc":"2.0","id":7,"error":{"code":-32003,"message":"denied","details":[` +
		`{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED","domain":"googleapis.com","metadata":{"service":"docsmcp.googleapis.com"}}]}}`,
	"error data details": `{"jsonrpc":"2.0","id":7,"error":{"code":403,"message":"x","data":{"details":[` +
		`{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED","domain":"googleapis.com","metadata":{"service":"docsmcp.googleapis.com"}}]}}}`,
	"error message": `{"jsonrpc":"2.0","id":7,"error":{"code":403,"message":"` + disabledSentence + `"}}`,
}

// settled waits for the relay to finish what it does after the answer has gone out, then reports
// whether the server shows a refusal.
func refusalShown(t *testing.T, want bool) *Refusal {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		r := LastRefusal(relayTestID)
		if (r != nil) == want || time.Now().After(deadline) {
			return r
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAnswerReadingOfADisabledServiceNamesOnlyTheHost(t *testing.T) {
	for name, tc := range map[string]struct {
		errObj, result string
		svc            string
		ok             bool
	}{
		"text with url":    {"", `{"isError":true,"content":[{"type":"text","text":"` + disabledSentence + `"}]}`, "docsmcp.googleapis.com", true},
		"text host only":   {"", `{"isError":true,"content":[{"type":"text","text":"X API has not been used in project 1 before or it is disabled. See sheets.googleapis.com"}]}`, "sheets.googleapis.com", true},
		"text no host":     {"", `{"isError":true,"content":[{"type":"text","text":"X API has not been used in project 1 before or it is disabled."}]}`, "", true},
		"foreign host":     {"", `{"isError":true,"content":[{"type":"text","text":"X API has not been used in project 1 before or it is disabled. Visit evil.example/apis/api/x.googleapis.com.evil.example/overview"}]}`, "", true},
		"not an error":     {"", `{"isError":false,"content":[{"type":"text","text":"` + disabledSentence + `"}]}`, "", false},
		"other isError":    {"", `{"isError":true,"content":[{"type":"text","text":"Google Slides API has not been used"}]}`, "", false},
		"ErrorInfo other":  {`{"details":[{"@type":"google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","domain":"googleapis.com"}]}`, "", "", false},
		"ErrorInfo domain": {`{"details":[{"@type":"google.rpc.ErrorInfo","reason":"SERVICE_DISABLED","domain":"evil.example","metadata":{"service":"x.googleapis.com"}}]}`, "", "", false},
		"ErrorInfo":        {`{"details":[{"@type":"google.rpc.ErrorInfo","reason":"SERVICE_DISABLED","domain":"googleapis.com","metadata":{"service":"x.googleapis.com"}}]}`, "", "x.googleapis.com", true},
		"bad metadata":     {`{"details":[{"@type":"google.rpc.ErrorInfo","reason":"SERVICE_DISABLED","domain":"googleapis.com","metadata":{"service":"evil.example"}}]}`, "", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			svc, ok := disabledAnswer([]byte(tc.errObj), []byte(tc.result))
			if svc != tc.svc || ok != tc.ok {
				t.Fatalf("disabledAnswer = %q, %v; want %q, %v", svc, ok, tc.svc, tc.ok)
			}
		})
	}
}

// A disabled service answered in a 200 is recorded on the row, the CLI gets Google's bytes
// unchanged, and the next success of the same request clears it. JSON and event-stream alike.
func TestRelayRecordsAJSONRPCDisabledServiceAnswer(t *testing.T) {
	for name, answer := range jsonrpcDisabledAnswers {
		for _, sse := range []bool{false, true} {
			t.Run(name+map[bool]string{false: " json", true: " stream"}[sse], func(t *testing.T) {
				asGoogle(t)
				clearRefusal(relayTestID)
				var disabled atomic.Bool
				disabled.Store(true)
				e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
					reply := `{"jsonrpc":"2.0","id":7,"result":{"content":[]}}`
					if disabled.Load() {
						reply = answer
					}
					if sse {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "event: message\ndata: "+reply+"\n\n")
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, reply)
				}))
				resp := e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders)
				b := readAll(t, resp)
				if resp.StatusCode != http.StatusOK || !strings.Contains(b, strings.TrimPrefix(answer, "{")[:20]) {
					t.Fatalf("the CLI got HTTP %d %q, want Google's answer unchanged", resp.StatusCode, b)
				}
				got := refusalShown(t, true)
				if got == nil || got.Kind != RefusalServiceDisabled || got.At == 0 {
					t.Fatalf("last refusal = %+v", got)
				}
				if got.Service != "docsmcp.googleapis.com" {
					t.Errorf("service = %q", got.Service)
				}
				if st := statusOf(t, relayTestID); st.LastRefusal == nil || st.LastRefusal.Service != "docsmcp.googleapis.com" {
					t.Errorf("the row lacks the refusal: %+v", st.LastRefusal)
				}

				disabled.Store(false)
				readAll(t, e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders))
				if refusalShown(t, false) != nil {
					t.Error("a later success did not clear the refusal")
				}
			})
		}
	}
}

// tools/list is a keyed request like any other: the answer that makes a CLI drop the server at
// session start is recorded too.
func TestRelayRecordsADisabledServiceAnswerToToolsList(t *testing.T) {
	asGoogle(t)
	clearRefusal(relayTestID)
	e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, strings.Replace(jsonrpcDisabledAnswers["error ErrorInfo"], `"id":7`, `"id":5`, 1))
	}))
	readAll(t, e.do(http.MethodPost, relayPath(), strings.NewReader(`{"jsonrpc":"2.0","id":5,"method":"tools/list"}`), sseHeaders))
	if r := refusalShown(t, true); r == nil || r.Kind != RefusalServiceDisabled {
		t.Fatalf("last refusal = %+v", r)
	}
}

// What is not Google's disabled-service answer records nothing, and neither does the answer of a
// server that is not at a Google host (the sentence is free text).
func TestRelayIgnoresOtherJSONRPCAnswers(t *testing.T) {
	other := map[string]string{
		"other isError": `{"jsonrpc":"2.0","id":7,"result":{"isError":true,"content":[{"type":"text","text":"quota exceeded"}]}}`,
		"other error":   `{"jsonrpc":"2.0","id":7,"error":{"code":-32602,"message":"bad params"}}`,
		"plain":         `{"jsonrpc":"2.0","id":7,"result":{"content":[]}}`,
	}
	for name, answer := range other {
		t.Run(name, func(t *testing.T) {
			asGoogle(t)
			clearRefusal(relayTestID)
			e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, answer)
			}))
			readAll(t, e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders))
			time.Sleep(50 * time.Millisecond)
			if r := LastRefusal(relayTestID); r != nil {
				t.Fatalf("recorded %+v", r)
			}
		})
	}
	t.Run("not a Google host", func(t *testing.T) {
		clearRefusal(relayTestID)
		e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, jsonrpcDisabledAnswers["isError result"])
		}))
		readAll(t, e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders))
		time.Sleep(50 * time.Millisecond)
		if r := LastRefusal(relayTestID); r != nil {
			t.Fatalf("recorded %+v", r)
		}
	})
}

// The connection test's tools/list reads the same answers.
func TestProbeRecordsAJSONRPCDisabledServiceAnswer(t *testing.T) {
	for _, name := range []string{"isError result", "error ErrorInfo"} {
		t.Run(name, func(t *testing.T) {
			asGoogle(t)
			clearRefusal(relayTestID)
			var disabled atomic.Bool
			disabled.Store(true)
			up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
				w.Header().Set("Content-Type", "application/json")
				if disabled.Load() {
					_, _ = io.WriteString(w, strings.Replace(jsonrpcDisabledAnswers[name], `"id":7`, `"id":1`, 1))
					return
				}
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`)
			})
			newRelayEnv(t, up)
			d, _, err := relayTarget(relayTestID)
			if err != nil {
				t.Fatal(err)
			}
			gp := probeWithGrant(context.Background(), d)
			if gp.refusal == nil || gp.refusal.Kind != RefusalServiceDisabled || gp.refusal.Service != "docsmcp.googleapis.com" || LastRefusal(relayTestID) == nil {
				t.Fatalf("probe = %+v, last = %+v", gp, LastRefusal(relayTestID))
			}
			disabled.Store(false)
			if gp := probeWithGrant(context.Background(), d); gp.listing == nil || LastRefusal(relayTestID) != nil {
				t.Fatalf("a listing did not clear it: %+v", gp)
			}
		})
	}
}
