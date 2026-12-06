package store

import (
	"context"
	"errors"
	"testing"
)

// The audit row and the setting land together or not at all: a row whose insert fails (here a
// duplicate id) must leave the setting where it was, and the failure must say it was the audit.
func TestSetSettingAuditedIsAtomic(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, _ bool) {
		ctx := context.Background()
		row := func(id string) AuditLog {
			return AuditLog{ID: id, ActorKind: "admin", ActorID: "a", Action: "x.set", Target: "on", At: NowTS()}
		}
		if err := st.SetSettingAudited(ctx, "k", "on", row("dup")); err != nil {
			t.Fatal(err)
		}
		if v, _ := st.GetSetting(ctx, "k"); v != "on" {
			t.Fatalf("after a good call k = %q", v)
		}
		err := st.SetSettingAudited(ctx, "k", "off", row("dup"))
		if !errors.Is(err, ErrAuditWrite) {
			t.Fatalf("a failed audit insert = %v, want ErrAuditWrite", err)
		}
		if v, _ := st.GetSetting(ctx, "k"); v != "on" {
			t.Errorf("the setting moved to %q although the audit row was refused", v)
		}
		rows, err := st.ListAuditByTenant(ctx, "", 10)
		if err != nil || len(rows) != 1 {
			t.Errorf("audit rows = %d (%v), want 1", len(rows), err)
		}
	})
}

// A fault in the setting itself rolls the audit row back and is not reported as an audit fault.
func TestSetSettingAuditedRollsTheAuditBackWhenTheSettingFails(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, _ bool) {
		ctx := context.Background()
		if _, err := st.db.ExecContext(ctx, `DROP TABLE deployment_setting`); err != nil {
			t.Fatal(err)
		}
		err := st.SetSettingAudited(ctx, "k", "on", AuditLog{ID: "r1", ActorKind: "admin", ActorID: "a", Action: "x.set", Target: "on", At: NowTS()})
		if err == nil || errors.Is(err, ErrAuditWrite) {
			t.Fatalf("err = %v, want a non-audit failure", err)
		}
		rows, lerr := st.ListAuditByTenant(ctx, "", 10)
		if lerr != nil || len(rows) != 0 {
			t.Errorf("audit rows = %d (%v), want 0 after a rolled-back write", len(rows), lerr)
		}
	})
}
