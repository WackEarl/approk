package admin

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

func isValidation(err error, want string) bool {
	var ve *action.ValidationError
	return errors.As(err, &ve) && strings.Contains(err.Error(), want)
}

func TestPasswordTooLongIsRefused(t *testing.T) {
	st := openStore(t)
	// The limit is in bytes: 513 two-byte characters are too long.
	for _, long := range []string{strings.Repeat("x", auth.MaxPasswordLen+1), strings.Repeat("\u00e9", auth.MaxPasswordLen/2+1)} {
		if _, err := CreateUser(t.Context(), st, "t", "long", long, auth.RoleViewer); !isValidation(err, "at most") {
			t.Errorf("create with %d bytes: %v", len(long), err)
		}
	}
	limit := strings.Repeat("x", auth.MaxPasswordLen)
	if _, err := CreateUser(t.Context(), st, "t", "limit", limit, auth.RoleViewer); err != nil {
		t.Fatal(err)
	}
	if err := ResetPassword(t.Context(), st, "t", "limit", limit+"x"); !isValidation(err, "at most") {
		t.Errorf("reset with 1025 bytes: %v", err)
	}
	if err := ResetPassword(t.Context(), st, "t", "limit", limit); err != nil {
		t.Errorf("reset with 1024 bytes: %v", err)
	}
}

func TestCreateClientActionsAreChecked(t *testing.T) {
	paths := map[string]func(*store.Store, store.Permissions) (*store.Client, error){
		"new token": func(st *store.Store, p store.Permissions) (*store.Client, error) {
			c, _, err := CreateClient(t.Context(), st, "t", "bot", p)
			return c, err
		},
		"given token": func(st *store.Store, p store.Permissions) (*store.Client, error) {
			return CreateClientWithToken(t.Context(), st, "t", "bot", "apk_01234567_"+strings.Repeat("ab12", 12), p)
		},
	}
	for name, create := range paths {
		t.Run(name, func(t *testing.T) {
			st := openStore(t)
			for want, list := range map[string][]string{
				"actions: contains an empty entry": {"a", ""},
				`actions: "a" is listed twice`:     {"a", "a "},
			} {
				if _, err := create(st, store.Permissions{Actions: list}); !isValidation(err, want) {
					t.Errorf("%q: %v, want %q", list, err, want)
				}
			}
			c, err := create(st, store.Permissions{Actions: []string{" a ", "b\n"}})
			if err != nil {
				t.Fatal(err)
			}
			got, err := st.ClientByID(t.Context(), c.ID)
			if err != nil || !slices.Equal(got.Permissions.Actions, []string{"a", "b"}) {
				t.Errorf("stored %+v, %v", got, err)
			}
		})
	}
}
