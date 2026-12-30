package server

import (
	"net/url"
	"strings"
	"testing"
)

func TestAuditBadRange(t *testing.T) {
	en := newEnv(t)
	api := en.session("alice")
	web := webLogin(t, en, "alice")
	for _, c := range []struct{ name, value string }{{"from", "gestern"}, {"to", "2026-13-01"}} {
		q := "?" + c.name + "=" + url.QueryEscape(c.value)
		var e struct {
			Code    string
			Message string `json:"error"`
		}
		if st := api.do("GET", "/api/v1/audit"+q, nil, &e); st != 400 || e.Code != "bad_request" || !strings.Contains(e.Message, c.name) {
			t.Errorf("api %s: %d %+v", q, st, e)
		}
		if st, body := web.page("/audit" + q); st != 400 || strings.Contains(body, "<table") {
			t.Errorf("web %s: %d\n%s", q, st, body)
		}
	}
	for _, v := range []string{"", "2020-01-02T15:04:05Z", "2020-01-02T15:04", "2020-01-02"} {
		q := "?from=" + url.QueryEscape(v) + "&to="
		if st := api.do("GET", "/api/v1/audit"+q, nil, nil); st != 200 {
			t.Errorf("api %s: %d", q, st)
		}
		if st, _ := web.page("/audit?to=" + url.QueryEscape(v)); st != 200 {
			t.Errorf("web to=%s: %d", v, st)
		}
	}
}
