package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"testing"
	"time"
)

func TestMetricsServerTimeouts(t *testing.T) {
	srv := newMetricsServer(http.NotFoundHandler())
	for _, c := range []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"ReadHeaderTimeout", srv.ReadHeaderTimeout, 10 * time.Second},
		{"ReadTimeout", srv.ReadTimeout, time.Minute},
		{"WriteTimeout", srv.WriteTimeout, 2 * time.Minute},
		{"IdleTimeout", srv.IdleTimeout, 2 * time.Minute},
	} {
		if c.got != c.want {
			t.Errorf("metrics server %s = %v, want %v", c.name, c.got, c.want)
		}
	}
	if srv.Handler == nil {
		t.Error("metrics server has no handler")
	}
}

// serve must build the separate metrics server with newMetricsServer, so
// that the timeouts above are the ones it runs with.
func TestServeUsesMetricsServerConstructor(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
			return true
		}
		if id, ok := as.Lhs[0].(*ast.Ident); !ok || id.Name != "metricsSrv" {
			return true
		}
		if call, ok := as.Rhs[0].(*ast.CallExpr); ok {
			if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "newMetricsServer" {
				found = true
			}
		}
		return true
	})
	if !found {
		t.Error("serve does not assign metricsSrv = newMetricsServer(...); the separate metrics server may lack timeouts")
	}
}
