package callback

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/engine"
)

// The result observer hears the final outcome of each delivery, once.
func TestResultObserver(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		want   string
	}{
		{"delivered", http.StatusNoContent, "delivered"},
		{"failed", http.StatusForbidden, "failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			en := newEnv(t, true)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
			}))
			defer srv.Close()
			en.client(t, srv.URL+"/hook")
			runID := en.run(t)
			var mu sync.Mutex
			var got []string
			en.d.SetResultObserver(func(outcome string) {
				mu.Lock()
				got = append(got, outcome)
				mu.Unlock()
			})
			en.d.Start(t.Context())
			en.d.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: runID})
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				mu.Lock()
				n := len(got)
				mu.Unlock()
				if n > 0 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(got) != 1 || got[0] != tt.want {
				t.Errorf("observer got %v, want [%s]", got, tt.want)
			}
		})
	}
}
