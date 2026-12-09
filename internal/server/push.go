package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/push"
	"github.com/WackEarl/approk/internal/store"
)

// Pusher is what the server needs from the Web Push service. A nil Pusher
// (push off or not configured) turns the endpoints into "not available".
type Pusher interface {
	PublicKey() string
	SendTest(ctx context.Context, userID, endpoint string) (int, error)
}

// SetPusher enables Web Push. Call it before the server handles requests.
func (s *Server) SetPusher(p Pusher) { s.pusher = p }

func (s *Server) routesPush() {
	m := s.mux
	m.HandleFunc("GET /api/v1/me/push", s.api(userOnly, s.apiPushState))
	m.HandleFunc("POST /api/v1/me/push/status", s.api(userOnly, s.apiPushStatus))
	m.HandleFunc("POST /api/v1/me/push/subscriptions", s.api(userOnly, s.apiPushSubscribe))
	m.HandleFunc("POST /api/v1/me/push/resubscribe", s.api(userOnly, s.apiPushResubscribe))
	m.HandleFunc("DELETE /api/v1/me/push/subscriptions/{id}", s.api(userOnly, s.apiPushDelete))
	m.HandleFunc("POST /api/v1/me/push/unsubscribe", s.api(userOnly, s.apiPushUnsubscribe))
	m.HandleFunc("POST /api/v1/me/push/test", s.api(userOnly, s.apiPushTest))
	m.HandleFunc("PUT /api/v1/me/push/prefs", s.api(userOnly, s.apiPushPrefs))
	m.HandleFunc("POST /account/push/prefs", s.web(userOnly, s.webPushPrefs))
	m.HandleFunc("POST /account/push/{id}/delete", s.web(userOnly, s.webPushDelete))
}

// pushBlock says why a caller cannot use notifications. It is not an error
// by itself: the state page shows the reason, the other endpoints refuse.
type pushBlock struct {
	status int
	code   string
	msg    string
}

func (b *pushBlock) err() *apiError { return errf(b.status, b.code, b.msg) }

// pushUnavailable explains why this caller cannot use notifications, or
// returns nil.
func (s *Server) pushUnavailable(p *principal) *pushBlock {
	switch {
	case s.pusher == nil:
		return &pushBlock{http.StatusServiceUnavailable, "push_disabled", "Web Push is not available on this server (turned off, or no https base_url or push.subject configured)"}
	case p.synthetic:
		return &pushBlock{http.StatusConflict, "push_unavailable", "notifications are not available in test mode"}
	case !p.canApprove():
		return &pushBlock{http.StatusForbidden, "forbidden", "only approvers and administrators get notifications"}
	}
	return nil
}

type pushDevice struct {
	ID            string    `json:"id"`
	Label         string    `json:"label"`
	CreatedAt     time.Time `json:"created_at"`
	LastSuccessAt time.Time `json:"last_success_at,omitzero"`
}

type pushPrefsJSON struct {
	OnHalted bool `json:"on_halted"`
	OnFailed bool `json:"on_failed"`
}

type pushState struct {
	Enabled   bool          `json:"enabled"`
	Reason    string        `json:"reason,omitempty"`
	PublicKey string        `json:"public_key,omitempty"`
	Devices   []pushDevice  `json:"devices"`
	Prefs     pushPrefsJSON `json:"prefs"`
}

func devicesOf(subs []*store.PushSubscription) []pushDevice {
	out := make([]pushDevice, 0, len(subs))
	for _, d := range subs {
		out = append(out, pushDevice{ID: d.ID, Label: d.Label, CreatedAt: d.CreatedAt, LastSuccessAt: d.LastSuccessAt})
	}
	return out
}

// pushStateOf collects what the account page and the API show.
func (s *Server) pushStateOf(ctx context.Context, p *principal) (*pushState, error) {
	st := &pushState{Devices: []pushDevice{}}
	if b := s.pushUnavailable(p); b != nil {
		st.Reason = b.msg
		return st, nil
	}
	subs, err := s.st.PushSubscriptions(ctx, p.user.ID)
	if err != nil {
		return nil, err
	}
	prefs, err := s.st.PushPrefsOf(ctx, p.user.ID)
	if err != nil {
		return nil, err
	}
	st.Enabled, st.PublicKey, st.Devices = true, s.pusher.PublicKey(), devicesOf(subs)
	st.Prefs = pushPrefsJSON{OnHalted: prefs.OnHalted, OnFailed: prefs.OnFailed}
	return st, nil
}

func (s *Server) apiPushState(w http.ResponseWriter, r *http.Request, p *principal) error {
	ctx := r.Context()
	st, err := s.pushStateOf(ctx, p)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, st)
	return nil
}

type pushSubscriptionIn struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	// ExpirationTime is part of PushSubscription.toJSON(); it is accepted and not used.
	ExpirationTime *float64 `json:"expirationTime"`
}

// apiPushStatus tells a browser whether its subscription is registered, so
// the page shows the right state and marks the device in the list.
func (s *Server) apiPushStatus(w http.ResponseWriter, r *http.Request, p *principal) error {
	if b := s.pushUnavailable(p); b != nil {
		return b.err()
	}
	var in struct {
		Endpoint string `json:"endpoint"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	sub, err := s.st.PushSubscriptionByEndpoint(r.Context(), p.user.ID, in.Endpoint)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{"registered": false})
		return nil
	} else if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"registered": true, "id": sub.ID})
	return nil
}

func (s *Server) apiPushSubscribe(w http.ResponseWriter, r *http.Request, p *principal) error {
	if b := s.pushUnavailable(p); b != nil {
		return b.err()
	}
	var in pushSubscriptionIn
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	p256dh, auth, err := push.ValidateSubscription(in.Endpoint, in.Keys.P256dh, in.Keys.Auth)
	if err != nil {
		return errf(http.StatusBadRequest, "bad_subscription", err.Error())
	}
	sub, again, err := s.st.SavePushSubscription(r.Context(), p.user.ID, in.Endpoint, p256dh, auth, deviceLabel(r.UserAgent()))
	if errors.Is(err, store.ErrTooManyDevices) {
		return errf(http.StatusConflict, "too_many_devices", "this account already has the maximum number of devices; remove one first")
	} else if err != nil {
		return err
	}
	if !again { // a repeated registration of the same device is not news
		s.audit(r.Context(), p.actor(), "push_subscribed", "", "", "device="+sub.ID+" label="+sub.Label+" host="+push.EndpointHost(in.Endpoint))
	}
	status := http.StatusOK
	if !again {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{"id": sub.ID, "label": sub.Label})
	return nil
}

// apiPushResubscribe is what the service worker calls when the browser
// replaced a subscription by itself (pushsubscriptionchange): the device
// keeps its ID, label and age and gets the new endpoint and keys. A device
// that is not registered (the user removed it) is not brought back, and an
// endpoint that belongs to another account is refused, never taken over.
func (s *Server) apiPushResubscribe(w http.ResponseWriter, r *http.Request, p *principal) error {
	if b := s.pushUnavailable(p); b != nil {
		return b.err()
	}
	var in struct {
		pushSubscriptionIn
		OldEndpoint string `json:"old_endpoint"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	p256dh, auth, err := push.ValidateSubscription(in.Endpoint, in.Keys.P256dh, in.Keys.Auth)
	if err != nil {
		return errf(http.StatusBadRequest, "bad_subscription", err.Error())
	}
	sub, err := s.st.ReplacePushEndpoint(r.Context(), p.user.ID, in.OldEndpoint, in.Endpoint, p256dh, auth)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return errf(http.StatusNotFound, "not_registered", "the old subscription is not registered for this account")
	case errors.Is(err, store.ErrEndpointInUse):
		return errf(http.StatusConflict, "endpoint_in_use", "the new subscription is registered for another account; subscribe again from the account page")
	case err != nil:
		return err
	}
	s.audit(r.Context(), p.actor(), "push_resubscribed", "", "", "device="+sub.ID+" label="+sub.Label+" host="+push.EndpointHost(in.Endpoint))
	writeJSON(w, http.StatusOK, map[string]any{"id": sub.ID, "label": sub.Label})
	return nil
}

// removePush deletes a device of the caller and records it.
func (s *Server) removePush(ctx context.Context, p *principal, sub *store.PushSubscription) error {
	ok, err := s.st.DeletePushSubscription(ctx, p.user.ID, sub.ID)
	if err != nil {
		return err
	}
	if ok {
		s.audit(ctx, p.actor(), "push_unsubscribed", "", "", "device="+sub.ID+" label="+sub.Label+" host="+push.EndpointHost(sub.Endpoint))
	}
	return nil
}

func (s *Server) apiPushDelete(w http.ResponseWriter, r *http.Request, p *principal) error {
	sub, err := s.st.PushSubscriptionByID(r.Context(), p.user.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := s.removePush(r.Context(), p, sub); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
	return nil
}

// Removing a device never depends on the push service or the role: an
// account that lost the approver role, or a server that turned push off,
// can still clean up.

// apiPushUnsubscribe is what the browser calls after it dropped its own
// subscription; it names the subscription by endpoint. Unknown endpoints
// are fine (already gone).
func (s *Server) apiPushUnsubscribe(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		Endpoint string `json:"endpoint"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	if sub, err := s.st.PushSubscriptionByEndpoint(r.Context(), p.user.ID, in.Endpoint); err == nil {
		if err := s.removePush(r.Context(), p, sub); err != nil {
			return err
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
	return nil
}

func (s *Server) apiPushTest(w http.ResponseWriter, r *http.Request, p *principal) error {
	if b := s.pushUnavailable(p); b != nil {
		return b.err()
	}
	var in struct {
		Endpoint string `json:"endpoint"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &in); err != nil {
			return err
		}
	}
	n, err := s.pusher.SendTest(r.Context(), p.user.ID, in.Endpoint)
	switch {
	case errors.Is(err, push.ErrNoDevice):
		return errf(http.StatusNotFound, "no_device", "no registered device; turn notifications on first")
	case errors.Is(err, push.ErrRateLimited):
		return errf(http.StatusTooManyRequests, "rate_limited", "a test notification was sent a moment ago; wait a few seconds")
	case errors.Is(err, push.ErrBusy):
		return errf(http.StatusServiceUnavailable, "busy", err.Error())
	case err != nil:
		return err
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": n})
	return nil
}

func (s *Server) apiPushPrefs(w http.ResponseWriter, r *http.Request, p *principal) error {
	if b := s.pushUnavailable(p); b != nil {
		return b.err()
	}
	var in pushPrefsJSON
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	if err := s.st.SetPushPrefs(r.Context(), p.user.ID, store.PushPrefs{OnHalted: in.OnHalted, OnFailed: in.OnFailed}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, in)
	return nil
}

func (s *Server) webPushPrefs(w http.ResponseWriter, r *http.Request, p *principal) error {
	if b := s.pushUnavailable(p); b != nil {
		return b.err()
	}
	prefs := store.PushPrefs{OnHalted: r.PostFormValue("on_halted") == "1", OnFailed: r.PostFormValue("on_failed") == "1"}
	if err := s.st.SetPushPrefs(r.Context(), p.user.ID, prefs); err != nil {
		return err
	}
	redirect(w, r, "/account", "Notification settings saved")
	return nil
}

func (s *Server) webPushDelete(w http.ResponseWriter, r *http.Request, p *principal) error {
	sub, err := s.st.PushSubscriptionByID(r.Context(), p.user.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := s.removePush(r.Context(), p, sub); err != nil {
		return err
	}
	redirect(w, r, "/account", "Device removed")
	return nil
}

// deviceLabel names a browser for the device list from its User-Agent, for
// example "Chrome on Android". The label is cosmetic: it is derived here, a
// client cannot choose it.
func deviceLabel(ua string) string {
	platform := "unknown device"
	for _, c := range []struct{ marker, name string }{
		{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"}, {"Windows", "Windows"},
		{"Macintosh", "Mac"}, {"CrOS", "ChromeOS"}, {"Linux", "Linux"},
	} {
		if strings.Contains(ua, c.marker) {
			platform = c.name
			break
		}
	}
	browser := "Browser"
	for _, c := range []struct{ marker, name string }{
		{"Edg/", "Edge"}, {"EdgA/", "Edge"}, {"EdgiOS/", "Edge"}, {"OPR/", "Opera"}, {"SamsungBrowser/", "Samsung Internet"},
		{"Firefox/", "Firefox"}, {"FxiOS/", "Firefox"}, {"CriOS/", "Chrome"}, {"Chrome/", "Chrome"}, {"Safari/", "Safari"},
	} {
		if strings.Contains(ua, c.marker) {
			browser = c.name
			break
		}
	}
	return browser + " on " + platform
}
