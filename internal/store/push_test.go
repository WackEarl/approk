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
		if err := s.CreateUser(u); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPushSubscriptionLifecycle(t *testing.T) {
	s := open(t)
	pushUsers(t, s)
	p, again, err := s.SavePushSubscription("ua", "https://push.example/1", "k1", "a1", "Android")
	if err != nil || again {
		t.Fatalf("first save: %v again=%v", err, again)
	}
	if _, again, err = s.SavePushSubscription("ua", "https://push.example/1", "k2", "a2", "Android 2"); err != nil || !again {
		t.Fatalf("resave: %v again=%v", err, again)
	}
	got, err := s.PushSubscriptionByEndpoint("ua", "https://push.example/1")
	if err != nil || got.ID != p.ID || got.P256dh != "k2" || got.Auth != "a2" || got.Label != "Android 2" {
		t.Fatalf("resave must replace the keys and keep the ID: %+v %v", got, err)
	}
	// the same browser profile moves to the next user who subscribes
	if _, again, err = s.SavePushSubscription("uc", "https://push.example/1", "k3", "a3", "x"); err != nil || again {
		t.Fatalf("move: %v again=%v", err, again)
	}
	if list, _ := s.PushSubscriptions("ua"); len(list) != 0 {
		t.Fatalf("the old user must not keep the endpoint: %+v", list)
	}
	if list, _ := s.PushSubscriptions("uc"); len(list) != 1 || list[0].ID != p.ID {
		t.Fatalf("the new user must own it: %+v", list)
	}
	if _, err := s.PushSubscriptionByID("ua", p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user's lookup: %v", err)
	}
	if ok, _ := s.DeletePushSubscription("ua", p.ID); ok {
		t.Fatal("a user must not delete another user's device")
	}
	if err := s.TouchPushSubscription(p.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.PushSubscriptionByID("uc", p.ID); got.LastSuccessAt.IsZero() {
		t.Fatal("last success not recorded")
	}
	if ok, err := s.DeletePushSubscription("uc", p.ID); err != nil || !ok {
		t.Fatalf("delete: %v %v", ok, err)
	}
	if ok, _ := s.DeletePushSubscription("", p.ID); ok {
		t.Fatal("second delete must report false")
	}
}

func TestPushSubscriptionLimit(t *testing.T) {
	s := open(t)
	pushUsers(t, s)
	for i := range MaxPushSubscriptions {
		if _, _, err := s.SavePushSubscription("ua", fmt.Sprintf("https://push.example/%d", i), "k", "a", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.SavePushSubscription("ua", "https://push.example/extra", "k", "a", ""); !errors.Is(err, ErrTooManyDevices) {
		t.Fatalf("limit: %v", err)
	}
	// re-subscribing an existing device is still fine at the limit
	if _, _, err := s.SavePushSubscription("ua", "https://push.example/0", "k", "a", ""); err != nil {
		t.Fatal(err)
	}
}

func TestPushPrefsAndTargets(t *testing.T) {
	s := open(t)
	pushUsers(t, s)
	if p, err := s.PushPrefsOf("ua"); err != nil || p.OnHalted || p.OnFailed {
		t.Fatalf("default prefs: %+v %v", p, err)
	}
	if err := s.SetPushPrefs("ua", PushPrefs{OnHalted: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPushPrefs("ua", PushPrefs{OnHalted: true, OnFailed: true}); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.PushPrefsOf("ua"); !p.OnHalted || !p.OnFailed {
		t.Fatalf("prefs: %+v", p)
	}
	for _, c := range []struct{ user, ep string }{{"ua", "https://p/a"}, {"ub", "https://p/b"}, {"uc", "https://p/c"}} {
		if _, _, err := s.SavePushSubscription(c.user, c.ep, "k", "a", ""); err != nil {
			t.Fatal(err)
		}
	}
	targets, err := s.PushTargets()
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
	if err := s.SetUserDisabled("ua", true); err != nil {
		t.Fatal(err)
	}
	if targets, _ = s.PushTargets(); len(targets) != 1 || targets[0].Sub.UserID != "uc" {
		t.Fatalf("disabled users must not be targets: %+v", targets)
	}
}
