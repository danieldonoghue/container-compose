package runtime

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
)

func TestKeychainArgs(t *testing.T) {
	args, err := KeychainSetArgs("container-compose /src/a", "db_pass")
	if err != nil || !slices.Equal(args, []string{"add-generic-password", "-U", "-s", "container-compose /src/a", "-a", "db_pass", "-w"}) {
		t.Errorf("set: %q %v", args, err)
	}
	for _, bad := range [][2]string{{"", "a"}, {"s", ""}, {"s", "-w"}, {"s", "a\nb"}, {"-s", "a"}} {
		if _, err := KeychainFindArgs(bad[0], bad[1]); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// The test binary acts as security (see TestMain in apple_test.go).
func TestKeychainGet(t *testing.T) {
	exe, _ := os.Executable()
	k := &Keychain{bin: exe}
	t.Setenv(helperEnv, "keychain-found")
	if v, err := k.Get(context.Background(), "s", "a"); err != nil || v != "value = with spaces" {
		t.Errorf("got %q, %v", v, err)
	}
	t.Setenv(helperEnv, "keychain-missing")
	if _, err := k.Get(context.Background(), "s", "a"); !errors.Is(err, ErrNoSecret) {
		t.Errorf("got %v, want ErrNoSecret", err)
	}
}
