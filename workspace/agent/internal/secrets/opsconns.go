package secrets

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

// A member can hold several Grafana, CloudWatch, AWS and Zabbix connections (#5778, #6132): one per Grafana
// instance or org, one per AWS account, a read-only and a write-enabled one side by side. The
// first stays in the field older releases read (Data.Grafana, Data.CloudWatch, Data.AWS) and the
// rest follow in the *More lists, so a store written here still opens, with its first
// connection, in an Agent rolled back to a release that knows only one.
//
// Invariant the helpers below keep: the first field is nil only when its list is empty too.
// Removing the first connection moves the next one up.

// OpsConnMeta names one connection of a multi-connection ops integration. Neither field is a
// secret: ID is what a launcher reference (`mcp-run grafana:<id>`) and the Console address it
// by, Label is the member's own name for it ("prod", "stg") and becomes part of its MCP server
// name. A connection stored before either existed has neither; it reads as PrimaryOpsConnID.
type OpsConnMeta struct {
	ID    string `json:"id,omitempty"`
	Label string `json:"label,omitempty"`
}

func (m *OpsConnMeta) opsMeta() *OpsConnMeta { return m }

// PrimaryOpsConnID is the id the first connection answers to while it has none of its own,
// which is every connection made before #5778. Generated ids are hex and never equal it.
const PrimaryOpsConnID = "default"

var (
	ErrOpsConnNotFound = errors.New("no connection with that id")
	ErrOpsLabelTaken   = errors.New("another connection already has that label")
	ErrOpsLabelInvalid = errors.New("a label is 1-24 lowercase letters, digits or hyphens, and starts and ends with a letter or digit")
)

// opsLabelRe keeps a label usable inside an MCP server name (`grafana-<label>`): every agent
// CLI accepts [a-z0-9-] there, and lowercase only so "Prod" and "prod" cannot both exist.
var opsLabelRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,22}[a-z0-9])?$`)

// opsConnIDRe is what an id may look like when it ends up in a file name
// (~/.aws/af-ops/cloudwatch-<id>.config).
var opsConnIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// NormalizeOpsLabel trims and lowercases a label and checks its shape. "" is a valid label:
// the only connection of a tool needs no name.
func NormalizeOpsLabel(label string) (string, error) {
	l := strings.ToLower(strings.TrimSpace(label))
	if l != "" && !opsLabelRe.MatchString(l) {
		return "", ErrOpsLabelInvalid
	}
	return l, nil
}

// ValidOpsConnID reports whether id is safe to put in a file name.
func ValidOpsConnID(id string) bool { return opsConnIDRe.MatchString(id) }

// GrafanaConns returns every Grafana connection, the first one first, each with its effective id.
func (s *Data) GrafanaConns() []GrafanaCreds {
	return opsList[GrafanaCreds](s.Grafana, s.GrafanaMore)
}

// PutGrafanaConn replaces the connection whose ID c carries, or adds c with a new id when it
// carries none. It returns c as stored.
func (s *Data) PutGrafanaConn(c GrafanaCreds) (GrafanaCreds, error) {
	return opsPut(&s.Grafana, &s.GrafanaMore, c)
}

// RemoveGrafanaConn removes the connection with id and reports whether there was one.
func (s *Data) RemoveGrafanaConn(id string) bool {
	return opsRemove[GrafanaCreds](&s.Grafana, &s.GrafanaMore, id)
}

// CloudWatchConns returns every CloudWatch connection, the first one first.
func (s *Data) CloudWatchConns() []CloudWatchConn {
	return opsList[CloudWatchConn](s.CloudWatch, s.CloudWatchMore)
}

// PutCloudWatchConn is PutGrafanaConn for CloudWatch.
func (s *Data) PutCloudWatchConn(c CloudWatchConn) (CloudWatchConn, error) {
	return opsPut(&s.CloudWatch, &s.CloudWatchMore, c)
}

// RemoveCloudWatchConn is RemoveGrafanaConn for CloudWatch.
func (s *Data) RemoveCloudWatchConn(id string) bool {
	return opsRemove[CloudWatchConn](&s.CloudWatch, &s.CloudWatchMore, id)
}

// AWSConns returns every Agent Toolkit for AWS connection, the first one first.
func (s *Data) AWSConns() []AWSConn {
	return opsList[AWSConn](s.AWS, s.AWSMore)
}

// PutAWSConn is PutGrafanaConn for the Agent Toolkit for AWS.
func (s *Data) PutAWSConn(c AWSConn) (AWSConn, error) {
	return opsPut(&s.AWS, &s.AWSMore, c)
}

// RemoveAWSConn is RemoveGrafanaConn for the Agent Toolkit for AWS.
func (s *Data) RemoveAWSConn(id string) bool {
	return opsRemove[AWSConn](&s.AWS, &s.AWSMore, id)
}

// ZabbixConns returns every Zabbix connection, the first one first.
func (s *Data) ZabbixConns() []ZabbixConn {
	return opsList[ZabbixConn](s.Zabbix, s.ZabbixMore)
}

// PutZabbixConn is PutGrafanaConn for Zabbix.
func (s *Data) PutZabbixConn(c ZabbixConn) (ZabbixConn, error) {
	return opsPut(&s.Zabbix, &s.ZabbixMore, c)
}

// RemoveZabbixConn is RemoveGrafanaConn for Zabbix.
func (s *Data) RemoveZabbixConn(id string) bool {
	return opsRemove[ZabbixConn](&s.Zabbix, &s.ZabbixMore, id)
}

type opsEntry[T any] interface {
	*T
	opsMeta() *OpsConnMeta
}

// opsList copies the connections out, first one first. A first field left nil beside a
// non-empty list (a store edited by hand) still lists the rest rather than hiding them.
func opsList[T any, P opsEntry[T]](primary *T, more []T) []T {
	out := make([]T, 0, 1+len(more))
	if primary != nil {
		c := *primary
		if m := P(&c).opsMeta(); m.ID == "" {
			m.ID = PrimaryOpsConnID
		}
		out = append(out, c)
	}
	return append(out, more...)
}

func opsPut[T any, P opsEntry[T]](primary **T, more *[]T, c T) (T, error) {
	m := P(&c).opsMeta()
	label, err := NormalizeOpsLabel(m.Label)
	if err != nil {
		return c, err
	}
	m.Label = label
	all := opsList[T, P](*primary, *more)
	idx := -1
	if m.ID != "" {
		for i := range all {
			if P(&all[i]).opsMeta().ID == m.ID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return c, ErrOpsConnNotFound
		}
	}
	if label != "" {
		for i := range all {
			if i != idx && P(&all[i]).opsMeta().Label == label {
				return c, ErrOpsLabelTaken
			}
		}
	}
	if idx >= 0 {
		all[idx] = c
	} else {
		m.ID = newOpsConnID[T, P](all)
		all = append(all, c)
	}
	opsStore(primary, more, all)
	return c, nil
}

func opsRemove[T any, P opsEntry[T]](primary **T, more *[]T, id string) bool {
	all := opsList[T, P](*primary, *more)
	for i := range all {
		if P(&all[i]).opsMeta().ID == id {
			opsStore(primary, more, append(all[:i], all[i+1:]...))
			return true
		}
	}
	return false
}

// opsStore writes all back, its first connection into the field older releases read.
func opsStore[T any](primary **T, more *[]T, all []T) {
	if len(all) == 0 {
		*primary, *more = nil, nil
		return
	}
	first := all[0]
	*primary = &first
	*more = nil
	if len(all) > 1 {
		*more = append([]T(nil), all[1:]...)
	}
}

func newOpsConnID[T any, P opsEntry[T]](taken []T) string {
	for {
		var b [4]byte
		if _, err := rand.Read(b[:]); err != nil {
			panic("secrets: crypto/rand: " + err.Error())
		}
		id := hex.EncodeToString(b[:])
		clash := false
		for i := range taken {
			if P(&taken[i]).opsMeta().ID == id {
				clash = true
				break
			}
		}
		if !clash {
			return id
		}
	}
}

// The opsTool constants index Data.opsBase: one baseline per tool, so a caller that changed only its
// Grafana connections still adopts a CloudWatch list another writer changed meanwhile.
const (
	opsToolGrafana = iota
	opsToolCloudWatch
	opsToolAWS
	opsToolZabbix
	opsToolCount
)

// opsJSON is one tool's connections as Save compares them: the first field and the rest
// together, since removing the first moves the next one into it.
func opsJSON(s *Data, tool int) []byte {
	var v [2]any
	switch tool {
	case opsToolGrafana:
		v = [2]any{s.Grafana, s.GrafanaMore}
	case opsToolCloudWatch:
		v = [2]any{s.CloudWatch, s.CloudWatchMore}
	case opsToolAWS:
		v = [2]any{s.AWS, s.AWSMore}
	case opsToolZabbix:
		v = [2]any{s.Zabbix, s.ZabbixMore}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

// setOpsBase records every tool's connections as the baseline Save compares against.
func (s *Data) setOpsBase() {
	for t := range opsToolCount {
		s.opsBase[t] = opsJSON(s, t)
	}
}

// keepStoredOpsConns makes the stored connections win for every tool the caller left as it
// loaded them. A Data that never came from load has no baseline and counts as untouched while
// it holds none of that tool's connections, so it cannot clear a stored list by omission. The
// baseline moves with the adopted value, so a retry after a failed write still reads it as
// untouched.
func (s *Data) keepStoredOpsConns(cur *Data) {
	var empty Data
	for t := range opsToolCount {
		base := s.opsBase[t]
		if base == nil {
			base = opsJSON(&empty, t)
		}
		if base == nil || !bytes.Equal(opsJSON(s, t), base) {
			continue
		}
		switch t {
		case opsToolGrafana:
			s.Grafana, s.GrafanaMore = cur.Grafana, cur.GrafanaMore
		case opsToolCloudWatch:
			s.CloudWatch, s.CloudWatchMore = cur.CloudWatch, cur.CloudWatchMore
		case opsToolAWS:
			s.AWS, s.AWSMore = cur.AWS, cur.AWSMore
		case opsToolZabbix:
			s.Zabbix, s.ZabbixMore = cur.Zabbix, cur.ZabbixMore
		}
		s.opsBase[t] = cur.opsBase[t]
	}
}
