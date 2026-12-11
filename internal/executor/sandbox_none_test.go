package executor

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/sandbox"
)

// A-SBX-NONE: profile none without a separate script user runs the script as
// approk's own user with nothing confining it, so it is refused unless
// sandbox.allow_unconfined is set, whatever sandbox.required says.
func TestSandboxNoneWithoutSeparateUserIsRefused(t *testing.T) {
	for _, required := range []bool{false, true} {
		b := newSbox(t, config.Executor{Sandbox: "none"}, SandboxOptions{Required: required})
		_, _, err := b.run("true", nil)
		if err == nil || !strings.Contains(err.Error(), "sandbox none without a separate script user") {
			t.Errorf("required=%v: err = %v, want a refusal of the unconfined none profile", required, err)
		}
	}
	// With allow_unconfined the operator accepts it.
	b := newSbox(t, config.Executor{Sandbox: "none"}, SandboxOptions{AllowUnconfined: true})
	if res, _, err := b.run("true", nil); err != nil || !res.OK() {
		t.Errorf("none with allow_unconfined: %v %+v", err, res)
	}
	// With a separate script user, none stays allowed.
	if _, err := sandbox.Enforce(sandbox.Spec{Profile: sandbox.None, RunAs: sandbox.RunAs{UID: 10001, GID: 10001, Set: true}}); err != nil {
		t.Errorf("none with a separate user: %v", err)
	}
}
