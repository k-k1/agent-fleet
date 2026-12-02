package mcpreg

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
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

// relayOnce sends one request through the relay handler and returns when it has finished, so what
// the relay records after the answer is already in place (or provably not).
func (e *relayEnv) relayOnce(body string) (int, string) {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodPost, relayPath(), strings.NewReader(body))
	req.Host = strings.TrimPrefix(e.base, "http://")
	req.Header.Set(RelayKeyHeader, e.key)
	for k, v := range sseHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	serveRelay(rec, req, e.key, meterCur.Load())
	return rec.Code, rec.Body.String()
}

func TestAnswerReadingOfADisabledServiceNamesOnlyTheHost(t *testing.T) {
	for name, tc := range map[string]struct {
		errObj, result string
		svc            string
		ok             bool
	}{
		"text with url":          {"", `{"isError":true,"content":[{"type":"text","text":"` + disabledSentence + `"}]}`, "docsmcp.googleapis.com", true},
		"text host only":         {"", `{"isError":true,"content":[{"type":"text","text":"X API has not been used in project 1 before or it is disabled. See sheets.googleapis.com"}]}`, "", true},
		"text no host":           {"", `{"isError":true,"content":[{"type":"text","text":"X API has not been used in project 1 before or it is disabled."}]}`, "", true},
		"other host in url":      {"", `{"isError":true,"content":[{"type":"text","text":"X API has not been used in project 1 before or it is disabled. Enable it by visiting https://console.developers.google.com/apis/api/x.googleapis.com.evil.example/overview"}]}`, "", true},
		"quoted in other data":   {"", `{"isError":true,"content":[{"type":"text","text":"could not read: \"X API has not been used in project 1 before or it is disabled. Enable it by visiting https://console.developers.google.com/apis/api/docsmcp.googleapis.com/overview\""}]}`, "", false},
		"quoted in other error":  {`{"message":"failed to parse input: Docs MCP API has not been used in project 1 before or it is disabled. Enable it by visiting https://console.developers.google.com/apis/api/docsmcp.googleapis.com/overview"}`, "", "", false},
		"unrelated host in text": {"", `{"isError":true,"content":[{"type":"text","text":"copied from drive.googleapis.com: X API has not been used in project 1 before or it is disabled."}]}`, "", false},
		"url after quote":        {"", `{"isError":true,"content":[{"type":"text","text":"X API has not been used in project 1 before or it is disabled. It said: Enable it by visiting https://console.developers.google.com/apis/api/other.googleapis.com/overview"}]}`, "", true},
		"path continues":         {"", `{"isError":true,"content":[{"type":"text","text":"X API has not been used in project 1 before or it is disabled. Enable it by visiting https://console.developers.google.com/apis/api/docsmcp.googleapis.com/overview-extra"}]}`, "", true},
		"duplicate isError":      {"", `{"isError":false,"IsError":true,"content":[{"type":"text","text":"` + disabledSentence + `"}]}`, "", false},
		"folded isError":         {"", `{"IsError":true,"content":[{"type":"text","text":"` + disabledSentence + `"}]}`, "", false},
		"folded content item":    {"", `{"isError":true,"content":[{"Type":"text","text":"` + disabledSentence + `"}]}`, "", false},
		"not an error":           {"", `{"isError":false,"content":[{"type":"text","text":"` + disabledSentence + `"}]}`, "", false},
		"other isError":          {"", `{"isError":true,"content":[{"type":"text","text":"Google Slides API has not been used"}]}`, "", false},
		"ErrorInfo other":        {`{"details":[{"@type":"google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","domain":"googleapis.com"}]}`, "", "", false},
		"ErrorInfo domain":       {`{"details":[{"@type":"google.rpc.ErrorInfo","reason":"SERVICE_DISABLED","domain":"evil.example","metadata":{"service":"x.googleapis.com"}}]}`, "", "", false},
		"ErrorInfo":              {`{"details":[{"@type":"google.rpc.ErrorInfo","reason":"SERVICE_DISABLED","domain":"googleapis.com","metadata":{"service":"x.googleapis.com"}}]}`, "", "x.googleapis.com", true},
		"bad metadata":           {`{"details":[{"@type":"google.rpc.ErrorInfo","reason":"SERVICE_DISABLED","domain":"googleapis.com","metadata":{"service":"evil.example"}}]}`, "", "", true},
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
				want := answer
				if sse {
					want = "event: message\ndata: " + answer + "\n\n"
				}
				code, b := e.relayOnce(elicitCallBody)
				if code != http.StatusOK || b != want {
					t.Fatalf("the CLI got HTTP %d %q, want Google's answer unchanged %q", code, b, want)
				}
				got := LastRefusal(relayTestID)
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
				e.relayOnce(elicitCallBody)
				if LastRefusal(relayTestID) != nil {
					t.Error("a later success did not clear the refusal")
				}
			})
		}
	}
}

// tools/list is a keyed request like any other, so a disabled-service answer to it is recorded too.
// Whether that is the answer behind a CLI dropping the server at session start is not established.
func TestRelayRecordsADisabledServiceAnswerToToolsList(t *testing.T) {
	asGoogle(t)
	clearRefusal(relayTestID)
	e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, strings.Replace(jsonrpcDisabledAnswers["error ErrorInfo"], `"id":7`, `"id":5`, 1))
	}))
	e.relayOnce(`{"jsonrpc":"2.0","id":5,"method":"tools/list"}`)
	if r := LastRefusal(relayTestID); r == nil || r.Kind != RefusalServiceDisabled {
		t.Fatalf("last refusal = %+v", r)
	}
}

// What is not Google's disabled-service answer records nothing, and neither does the answer of a
// server that is not at a Google host (the sentence is free text), on JSON and a stream alike.
func TestRelayIgnoresOtherJSONRPCAnswers(t *testing.T) {
	other := map[string]string{
		"other isError": `{"jsonrpc":"2.0","id":7,"result":{"isError":true,"content":[{"type":"text","text":"quota exceeded"}]}}`,
		"other error":   `{"jsonrpc":"2.0","id":7,"error":{"code":-32602,"message":"bad params"}}`,
		"plain":         `{"jsonrpc":"2.0","id":7,"result":{"content":[]}}`,
		"quoted phrase": `{"jsonrpc":"2.0","id":7,"result":{"isError":true,"content":[{"type":"text","text":"cannot read \"Docs MCP API has not been used in project 1 before or it is disabled. Enable it by visiting https://console.developers.google.com/apis/api/docsmcp.googleapis.com/overview\""}]}}`,
		"not google":    jsonrpcDisabledAnswers["isError result"],
	}
	for name, answer := range other {
		for _, sse := range []bool{false, true} {
			t.Run(name+map[bool]string{false: " json", true: " stream"}[sse], func(t *testing.T) {
				if name != "not google" {
					asGoogle(t)
				}
				clearRefusal(relayTestID)
				e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
					if sse {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "event: message\ndata: "+answer+"\n\n")
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, answer)
				}))
				e.relayOnce(elicitCallBody)
				if r := LastRefusal(relayTestID); r != nil {
					t.Fatalf("recorded %+v", r)
				}
			})
		}
	}
}

// The refusal is on the row as soon as the answer's event has gone by, while the upstream keeps the
// stream open: a later close (or a break) neither delays it nor, after a newer success, revives it.
func TestRelayRecordsAStreamedAnswerBeforeTheStreamEnds(t *testing.T) {
	asGoogle(t)
	clearRefusal(relayTestID)
	release := make(chan struct{})
	e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message\ndata: "+jsonrpcDisabledAnswers["isError result"]+"\n\n")
		w.(http.Flusher).Flush()
		<-release
	}))
	defer close(release)
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders)
	defer resp.Body.Close()
	buf := make([]byte, 1)
	if _, err := resp.Body.Read(buf); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for LastRefusal(relayTestID) == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if r := LastRefusal(relayTestID); r == nil || r.Service != "docsmcp.googleapis.com" {
		t.Fatalf("not recorded while the stream is open: %+v", r)
	}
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

// The connection test reads a stream as the relay does: CR-only line ends, a leading BOM and a
// data-only event all carry the answer.
func TestProbeReadsTheStreamShapesTheRelayReads(t *testing.T) {
	answer := strings.Replace(jsonrpcDisabledAnswers["isError result"], `"id":7`, `"id":1`, 1)
	for name, body := range map[string]string{
		"lf":        "event: message\ndata: " + answer + "\n\n",
		"cr only":   "event: message\rdata: " + answer + "\r\r",
		"crlf":      "data: " + answer + "\r\n\r\n",
		"bom":       "\uFEFFdata: " + answer + "\n\n",
		"data only": "data:" + answer + "\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			asGoogle(t)
			clearRefusal(relayTestID)
			up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, body)
			})
			newRelayEnv(t, up)
			d, _, err := relayTarget(relayTestID)
			if err != nil {
				t.Fatal(err)
			}
			gp := probeWithGrant(context.Background(), d)
			if gp.refusal == nil || gp.refusal.Service != "docsmcp.googleapis.com" || LastRefusal(relayTestID) == nil {
				t.Fatalf("probe = %+v", gp)
			}
		})
	}
}

// The same answers under an error status (Claude Code reported "Error POSTing to endpoint" for a
// disabled Docs service) are recorded too, the CLI gets the status and bytes unchanged, and the
// next success of the request clears the record.
func TestRelayRecordsADisabledServiceAnswerUnderAnErrorStatus(t *testing.T) {
	for name, answer := range jsonrpcDisabledAnswers {
		for _, status := range []int{http.StatusForbidden, http.StatusBadRequest} {
			for _, sse := range []bool{false, true} {
				t.Run(name+" "+strconv.Itoa(status)+map[bool]string{false: " json", true: " stream"}[sse], func(t *testing.T) {
					asGoogle(t)
					clearRefusal(relayTestID)
					var disabled atomic.Bool
					disabled.Store(true)
					e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
						reply, code := `{"jsonrpc":"2.0","id":7,"result":{"content":[]}}`, http.StatusOK
						if disabled.Load() {
							reply, code = answer, status
						}
						if sse {
							w.Header().Set("Content-Type", "text/event-stream")
							w.WriteHeader(code)
							_, _ = io.WriteString(w, "event: message\ndata: "+reply+"\n\n")
							return
						}
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(code)
						_, _ = io.WriteString(w, reply)
					}))
					want := answer
					if sse {
						want = "event: message\ndata: " + answer + "\n\n"
					}
					code, b := e.relayOnce(elicitCallBody)
					// A 403 whose error carries the ErrorInfo is the REST refusal path's: it already
					// names the reason to the CLI in its own words (relay_refusal.go refusalOf).
					told := status == http.StatusForbidden && name == "error ErrorInfo" && !sse
					if told {
						const wantText = "the MCP server refused the call: the API docsmcp.googleapis.com is not enabled in the Cloud project. Ask the project's administrator to enable it. This is not a sign-in problem\n"
						if code != http.StatusBadGateway || !strings.HasSuffix(b, wantText) {
							t.Fatalf("the CLI got HTTP %d %q", code, b)
						}
					} else if code != status || b != want {
						t.Fatalf("the CLI got HTTP %d %q, want %d %q", code, b, status, want)
					}
					got := LastRefusal(relayTestID)
					if got == nil || got.Kind != RefusalServiceDisabled || got.Service != "docsmcp.googleapis.com" {
						t.Fatalf("last refusal = %+v", got)
					}
					disabled.Store(false)
					e.relayOnce(elicitCallBody)
					if LastRefusal(relayTestID) != nil {
						t.Error("a later success did not clear the refusal")
					}
				})
			}
		}
	}
}

// An error status with a body that is not Google's disabled-service answer records nothing.
func TestRelayIgnoresOtherAnswersUnderAnErrorStatus(t *testing.T) {
	other := map[string]string{
		"other isError": `{"jsonrpc":"2.0","id":7,"result":{"isError":true,"content":[{"type":"text","text":"quota exceeded"}]}}`,
		"other error":   `{"jsonrpc":"2.0","id":7,"error":{"code":-32602,"message":"bad params"}}`,
		"quoted phrase": `{"jsonrpc":"2.0","id":7,"result":{"isError":true,"content":[{"type":"text","text":"cannot read \"Docs MCP API has not been used in project 1 before or it is disabled. Enable it by visiting https://console.developers.google.com/apis/api/docsmcp.googleapis.com/overview\""}]}}`,
		"other id":      strings.Replace(jsonrpcDisabledAnswers["isError result"], `"id":7`, `"id":8`, 1),
		"not json":      `<html>forbidden</html>`,
		"not google":    jsonrpcDisabledAnswers["isError result"],
	}
	for name, answer := range other {
		for _, status := range []int{http.StatusForbidden, http.StatusBadRequest} {
			t.Run(name+" "+strconv.Itoa(status), func(t *testing.T) {
				if name != "not google" {
					asGoogle(t)
				}
				clearRefusal(relayTestID)
				e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, answer)
				}))
				if code, b := e.relayOnce(elicitCallBody); code != status || b != answer {
					t.Fatalf("the CLI got HTTP %d %q", code, b)
				}
				if r := LastRefusal(relayTestID); r != nil {
					t.Fatalf("recorded %+v", r)
				}
			})
		}
	}
}

// A success-shaped answer under an error status never clears a refusal recorded for the same
// request: only a 200 resolves it.
func TestRelayKeepsARefusalWhenAnErrorStatusCarriesASuccess(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusBadRequest} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			asGoogle(t)
			clearRefusal(relayTestID)
			var disabled atomic.Bool
			disabled.Store(true)
			e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
				w.Header().Set("Content-Type", "application/json")
				if disabled.Load() {
					_, _ = io.WriteString(w, jsonrpcDisabledAnswers["isError result"])
					return
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":7,"result":{"content":[]}}`)
			}))
			e.relayOnce(elicitCallBody)
			if LastRefusal(relayTestID) == nil {
				t.Fatal("the refusal was not recorded")
			}
			disabled.Store(false)
			e.relayOnce(elicitCallBody)
			if LastRefusal(relayTestID) == nil {
				t.Fatalf("an HTTP %d answer cleared the refusal", status)
			}
		})
	}
}

// A body that outgrows the watched bound is not judged from its head: the CLI's whole body is not
// the JSON the head looks like.
func TestRelayDoesNotJudgeAnOversizedErrorBody(t *testing.T) {
	asGoogle(t)
	clearRefusal(relayTestID)
	answer := jsonrpcDisabledAnswers["isError result"]
	e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, answer)
		_, _ = io.WriteString(w, strings.Repeat(" ", maxWatchedEvent))
		_, _ = io.WriteString(w, "x")
	}))
	e.relayOnce(elicitCallBody)
	if r := LastRefusal(relayTestID); r != nil {
		t.Fatalf("recorded %+v from the head of an oversized body", r)
	}
}

// A 403 event stream the upstream keeps open is not held back by a read-ahead: the CLI gets its
// headers and the event, and the refusal is recorded before the stream ends.
func TestRelayStreams403DisabledAnswerWithoutReadAhead(t *testing.T) {
	asGoogle(t)
	clearRefusal(relayTestID)
	release := make(chan struct{})
	e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "event: message\ndata: "+jsonrpcDisabledAnswers["isError result"]+"\n\n")
		w.(http.Flusher).Flush()
		<-release
	}))
	defer close(release)
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	buf := make([]byte, 7)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || string(buf) != "event: " {
		t.Fatalf("the event did not reach the CLI: %q %v", buf, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for LastRefusal(relayTestID) == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if r := LastRefusal(relayTestID); r == nil || r.Service != "docsmcp.googleapis.com" {
		t.Fatalf("not recorded while the stream is open: %+v", r)
	}
}

// A 403 whose stream the watch will not read (here a notification, which carries no call id) keeps
// the body-based judgement even when the upstream labels a REST error as an event stream.
func TestRelayKeepsTheBodyJudgementOfAnUnwatched403Stream(t *testing.T) {
	asGoogle(t)
	clearRefusal(relayTestID)
	e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, googleServiceDisabled)
	}))
	code, _ := e.relayOnce(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if code != http.StatusBadGateway {
		t.Fatalf("the CLI got HTTP %d, want the refusal wording (502)", code)
	}
}
