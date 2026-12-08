// Package testmode implements the opt-in test mode: running approk without
// sign-in on a test instance, so that automated UI and API tests can reach
// the approval screens without handling a password.
//
// The mode is read only from the command line and the process environment,
// never from the configuration file and never from the UI. Only
// authentication is skipped; approval logic is not part of this package.
package testmode

import (
	"flag"
	"fmt"
	"io"
	"strings"
)

// EnvEnable is the environment variable that turns test mode on ("1").
// `approk serve` and `approk doctor` also take the flag --test-mode.
const EnvEnable = "APPROK_TEST_MODE"

// Username is the account all requests act as in test mode. The account is
// stored disabled with an unusable password hash, so nobody can sign in as it.
const Username = "test-mode"

// LockedHash is the password hash of the test account. It matches no password.
const LockedHash = "!"

// Warning is the text shown wherever test mode announces itself.
const Warning = "TEST MODE: sign-in is off and every request acts as a full-rights test user. Never use this in production."

// FlagSet returns a flag set with the --test-mode flag and a function that
// combines it with the environment once the set has been parsed. A flag on
// the command line wins over the environment.
func FlagSet(name string, errOut io.Writer, getenv func(string) string) (*flag.FlagSet, func() (bool, error)) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(errOut)
	enable := fs.Bool("test-mode", false, "enable test mode: no sign-in, never for production ("+EnvEnable+"=1)")
	return fs, func() (bool, error) {
		given := false
		fs.Visit(func(f *flag.Flag) { given = given || f.Name == "test-mode" })
		if given {
			return *enable, nil
		}
		return FromEnv(getenv)
	}
}

// FromEnv reads the switch from the environment: unset, empty and "0" are
// off, "1" is on. Anything else is an error, so a typo cannot silently
// decide either way.
func FromEnv(getenv func(string) string) (bool, error) {
	switch v := strings.TrimSpace(getenv(EnvEnable)); v {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, fmt.Errorf("%s: %q is not valid, use 1 or 0", EnvEnable, v)
	}
}
