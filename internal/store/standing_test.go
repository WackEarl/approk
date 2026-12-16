package store

import "testing"

// A revocation is kept per version: revoking B does not replace the one of A,
// restoring deletes one version only.
func TestStandingRevocationsPerVersion(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.RevokeStanding(ctx, "act", "va", "user:alice"); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeStanding(ctx, "act", "vb", "user:bob"); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeStanding(ctx, "act", "va", "user:carol"); err != nil { // again: replaces its own row
		t.Fatal(err)
	}
	if err := s.RevokeStanding(ctx, "other", "va", "user:alice"); err != nil {
		t.Fatal(err)
	}
	m, err := s.Revocations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(m["act"]) != 2 || len(m["other"]) != 1 {
		t.Fatalf("%+v", m)
	}
	if m["act"][0].Version != "va" || m["act"][0].RevokedBy != "user:carol" {
		t.Fatalf("the newest first: %+v %+v", m["act"][0], m["act"][1])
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
