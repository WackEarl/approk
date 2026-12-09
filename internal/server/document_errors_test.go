package server

import (
	"encoding/base64"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// The HTTP status of a rejected document follows the error class, not its
// text: a bad attachment name that happens to contain "the limit is" is a
// 400, and only the size limit answers 413.
func TestDocumentRejectStatusFollowsErrorClass(t *testing.T) {
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{ShareDocument: true}))
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nfake"))
	var e map[string]any
	st := bot.do("POST", "/api/v1/documents", map[string]any{"title": "x", "format": "markdown", "content": "![a](a.png)",
		"attachments": []map[string]string{{"name": "the limit is 1", "mime": "image/png", "data": png}}}, &e)
	if st != 400 || e["code"] != "bad_request" {
		t.Fatalf("bad attachment name: %d %v, want 400 bad_request", st, e)
	}
}
