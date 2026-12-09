package store

import (
	"strings"
	"testing"
)

// queryPlan returns the EXPLAIN QUERY PLAN details of a query, one per line.
func queryPlan(t *testing.T, s *Store, q string, args []any) string {
	t.Helper()
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		b.WriteString(detail + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// TestQueryPlansUseIndexes checks that the run list and the audit search
// by run are answered from an index instead of a full scan plus sort.
func TestQueryPlansUseIndexes(t *testing.T) {
	s := open(t)
	cases := []struct {
		name  string
		query func() (string, []any)
		index string
	}{
		{"run list", func() (string, []any) { return runListQuery(RunFilter{}) }, "runs_created"},
		{"run list of a client", func() (string, []any) { return runListQuery(RunFilter{ClientID: "c1"}) }, "runs_client_created"},
		{"audit of a run", func() (string, []any) { return auditQuery(AuditFilter{RunID: "r1"}) }, "audit_run"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q, args := c.query()
			plan := queryPlan(t, s, q, args)
			if !strings.Contains(plan, "INDEX "+c.index) {
				t.Errorf("plan does not use index %s:\n%s", c.index, plan)
			}
			if strings.Contains(plan, "TEMP B-TREE") {
				t.Errorf("plan sorts in a temporary b-tree:\n%s", plan)
			}
		})
	}
}
