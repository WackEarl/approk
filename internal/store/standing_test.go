package store

import "testing"

// A revocation is kept per version: revoking B does not replace the one of A,
// restoring deletes one version only.
func TestStandingRevocationsPerVersion(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	revoke := func(id, version, by string, want bool) {
		t.Helper()
		if got, err := s.RevokeStanding(ctx, id, version, by); err != nil || got != want {
			t.Fatalf("revoke %s %s by %s: recorded %v (want %v), %v", id, version, by, got, want, err)
		}
	}
	revoke("act", "va", "user:alice", true)
	revoke("act", "vb", "user:bob", true)
	revoke("act", "va", "user:carol", false) // again: the first one stays, nothing is recorded
	revoke("other", "va", "user:alice", true)
	m, err := s.Revocations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(m["act"]) != 2 || len(m["other"]) != 1 {
		t.Fatalf("%+v", m)
	}
	for _, r := range m["act"] {
		if r.Version == "va" && r.RevokedBy != "user:alice" {
			t.Fatalf("a second revocation replaced the first: %+v", r)
		}
	}
	if had, err := s.RestoreStanding(ctx, "act", "vc"); err != nil || had {
		t.Fatalf("restore of a version that was not revoked: %v %v", had, err)
	}
	if had, err := s.RestoreStanding(ctx, "act", "va"); err != nil || !had {
		t.Fatalf("restore: %v %v", had, err)
	}
	m, _ = s.Revocations(ctx)
	if len(m["act"]) != 1 || m["act"][0].Version != "vb" || len(m["other"]) != 1 {
		t.Fatalf("%+v", m)
	}
}
