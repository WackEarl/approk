package store

import (
	"errors"
	"testing"
	"time"
)

func submit(t *testing.T, s *Store, id, action string, expires time.Duration) *SavedVersion {
	t.Helper()
	v := &SavedVersion{ID: id, ActionID: action, Definition: "id: " + action, CodeHash: "h-" + id, Version: "v-" + id,
		ClientID: "c1", ExpiresAt: time.Now().Add(expires)}
	if err := s.CreateSavedVersion(t.Context(), v); err != nil {
		t.Fatalf("CreateSavedVersion(%s): %v", id, err)
	}
	return v
}

func TestSavedActionVersionLifecycle(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	v1 := submit(t, s, "s1", "deploy", time.Hour)
	if v1.VersionNo != 1 || v1.State != VersionPending {
		t.Fatalf("first submission = version %d, state %q", v1.VersionNo, v1.State)
	}
	if err := s.CreateSavedVersion(ctx, &SavedVersion{ID: "dup", ActionID: "deploy", ExpiresAt: time.Now().Add(time.Hour)}); err == nil {
		t.Error("a second pending version of the same action was accepted")
	}
	if p, err := s.PendingSavedVersion(ctx, "deploy"); err != nil || p.ID != "s1" {
		t.Fatalf("PendingSavedVersion() = %+v, %v", p, err)
	}
	if n, _ := s.CountPendingSaved(ctx, "c1"); n != 1 {
		t.Errorf("CountPendingSaved(c1) = %d, want 1", n)
	}
	if list, _ := s.PendingSavedVersions(ctx); len(list) != 1 {
		t.Errorf("PendingSavedVersions() = %d, want 1", len(list))
	}
	if _, err := s.ActiveSavedVersion(ctx, "deploy"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ActiveSavedVersion(before approval) = %v, want ErrNotFound", err)
	}
	if _, err := s.SavedActionByID(ctx, "deploy"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SavedActionByID(before approval) = %v, want ErrNotFound", err)
	}

	if err := s.ActivateSavedVersion(ctx, "s1", "alice"); err != nil {
		t.Fatalf("ActivateSavedVersion() = %v", err)
	}
	active, err := s.ActiveSavedVersion(ctx, "deploy")
	if err != nil || active.ID != "s1" || active.DecidedBy != "alice" || active.DecidedAt.IsZero() {
		t.Fatalf("ActiveSavedVersion() = %+v, %v", active, err)
	}
	if err := s.ActivateSavedVersion(ctx, "s1", "alice"); err == nil {
		t.Error("activating an already active version = nil, want an error")
	}

	// A new version replaces the active one when approved.
	v2 := submit(t, s, "s2", "deploy", time.Hour)
	if v2.VersionNo != 2 {
		t.Fatalf("second submission = version %d, want 2", v2.VersionNo)
	}
	if err := s.ActivateSavedVersion(ctx, "s2", "bob"); err != nil {
		t.Fatal(err)
	}
	if old, _ := s.SavedVersionByID(ctx, "s1"); old.State != VersionSuperseded {
		t.Errorf("old version state = %q, want superseded", old.State)
	}
	all, err := s.SavedVersionsOf(ctx, "deploy")
	if err != nil || len(all) != 2 || all[0].ID != "s2" {
		t.Fatalf("SavedVersionsOf() = %v, %v; want the newest first", all, err)
	}
	heads, versions, err := s.SavedActions(ctx)
	if err != nil || len(heads) != 1 || heads[0].ActiveVersionNo != 2 || versions[0].ID != "s2" || versions[0].Definition != "id: deploy" {
		t.Fatalf("SavedActions() = %v, %v, %v", heads, versions, err)
	}

	// Disable and delete.
	if err := s.SetSavedState(ctx, "deploy", SavedDisabled); err != nil {
		t.Fatal(err)
	}
	if h, _ := s.SavedActionByID(ctx, "deploy"); h.State != SavedDisabled {
		t.Errorf("state = %q, want disabled", h.State)
	}
	if heads, _, _ := s.SavedActions(ctx); len(heads) != 1 {
		t.Errorf("SavedActions() lists %d, want the disabled action too", len(heads))
	}
	if err := s.SetSavedState(ctx, "deploy", SavedDeleted); err != nil {
		t.Fatal(err)
	}
	if heads, _, _ := s.SavedActions(ctx); len(heads) != 0 {
		t.Errorf("SavedActions() lists %d, want the deleted action hidden", len(heads))
	}
	if err := s.SetSavedState(ctx, "deploy", SavedActive); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetSavedState(deleted action) = %v, want ErrNotFound", err)
	}
	// Approving a new version brings a deleted action back.
	submit(t, s, "s3", "deploy", time.Hour)
	if err := s.ActivateSavedVersion(ctx, "s3", "alice"); err != nil {
		t.Fatal(err)
	}
	if h, _ := s.SavedActionByID(ctx, "deploy"); h.State != SavedActive || h.ActiveVersionNo != 3 {
		t.Errorf("after approving over a deleted action: %+v, want active at version 3", h)
	}
}

func TestSavedVersionDenyAndExpire(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	submit(t, s, "s1", "a", time.Hour)
	if err := s.CloseSavedVersion(ctx, "s1", VersionDenied, "alice", "not now"); err != nil {
		t.Fatal(err)
	}
	v, _ := s.SavedVersionByID(ctx, "s1")
	if v.State != VersionDenied || v.DecidedBy != "alice" || v.DenyReason != "not now" {
		t.Errorf("denied version = %+v", v)
	}
	if err := s.CloseSavedVersion(ctx, "s1", VersionExpired, "", ""); err == nil {
		t.Error("closing a closed version = nil, want an error")
	}
	if _, err := s.SavedVersionByID(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SavedVersionByID(unknown) = %v, want ErrNotFound", err)
	}

	submit(t, s, "s2", "b", time.Hour)
	submit(t, s, "s3", "c", -time.Minute) // already past its deadline
	exp, err := s.ExpiredSavedVersions(ctx, time.Now())
	if err != nil || len(exp) != 1 || exp[0].ID != "s3" {
		t.Fatalf("ExpiredSavedVersions() = %v, %v; want only s3", exp, err)
	}
	if err := s.ActivateSavedVersion(ctx, "s3", "alice"); err == nil {
		t.Error("an expired submission could be approved")
	}
}

func TestTamperedDefinitionIsStored(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	submit(t, s, "s1", "a", time.Hour)
	if err := s.TamperDefinitionForTest(ctx, "s1", "id: other"); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.SavedVersionByID(ctx, "s1"); v.Definition != "id: other" || v.CodeHash != "h-s1" {
		t.Errorf("version after tampering = definition %q, code hash %q; want the definition changed and the hash kept", v.Definition, v.CodeHash)
	}
}
