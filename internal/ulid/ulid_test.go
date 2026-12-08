package ulid

import "testing"

func TestNewIsSortableAndUnique(t *testing.T) {
	prev := ""
	seen := map[string]bool{}
	for range 2000 {
		id := New()
		if len(id) != 26 {
			t.Fatalf("len %d", len(id))
		}
		if id <= prev {
			t.Fatalf("not increasing: %s <= %s", id, prev)
		}
		if seen[id] {
			t.Fatalf("duplicate %s", id)
		}
		seen[id] = true
		prev = id
	}
}
