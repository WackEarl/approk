package action

import "testing"

func TestSecretDefaultOutputCopy(t *testing.T) {
	a := &Action{ID: "a", Params: []Param{
		{Name: "text", Secret: true, Default: "s3cret-value"},
		{Name: "empty", Secret: true, Default: ""},
		{Name: "flag", Type: "bool", Secret: true, Default: false},
		{Name: "count", Type: "int", Secret: true, Default: 0},
		{Name: "none", Secret: true},
		{Name: "open", Default: "visible"},
	}}
	out := WithoutSecretDefaults(a)
	for i, want := range []any{"***", "***", "***", "***", nil, "visible"} {
		if got := out.Params[i].Default; got != want {
			t.Errorf("%s: %v, want %v", out.Params[i].Name, got, want)
		}
	}
	for i, want := range []any{"s3cret-value", "", false, 0, nil, "visible"} {
		if got := a.Params[i].Default; got != want {
			t.Errorf("%s: the original is %v, want %v", a.Params[i].Name, got, want)
		}
	}
}
