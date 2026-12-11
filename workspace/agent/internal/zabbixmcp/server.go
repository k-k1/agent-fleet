// Package zabbixmcp is the read-only Zabbix MCP server (#6132). It runs inside
// `workspace-agent mcp-run zabbix`, unlike the other ops builtins, which exec a third-party
// server: none of those supports Zabbix 5.0, and in process the password never reaches an
// environment variable or another binary.
//
// A handful of task-shaped tools cover what an incident needs (open problems, hosts, items with
// their latest values, one item's history); zabbix_get reaches every other read method. Every
// call ends in zabbixClient.Get, which refuses anything that is not `<object>.get`.
package zabbixmcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// zabbixToolTimeout bounds one tool call, its lookups included.
const zabbixToolTimeout = 90 * time.Second

// zabbixMaxText caps the text a tool answers with: a model's context is the scarce resource,
// and an answer cut with a note is more useful than one the client drops.
const zabbixMaxText = 100_000

// Server is one connection's MCP server.
type Server struct {
	c     *zabbixClient
	about string // which Zabbix this is, for the instructions
	now   func() time.Time
}

var zabbixSeverityNames = []string{"not classified", "information", "warning", "average", "high", "disaster"}

func zabbixTools() []map[string]any {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	integer := func(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
	obj := func(props map[string]any, required ...string) map[string]any {
		o := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			o["required"] = required
		}
		return o
	}
	ro := map[string]any{"readOnlyHint": true, "openWorldHint": true}
	return []map[string]any{
		{
			"name":        "zabbix_problems",
			"description": "List the problems that are open now, newest first, with their severity, host, tags and whether they were acknowledged.",
			"inputSchema": obj(map[string]any{
				"severity_min": integer("Lowest severity to include: 0 not classified, 1 information, 2 warning, 3 average, 4 high, 5 disaster. Default 0."),
				"host":         str("Only problems of hosts whose technical or visible name contains this."),
				"group":        str("Only problems of hosts in host groups whose name contains this."),
				"acknowledged": map[string]any{"type": "boolean", "description": "true for acknowledged problems only, false for unacknowledged only; omit for both."},
				"limit":        integer("At most this many problems. Default 50, at most 500."),
			}),
			"annotations": ro,
		},
		{
			"name":        "zabbix_hosts",
			"description": "Find hosts by name or host group, with their status, availability, maintenance state and groups.",
			"inputSchema": obj(map[string]any{
				"search": str("Part of the technical or visible host name."),
				"group":  str("Part of a host group name."),
				"limit":  integer("At most this many hosts. Default 100, at most 1000."),
			}),
			"annotations": ro,
		},
		{
			"name":        "zabbix_items",
			"description": "List a host's items (metrics) with their latest value and when it was collected. Use the itemid with zabbix_history.",
			"inputSchema": obj(map[string]any{
				"host":   str("Technical or visible name of the host, or part of it."),
				"search": str("Part of the item name or key, e.g. cpu or vfs.fs.size."),
				"limit":  integer("At most this many items. Default 100, at most 1000."),
			}, "host"),
			"annotations": ro,
		},
		{
			"name":        "zabbix_history",
			"description": "Read one item's collected values over a time window, newest first (ordered by the second; values within one second come in no set order).",
			"inputSchema": obj(map[string]any{
				"itemid": str("The item's id, from zabbix_items."),
				"from":   str("Start: a duration back from now (30m, 6h, 2d, 1w), a Unix time or an RFC 3339 time. Default 1h."),
				"till":   str("End, in the same forms. Default now."),
				"limit":  integer("At most this many values. Default 100, at most 1000."),
			}, "itemid"),
			"annotations": ro,
		},
		{
			"name": "zabbix_get",
			"description": "Call any read method of the Zabbix 5.0 API (an <object>.get method such as event.get, trigger.get, trend.get, " +
				"maintenance.get, hostgroup.get) with its parameters as documented by Zabbix. Anything else is refused. " +
				"Always pass a limit and an output field list: answers are cut at 100 KB.",
			"inputSchema": obj(map[string]any{
				"method": str("The API method, ending in .get."),
				"params": map[string]any{"type": "object", "description": "The method's parameters."},
			}, "method"),
			"annotations": ro,
		},
	}
}

// New returns the server of one Zabbix connection. about names it for the model (a label and
// a host, never a credential).
func New(url, user, password, about string) *Server {
	return &Server{c: newZabbixClient(url, user, password), about: about, now: time.Now}
}

// Logout ends the API session, if one is open, waiting at most timeout for Zabbix once any
// call in flight has let go.
func (z *Server) Logout(timeout time.Duration) { z.c.Logout(timeout) }

// Serve answers MCP requests on in until it closes, a write to out fails or ctx ends. Every
// tool call runs under ctx, so ending it also ends the Zabbix request in flight, and Logout no
// longer waits behind it.
func (z *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) { z.serve(ctx, in, out) }

func (z *Server) instructions() string {
	return "Read-only access to the Zabbix server " + z.about + " (Zabbix 5.0 API). " +
		"Nothing can be acknowledged, closed or changed through these tools. Times in answers are Unix seconds."
}

// serve answers MCP requests on in until it closes, one line per message.
func (z *Server) serve(ctx context.Context, in io.Reader, out io.Writer) {
	r := bufio.NewReaderSize(in, 1<<20)
	w := bufio.NewWriter(out)
	for ctx.Err() == nil {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 && ctx.Err() == nil {
			if resp := z.dispatch(ctx, line); resp != nil {
				_, _ = w.Write(resp)
				_ = w.WriteByte('\n')
				// A client that went away is the end of the conversation, like EOF.
				if w.Flush() != nil {
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

// dispatch speaks both protocol eras, as the af server does (mcp_stdio.go): the stateless
// one (server/discover, `_meta` on every request) and the initialize one.
func (z *Server) dispatch(ctx context.Context, line []byte) []byte {
	var req rpcReq
	if err := json.Unmarshal(line, &req); err != nil {
		return nil
	}
	isNotif := req.isNotification()
	if resp, stop := validateMeta(req); stop {
		return resp
	}
	info := map[string]any{"name": "agent-fleet-zabbix", "version": "1"}
	caps := map[string]any{"tools": map[string]any{}}
	switch req.Method {
	case "server/discover":
		return rpcResult(req.ID, map[string]any{
			"resultType":        "complete",
			"ttlMs":             60000,
			"cacheScope":        "private",
			"supportedVersions": supportedVersions,
			"capabilities":      caps,
			"serverInfo":        info,
			"_meta":             map[string]any{metaServerInfo: info},
			"instructions":      z.instructions(),
		})
	case "initialize":
		// Version negotiation: echo a version this era speaks, otherwise answer the newest it
		// speaks, and the client decides whether to go on.
		ver := initializeVersions[0]
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		for _, v := range initializeVersions {
			if p.ProtocolVersion == v {
				ver = v
			}
		}
		return rpcResult(req.ID, map[string]any{
			"protocolVersion": ver,
			"capabilities":    caps,
			"serverInfo":      info,
			"instructions":    z.instructions(),
		})
	case "notifications/initialized", "notifications/cancelled":
		return nil
	case "ping":
		if isNotif {
			return nil
		}
		return rpcResult(req.ID, map[string]any{"resultType": "complete"})
	case "tools/list":
		if isNotif {
			return nil
		}
		return rpcResult(req.ID, map[string]any{
			"resultType": "complete",
			"ttlMs":      60000,
			"cacheScope": "private",
			"tools":      zabbixTools(),
		})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if isNotif {
			return nil
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return rpcError(req.ID, errInvalidParams, "invalid params", nil)
		}
		if !zabbixToolNames[p.Name] {
			return rpcError(req.ID, errInvalidParams, "unknown tool: "+strconv.Quote(p.Name), nil)
		}
		ctx, cancel := context.WithTimeout(ctx, zabbixToolTimeout)
		defer cancel()
		text, err := z.call(ctx, p.Name, p.Arguments)
		if err != nil {
			return rpcResult(req.ID, map[string]any{
				"resultType": "complete",
				"isError":    true,
				"content":    []map[string]any{{"type": "text", "text": zabbixClip(z.redact(err.Error()))}},
			})
		}
		return rpcResult(req.ID, map[string]any{
			"resultType": "complete",
			"content":    []map[string]any{{"type": "text", "text": zabbixClip(text)}},
		})
	default:
		if isNotif {
			return nil
		}
		return rpcError(req.ID, errMethodNotFound, "method not found: "+req.Method, nil)
	}
}

// zabbixToolNames is every tool name tools/call accepts.
var zabbixToolNames = func() map[string]bool {
	m := map[string]bool{}
	for _, t := range zabbixTools() {
		m[t["name"].(string)] = true
	}
	return m
}()

// zabbixRedacted replaces a secret found in a tool answer.
const zabbixRedacted = "[redacted]"

// redact removes the password and the session ids from an error's text bound for the model.
// Nothing should put them there; this is the net under an API, or a gateway in front of it,
// that echoes a request back. Results go through redactJSON instead.
func (z *Server) redact(text string) string { return redactText(text, z.c.secrets()) }

func zabbixClip(s string) string {
	if len(s) <= zabbixMaxText {
		return s
	}
	return s[:zabbixMaxText] + fmt.Sprintf("\n… cut at %d of %d bytes: narrow the query or lower the limit.", zabbixMaxText, len(s))
}

func (z *Server) call(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		raw = json.RawMessage("{}")
	}
	var v any
	var err error
	switch name {
	case "zabbix_problems":
		var a struct {
			SeverityMin  int    `json:"severity_min"`
			Host         string `json:"host"`
			Group        string `json:"group"`
			Acknowledged *bool  `json:"acknowledged"`
			Limit        int    `json:"limit"`
		}
		if err = json.Unmarshal(raw, &a); err == nil {
			v, err = z.problems(ctx, a.SeverityMin, a.Host, a.Group, a.Acknowledged, a.Limit)
		}
	case "zabbix_hosts":
		var a struct {
			Search string `json:"search"`
			Group  string `json:"group"`
			Limit  int    `json:"limit"`
		}
		if err = json.Unmarshal(raw, &a); err == nil {
			v, err = z.hosts(ctx, a.Search, a.Group, a.Limit)
		}
	case "zabbix_items":
		var a struct {
			Host   string `json:"host"`
			Search string `json:"search"`
			Limit  int    `json:"limit"`
		}
		if err = json.Unmarshal(raw, &a); err == nil {
			v, err = z.items(ctx, a.Host, a.Search, a.Limit)
		}
	case "zabbix_history":
		var a struct {
			ItemID string `json:"itemid"`
			From   string `json:"from"`
			Till   string `json:"till"`
			Limit  int    `json:"limit"`
		}
		if err = json.Unmarshal(raw, &a); err == nil {
			v, err = z.history(ctx, a.ItemID, a.From, a.Till, a.Limit)
		}
	case "zabbix_get":
		// params stays raw: decoding it into Go values would round an integer past 2^53
		// (history.get may filter on an unsigned 64-bit value) before it reaches Zabbix.
		var a struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err = json.Unmarshal(raw, &a); err == nil {
			p := bytes.TrimSpace(a.Params)
			if len(p) == 0 { // omitted
				p = []byte("{}")
			}
			if p[0] != '{' {
				return "", errors.New("params must be an object")
			}
			var res json.RawMessage
			res, err = z.c.Get(ctx, strings.TrimSpace(a.Method), json.RawMessage(p))
			v = res
		}
	default:
		return "", fmt.Errorf("unknown tool %q", name)
	}
	if err != nil {
		return "", err
	}
	return z.redactJSON(v)
}

// redactJSON encodes a tool's result with the secrets taken out of every string, keys
// included. The comparison has to happen on decoded strings: in encoded JSON a password with
// a character such as < is escaped (\u003c), so a plain search would miss it, and a search
// over the encoding could cut into the JSON's own syntax. Numbers are kept as written.
func (z *Server) redactJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var tree any
	if err := d.Decode(&tree); err != nil {
		return "", err
	}
	secrets := z.c.secrets()
	var buf bytes.Buffer
	e := json.NewEncoder(&buf)
	e.SetEscapeHTML(false)
	if err := e.Encode(redactTree(tree, secrets)); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func redactTree(v any, secrets []string) any {
	switch t := v.(type) {
	case string:
		return redactText(t, secrets)
	case []any:
		for i := range t {
			t[i] = redactTree(t[i], secrets)
		}
		return t
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(t))
		for _, k := range keys {
			// Two keys that redact to the same text are both kept, numbered in key order.
			rk := redactText(k, secrets)
			for n := 2; ; n++ {
				if _, taken := out[rk]; !taken {
					break
				}
				rk = redactText(k, secrets) + " (" + strconv.Itoa(n) + ")"
			}
			out[rk] = redactTree(t[k], secrets)
		}
		return out
	}
	return v
}

// redactText takes each secret out of s, in its plain form and in the escaped forms a Go
// %q or a JSON string would give it, since error text can carry either.
//
// Every match is found on the original text and overlapping matches are merged before
// anything is replaced: replacing one secret first could break up another that overlaps it
// (a short password inside a session id) and leave the rest of it readable.
//
// The text is swept once, keeping only the next match of each distinct form and the span
// being merged, so memory stays bounded by the number of forms rather than the number of
// matches: an answer of up to 16 MiB full of a one-character password would otherwise hold
// one span per character.
func redactText(s string, secrets []string) string {
	var forms []string
	seen := map[string]bool{}
	add := func(f string) {
		if f != "" && !seen[f] {
			seen[f] = true
			forms = append(forms, f)
		}
	}
	for _, v := range secrets {
		if v == "" {
			continue
		}
		add(v)
		add(unquote(strconv.Quote(v)))
		if b, err := json.Marshal(v); err == nil {
			add(unquote(string(b)))
		}
	}
	// next[k] is where forms[k] next occurs at or after the sweep, -1 when it does not.
	next := make([]int, len(forms))
	for k, f := range forms {
		next[k] = strings.Index(s, f)
	}
	var out strings.Builder
	at, from, to := 0, -1, -1 // at: copied up to; [from, to): the span being merged
	for {
		k := -1
		for i, n := range next {
			if n >= 0 && (k < 0 || n < next[k]) {
				k = i
			}
		}
		if k < 0 {
			break
		}
		start, end := next[k], next[k]+len(forms[k])
		if from >= 0 && start > to {
			out.WriteString(s[at:from])
			out.WriteString(zabbixRedacted)
			at, from = to, -1
		}
		if from < 0 {
			from, to = start, end
		} else if end > to {
			to = end
		}
		if j := strings.Index(s[start+1:], forms[k]); j >= 0 {
			next[k] = start + 1 + j
		} else {
			next[k] = -1
		}
	}
	if from < 0 && at == 0 {
		return s
	}
	if from >= 0 {
		out.WriteString(s[at:from])
		out.WriteString(zabbixRedacted)
		at = to
	}
	out.WriteString(s[at:])
	return out.String()
}

// unquote drops the one pair of quotes strconv.Quote or json.Marshal put around a string,
// and nothing more: strings.Trim would also eat an escaped quote at the value's end.
func unquote(q string) string {
	if len(q) >= 2 {
		return q[1 : len(q)-1]
	}
	return q
}

func clampLimit(n, def, max int) int {
	if n <= 0 {
		return def
	}
	if n > max {
		return max
	}
	return n
}

// get calls a read method and decodes its result into out.
func (z *Server) get(ctx context.Context, method string, params map[string]any, out any) error {
	raw, err := z.c.Get(ctx, method, params)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("zabbix: unreadable %s answer: %w", method, err)
	}
	return nil
}

// zabbixMaxLookup bounds how many hosts or groups a name filter may resolve to. One more is
// asked for, so a filter cut short is refused rather than silently searching part of the set.
const zabbixMaxLookup = 1000

// hostIDs resolves part of a host's technical or visible name. found=false means nothing
// matched, which the caller reports instead of querying every host.
func (z *Server) hostIDs(ctx context.Context, name string) (ids []string, found bool, err error) {
	var hosts []struct {
		HostID string `json:"hostid"`
	}
	err = z.get(ctx, "host.get", map[string]any{
		"output":      []string{"hostid"},
		"search":      map[string]string{"host": name, "name": name},
		"searchByAny": true,
		"limit":       zabbixMaxLookup + 1,
	}, &hosts)
	if len(hosts) > zabbixMaxLookup {
		return nil, false, fmt.Errorf("more than %d hosts have a name containing %q; use a longer part of the name", zabbixMaxLookup, name)
	}
	for _, h := range hosts {
		ids = append(ids, h.HostID)
	}
	return ids, len(ids) > 0, err
}

func (z *Server) groupIDs(ctx context.Context, name string) (ids []string, found bool, err error) {
	var groups []struct {
		GroupID string `json:"groupid"`
	}
	err = z.get(ctx, "hostgroup.get", map[string]any{
		"output": []string{"groupid"},
		"search": map[string]string{"name": name},
		"limit":  zabbixMaxLookup + 1,
	}, &groups)
	if len(groups) > zabbixMaxLookup {
		return nil, false, fmt.Errorf("more than %d host groups have a name containing %q; use a longer part of the name", zabbixMaxLookup, name)
	}
	for _, g := range groups {
		ids = append(ids, g.GroupID)
	}
	return ids, len(ids) > 0, err
}

// zabbixNoMatch is a tool answer that says a filter matched nothing, kept apart from an empty
// result so the model does not read "no host called that" as "no problems".
type zabbixNoMatch struct {
	NoMatch string `json:"no_match"`
}

func (z *Server) problems(ctx context.Context, sevMin int, host, group string, acked *bool, limit int) (any, error) {
	params := map[string]any{
		"output":     []string{"eventid", "objectid", "clock", "name", "severity", "acknowledged", "suppressed"},
		"selectTags": []string{"tag", "value"},
		"source":     0,
		"object":     0,
		"sortfield":  []string{"eventid"},
		"sortorder":  "DESC",
		"limit":      clampLimit(limit, 50, 500),
	}
	if sevMin > 0 {
		if sevMin > 5 {
			sevMin = 5
		}
		var sev []int
		for s := sevMin; s <= 5; s++ {
			sev = append(sev, s)
		}
		params["severities"] = sev
	}
	if acked != nil {
		params["acknowledged"] = *acked
	}
	if host = strings.TrimSpace(host); host != "" {
		ids, ok, err := z.hostIDs(ctx, host)
		if err != nil {
			return nil, err
		}
		if !ok {
			return zabbixNoMatch{"no host name contains " + strconv.Quote(host)}, nil
		}
		params["hostids"] = ids
	}
	if group = strings.TrimSpace(group); group != "" {
		ids, ok, err := z.groupIDs(ctx, group)
		if err != nil {
			return nil, err
		}
		if !ok {
			return zabbixNoMatch{"no host group name contains " + strconv.Quote(group)}, nil
		}
		params["groupids"] = ids
	}
	var probs []map[string]any
	if err := z.get(ctx, "problem.get", params, &probs); err != nil {
		return nil, err
	}
	// problem.get names no host; the problem's trigger does.
	var trigIDs []string
	for _, p := range probs {
		if id, _ := p["objectid"].(string); id != "" {
			trigIDs = append(trigIDs, id)
		}
		if s, _ := p["severity"].(string); s != "" {
			if n, err := strconv.Atoi(s); err == nil && n >= 0 && n < len(zabbixSeverityNames) {
				p["severity_name"] = zabbixSeverityNames[n]
			}
		}
	}
	if len(trigIDs) > 0 {
		var trigs []struct {
			TriggerID string `json:"triggerid"`
			Hosts     []struct {
				Host string `json:"host"`
				Name string `json:"name"`
			} `json:"hosts"`
		}
		if err := z.get(ctx, "trigger.get", map[string]any{
			"triggerids":  trigIDs,
			"output":      []string{"triggerid"},
			"selectHosts": []string{"host", "name"},
		}, &trigs); err != nil {
			return nil, err
		}
		byTrig := map[string][]string{}
		for _, t := range trigs {
			for _, h := range t.Hosts {
				byTrig[t.TriggerID] = append(byTrig[t.TriggerID], h.Name)
			}
		}
		for _, p := range probs {
			if id, _ := p["objectid"].(string); id != "" {
				p["hosts"] = byTrig[id]
			}
		}
	}
	if probs == nil {
		probs = []map[string]any{}
	}
	return probs, nil
}

func (z *Server) hosts(ctx context.Context, search, group string, limit int) (any, error) {
	params := map[string]any{
		"output":       []string{"hostid", "host", "name", "status", "available", "error", "maintenance_status"},
		"selectGroups": []string{"name"},
		"selectInterfaces": []string{
			"ip", "dns", "port", "type", "main",
		},
		"sortfield": "name",
		"limit":     clampLimit(limit, 100, 1000),
	}
	if search = strings.TrimSpace(search); search != "" {
		params["search"] = map[string]string{"host": search, "name": search}
		params["searchByAny"] = true
	}
	if group = strings.TrimSpace(group); group != "" {
		ids, ok, err := z.groupIDs(ctx, group)
		if err != nil {
			return nil, err
		}
		if !ok {
			return zabbixNoMatch{"no host group name contains " + strconv.Quote(group)}, nil
		}
		params["groupids"] = ids
	}
	var out []map[string]any
	if err := z.get(ctx, "host.get", params, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out, nil
}

func (z *Server) items(ctx context.Context, host, search string, limit int) (any, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return nil, errors.New("host is required")
	}
	ids, ok, err := z.hostIDs(ctx, host)
	if err != nil {
		return nil, err
	}
	if !ok {
		return zabbixNoMatch{"no host name contains " + strconv.Quote(host)}, nil
	}
	params := map[string]any{
		"hostids":     ids,
		"output":      []string{"itemid", "hostid", "name", "key_", "lastvalue", "lastclock", "prevvalue", "units", "value_type", "state", "status", "error"},
		"selectHosts": []string{"name"},
		"sortfield":   "name",
		"limit":       clampLimit(limit, 100, 1000),
	}
	if search = strings.TrimSpace(search); search != "" {
		params["search"] = map[string]string{"name": search, "key_": search}
		params["searchByAny"] = true
	}
	var out []map[string]any
	if err := z.get(ctx, "item.get", params, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out, nil
}

var zabbixDurationRe = regexp.MustCompile(`^(\d+)([smhdw])$`)

// zabbixTime reads a time a model passes: a duration back from now, Unix seconds or RFC 3339.
func zabbixTime(s string, now time.Time) (int64, error) {
	s = strings.TrimSpace(s)
	if m := zabbixDurationRe.FindStringSubmatch(s); m != nil {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		unit := map[string]int64{"s": 1, "m": 60, "h": 3600, "d": 86400, "w": 7 * 86400}[m[2]]
		// Checked before multiplying, so a huge count cannot overflow into a future time.
		if n > zabbixMaxTime/unit {
			return 0, fmt.Errorf("%q reaches back before 1970", s)
		}
		return zabbixTimeInRange(now.Unix() - n*unit)
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return zabbixTimeInRange(n)
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return zabbixTimeInRange(t.Unix())
	}
	return 0, fmt.Errorf("cannot read %q as a time: use 30m, 6h, 2d, 1w, a Unix time or an RFC 3339 time", s)
}

// zabbixMaxTime is the largest time history.get takes: its time arguments are 32-bit.
const zabbixMaxTime = 1<<31 - 1

func zabbixTimeInRange(t int64) (int64, error) {
	if t < 0 || t > zabbixMaxTime {
		return 0, fmt.Errorf("time %d is outside what the Zabbix API takes (1970 to 2038)", t)
	}
	return t, nil
}

var zabbixIDRe = regexp.MustCompile(`^[0-9]+$`)

func (z *Server) history(ctx context.Context, itemID, from, till string, limit int) (any, error) {
	itemID = strings.TrimSpace(itemID)
	if !zabbixIDRe.MatchString(itemID) {
		return nil, errors.New("itemid must be the numeric id zabbix_items lists")
	}
	if strings.TrimSpace(from) == "" {
		from = "1h"
	}
	now := z.now()
	tFrom, err := zabbixTime(from, now)
	if err != nil {
		return nil, err
	}
	tTill := now.Unix()
	if strings.TrimSpace(till) != "" {
		if tTill, err = zabbixTime(till, now); err != nil {
			return nil, err
		}
	}
	if tFrom > tTill {
		return nil, fmt.Errorf("from (%d) is later than till (%d)", tFrom, tTill)
	}
	// history.get reads one value type at a time and returns nothing for the wrong one, so the
	// item's own type is looked up first.
	var items []struct {
		ItemID    string `json:"itemid"`
		Name      string `json:"name"`
		Key       string `json:"key_"`
		Units     string `json:"units"`
		ValueType string `json:"value_type"`
	}
	if err := z.get(ctx, "item.get", map[string]any{
		"itemids": []string{itemID},
		"output":  []string{"itemid", "name", "key_", "units", "value_type"},
	}, &items); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return zabbixNoMatch{"no item with id " + itemID + " (or the Zabbix user cannot read it)"}, nil
	}
	vt, err := strconv.Atoi(items[0].ValueType)
	if err != nil {
		return nil, fmt.Errorf("zabbix: item %s has value type %q", itemID, items[0].ValueType)
	}
	var values []map[string]any
	if err := z.get(ctx, "history.get", map[string]any{
		"history":   vt,
		"itemids":   []string{itemID},
		"time_from": tFrom,
		"time_till": tTill,
		"output":    "extend",
		"sortfield": "clock",
		"sortorder": "DESC",
		"limit":     clampLimit(limit, 100, 1000),
	}, &values); err != nil {
		return nil, err
	}
	if values == nil {
		values = []map[string]any{}
	}
	return map[string]any{"item": items[0], "time_from": tFrom, "time_till": tTill, "values": values}, nil
}
