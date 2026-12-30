package store

import (
	"strings"
	"testing"
)

func TestListRunsQuery(t *testing.T) {
	q, args := runListQuery(RunFilter{Query: `5%_\`, Limit: 3})
	if !strings.Contains(q, `title LIKE ? ESCAPE '\'`) || len(args) != 1 || args[0] != `%5\%\_\\%` {
		t.Errorf("query %s, args %q", q, args)
	}
	if strings.Index(q, "LIKE") > strings.Index(q, "LIMIT") {
		t.Error("the search comes after the limit")
	}
}
