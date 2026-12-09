package store

import (
	"errors"
	"fmt"
	"testing"
)

func pushUsers(t *testing.T, s *Store) {
	t.Helper()
	for _, u := range []*User{
		{ID: "ua", Username: "alice", PasswordHash: "h", Role: "approver"},
		{ID: "ub", Username: "bob", PasswordHash: "h", Role: "viewer"},
		{ID: "uc", Username: "carol", PasswordHash: "h", Role: "admin"},
	} {
		if err := s.CreateUser(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPushSubscriptionLifecycle(t *testing.T) {
	s := open(t)
	pushUsers(t, s)
	p, again, err := s.SavePushSubscription(t.Context(), "ua", "https://push.example/1", "k1", "a1", "Android")
	if err != nil || again {
		t.Fatalf("first save: %v again=%v", err, again)
	}
	if _, again, err = s.SavePushSubscription(t.Context(), "ua", "https://push.example/1", "k2", "a2", "Android 2"); err != nil || !again {
		t.Fatalf("resave: %v again=%v", err, again)
	}
	got, err := s.PushSubscriptionByEndpoint(t.Context(), "ua", "https://push.example/1")
	if err != nil || got.ID != p.ID || got.P256dh != "k2" || got.Auth != "a2" || got.Label != "Android 2" {
		t.Fatalf("resave must replace the keys and keep the ID: %+v %v", got, err)
	}
	// the same browser profile moves to the next user who subscribes
	if _, again, err = s.SavePushSubscription(t.Context(), "uc", "https://push.example/1", "k3", "a3", "x"); err != nil || again {
		t.Fatalf("move: %v again=%v", err, again)
	}
	if list, _ := s.PushSubscriptions(t.Context(), "ua"); len(list) != 0 {
		t.Fatalf("the old user must not keep the endpoint: %+v", list)
	}
	if list, _ := s.PushSubscriptions(t.Context(), "uc"); len(list) != 1 || list[0].ID != p.ID {
		t.Fatalf("the new user must own it: %+v", list)
	}
	if _, err := s.PushSubscriptionByID(t.Context(), "ua", p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user's lookup: %v", err)
	}
	if ok, _ := s.DeletePushSubscription(t.Context(), "ua", p.ID); ok {
		t.Fatal("a user must not delete another user's device")
	}
	if err := s.TouchPushSubscription(t.Context(), p.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.PushSubscriptionByID(t.Context(), "uc", p.ID); got.LastSuccessAt.IsZero() {
		t.Fatal("last success not recorded")
	}
	if ok, err := s.DeletePushSubscription(t.Context(), "uc", p.ID); err != nil || !ok {
		t.Fatalf("delete: %v %v", ok, err)
	}
	if ok, _ := s.DeletePushSubscription(t.Context(), "", p.ID); ok {
		t.Fatal("second delete must report false")
	}
}

func TestPushSubscriptionLimit(t *testing.T) {
	s := open(t)
	pushUsers(t, s)
	for i := range MaxPushSubscriptions {
		if _, _, err := s.SavePushSubscription(t.Context(), "ua", fmt.Sprintf("https://push.example/%d", i), "k", "a", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.SavePushSubscription(t.Context(), "ua", "https://push.example/extra", "k", "a", ""); !errors.Is(err, ErrTooManyDevices) {
		t.Fatalf("limit: %v", err)
	}
	// re-subscribing an existing device is still fine at the limit
	if _, _, err := s.SavePushSubscription(t.Context(), "ua", "https://push.example/0", "k", "a", ""); err != nil {
		t.Fatal(err)
	}
}

func TestPushPrefsAndTargets(t *testing.T) {
	s := open(t)
	pushUsers(t, s)
	if p, err := s.PushPrefsOf(t.Context(), "ua"); err != nil || p.OnHalted || p.OnFailed {
		t.Fatalf("default prefs: %+v %v", p, err)
	}
	if err := s.SetPushPrefs(t.Context(), "ua", PushPrefs{OnHalted: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPushPrefs(t.Context(), "ua", PushPrefs{OnHalted: true, OnFailed: true}); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.PushPrefsOf(t.Context(), "ua"); !p.OnHalted || !p.OnFailed {
		t.Fatalf("prefs: %+v", p)
	}
	for _, c := range []struct{ user, ep string }{{"ua", "https://p/a"}, {"ub", "https://p/b"}, {"uc", "https://p/c"}} {
		if _, _, err := s.SavePushSubscription(t.Context(), c.user, c.ep, "k", "a", ""); err != nil {
			t.Fatal(err)
		}
	}
	targets, err := s.PushTargets(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var eps []string
	for _, tg := range targets {
		eps = append(eps, tg.Sub.Endpoint)
	}
	if fmt.Sprint(eps) != "[https://p/a https://p/c]" {
		t.Fatalf("viewers must not be targets: %v", eps)
	}
	if !targets[0].Prefs.OnHalted || targets[1].Prefs.OnHalted {
		t.Fatalf("prefs per target: %+v", targets)
	}
	if err := s.SetUserDisabled(t.Context(), "ua", true); err != nil {
		t.Fatal(err)
	}
	if targets, _ = s.PushTargets(t.Context()); len(targets) != 1 || targets[0].Sub.UserID != "uc" {
		t.Fatalf("disabled users must not be targets: %+v", targets)
	}
}

// A browser that replaces its subscription keeps its device: same ID, label
// and age, new endpoint and keys. Review nit: pushsubscriptionchange.
func TestReplacePushEndpoint(t *testing.T) {
	s := open(t)
	pushUsers(t, s)
	dev, _, err := s.SavePushSubscription(t.Context(), "ua", "https://push.example/old", "k1", "a1", "Phone")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.TouchPushSubscription(t.Context(), dev.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReplacePushEndpoint(t.Context(), "ua", "https://push.example/old", "https://push.example/new", "k2", "a2")
	if err != nil || got.ID != dev.ID || got.Endpoint != "https://push.example/new" || got.Label != "Phone" {
		t.Fatalf("replace: %+v %v", got, err)
	}
	list, _ := s.PushSubscriptions(t.Context(), "ua")
	if len(list) != 1 || list[0].ID != dev.ID || list[0].Endpoint != "https://push.example/new" || list[0].P256dh != "k2" || list[0].Auth != "a2" {
		t.Fatalf("stored device: %+v", list)
	}
	if !list[0].CreatedAt.Equal(dev.CreatedAt) {
		t.Fatal("the device keeps its age")
	}
	if !list[0].LastSuccessAt.IsZero() {
		t.Fatal("a new endpoint has not delivered anything yet")
	}
	if _, err := s.PushSubscriptionByEndpoint(t.Context(), "ua", "https://push.example/old"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the old endpoint must be gone: %v", err)
	}

	// Another user's device is never touched, and an unknown device is not created.
	if _, err := s.ReplacePushEndpoint(t.Context(), "ub", "https://push.example/new", "https://push.example/x", "k", "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user: %v", err)
	}
	if _, err := s.ReplacePushEndpoint(t.Context(), "ua", "https://push.example/unknown", "https://push.example/x", "k", "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown device: %v", err)
	}
	if list, _ := s.PushSubscriptions(t.Context(), "ua"); len(list) != 1 {
		t.Fatalf("nothing may be created: %+v", list)
	}

	// The new endpoint is already registered (the page registered it first): one device remains.
	other, _, err := s.SavePushSubscription(t.Context(), "ua", "https://push.example/dup", "kd", "ad", "Dup")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplacePushEndpoint(t.Context(), "ua", "https://push.example/new", "https://push.example/dup", "k3", "a3"); err != nil {
		t.Fatal(err)
	}
	list, _ = s.PushSubscriptions(t.Context(), "ua")
	if len(list) != 1 || list[0].ID != dev.ID || list[0].Endpoint != "https://push.example/dup" || list[0].P256dh != "k3" {
		t.Fatalf("merge: %+v (the duplicate %s must be gone)", list, other.ID)
	}

	// Same endpoint, new keys.
	if _, err := s.ReplacePushEndpoint(t.Context(), "ua", "https://push.example/dup", "https://push.example/dup", "k4", "a4"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.PushSubscriptionByEndpoint(t.Context(), "ua", "https://push.example/dup"); got.P256dh != "k4" {
		t.Fatalf("keys: %+v", got)
	}
}

// Review stage 2, B2: renewing a subscription never deletes or takes over
// the device of another user that already has the new endpoint.
func TestReplacePushEndpointRefusesAnEndpointOfAnotherUser(t *testing.T) {
	s := open(t)
	pushUsers(t, s)
	mine, _, err := s.SavePushSubscription(t.Context(), "ua", "https://push.example/mine", "k1", "a1", "Phone")
	if err != nil {
		t.Fatal(err)
	}
	theirs, _, err := s.SavePushSubscription(t.Context(), "ub", "https://push.example/theirs", "k2", "a2", "Tablet")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplacePushEndpoint(t.Context(), "ua", "https://push.example/mine", "https://push.example/theirs", "k3", "a3"); !errors.Is(err, ErrEndpointInUse) {
		t.Fatalf("an endpoint of another user: %v", err)
	}
	got, err := s.PushSubscriptionByEndpoint(t.Context(), "ub", "https://push.example/theirs")
	if err != nil || got.ID != theirs.ID || got.P256dh != "k2" || got.UserID != "ub" {
		t.Fatalf("the other user's device was touched: %+v %v", got, err)
	}
	got, err = s.PushSubscriptionByEndpoint(t.Context(), "ua", "https://push.example/mine")
	if err != nil || got.ID != mine.ID || got.P256dh != "k1" {
		t.Fatalf("the device must stay as it was: %+v %v", got, err)
	}
}

// A "gone" answer removes a device only while it still has the endpoint that was asked.
func TestDeleteGonePushSubscriptionMatchesTheEndpoint(t *testing.T) {
	s := open(t)
	pushUsers(t, s)
	dev, _, err := s.SavePushSubscription(t.Context(), "ua", "https://push.example/old", "k1", "a1", "Phone")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplacePushEndpoint(t.Context(), "ua", "https://push.example/old", "https://push.example/new", "k2", "a2"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DeleteGonePushSubscription(t.Context(), dev.ID, "https://push.example/old"); err != nil || ok {
		t.Fatalf("a replaced endpoint removed the device: %v %v", ok, err)
	}
	if ok, err := s.DeleteGonePushSubscription(t.Context(), dev.ID, "https://push.example/new"); err != nil || !ok {
		t.Fatalf("the current endpoint must remove it: %v %v", ok, err)
	}
	if _, err := s.PushSubscriptionByID(t.Context(), "ua", dev.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("device still there: %v", err)
	}
}
