package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"unicode"
)

// SecurityBin is the macOS keychain tool. The path is fixed, the same as for container (D16).
const SecurityBin = "/usr/bin/security"

// ErrNoSecret: the keychain has no item for the name (exit code 44 of security).
var ErrNoSecret = errors.New("not in the keychain")

// Keychain reads and writes generic passwords for external secrets. It lives in internal/runtime,
// because only this package starts processes (CLAUDE.md rule 2).
type Keychain struct{ bin string }

func NewKeychain() *Keychain { return &Keychain{bin: SecurityBin} }

func checkKeychainName(kind, s string) error {
	if s == "" || len(s) > 512 || strings.HasPrefix(s, "-") || strings.ContainsFunc(s, unicode.IsControl) {
		return fmt.Errorf("invalid keychain %s %s", kind, strconv.Quote(s))
	}
	return nil
}

// KeychainFindArgs gives the argv to read a value. The value never goes into argv.
func KeychainFindArgs(service, account string) ([]string, error) {
	if err := checkKeychainName("service", service); err != nil {
		return nil, err
	}
	if err := checkKeychainName("account", account); err != nil {
		return nil, err
	}
	return []string{"find-generic-password", "-s", service, "-a", account, "-w"}, nil
}

// KeychainSetArgs: -w at the end makes security ask for the value on the terminal.
func KeychainSetArgs(service, account string) ([]string, error) {
	if _, err := KeychainFindArgs(service, account); err != nil {
		return nil, err
	}
	return []string{"add-generic-password", "-U", "-s", service, "-a", account, "-w"}, nil
}

func KeychainDeleteArgs(service, account string) ([]string, error) {
	if _, err := KeychainFindArgs(service, account); err != nil {
		return nil, err
	}
	return []string{"delete-generic-password", "-s", service, "-a", account}, nil
}

// Get reads a value. The output has one newline at the end, which Get removes.
func (k *Keychain) Get(ctx context.Context, service, account string) (string, error) {
	args, err := KeychainFindArgs(service, account)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, k.bin, args...)
	cmd.Env = os.Environ()
	out := &limitedBuffer{max: 1 << 20}
	errOut := &limitedBuffer{max: maxStderr}
	cmd.Stdout, cmd.Stderr = out, errOut
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = waitDelay
	if err := cmd.Run(); err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok && ee.ExitCode() == 44 {
			return "", ErrNoSecret
		}
		return "", fmt.Errorf("security: %s", strings.TrimSpace(errOut.String()))
	}
	if out.overflow {
		return "", errors.New("security: the value is larger than 1 MiB")
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}

// Set asks for the value on the terminal of the user (security prompts two times).
func (k *Keychain) Set(service, account string, stdin io.Reader, stdout, stderr io.Writer) error {
	args, err := KeychainSetArgs(service, account)
	if err != nil {
		return err
	}
	return k.interactive(args, stdin, stdout, stderr)
}

func (k *Keychain) Delete(service, account string, stdout, stderr io.Writer) error {
	args, err := KeychainDeleteArgs(service, account)
	if err != nil {
		return err
	}
	err = k.interactive(args, nil, io.Discard, stderr)
	if ee, ok := errors.AsType[*exec.ExitError](err); ok && ee.ExitCode() == 44 {
		return ErrNoSecret
	}
	return err
}

func (k *Keychain) interactive(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd := exec.Command(k.bin, args...)
	cmd.Env = os.Environ()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	return cmd.Run()
}
