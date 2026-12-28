package server

import (
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

func TestDocumentTextRefused(t *testing.T) {
	en, dir := importEnv(t, 0)
	put(t, dir+"/bot/run\n1/a.png", testPNG(t, 2, 2))
	bot := en.bearer(en.client("bot", store.Permissions{ShareDocument: true}))
	named := docBody("run\n1/a.png")
	titled := map[string]any{"title": "invoice\u202egnp", "format": "text", "content": "x"}
	for name, body := range map[string]map[string]any{"path": named, "title": titled} {
		var e map[string]any
		if st := bot.do("POST", "/api/v1/documents", body, &e); st != 400 {
			t.Errorf("%s: %d %v", name, st, e)
		}
	}
	as, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "document_shared", Limit: 10})
	if err != nil || len(as) != 0 {
		t.Fatalf("audit = %+v, %v", as, err)
	}
}
