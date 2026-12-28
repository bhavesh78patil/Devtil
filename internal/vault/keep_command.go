//go:build !windows

package vault

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

const service = "Devtil"

// The system's own command is asked rather than its library, which would need
// a C compiler and, on macOS, permission anew after every update.
var system keeper = func() keeper {
	if runtime.GOOS == "darwin" {
		return keychain{}
	}
	return secretService{}
}()

// call runs a command with input on its standard input: an argument would show
// in the list of processes. It may have to wait for the developer to unlock.
func call(input string, bin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = strings.NewReader(input)
	cmd.Env = os.Environ()
	if run := fmt.Sprintf("/run/user/%d", os.Getuid()); os.Getenv("XDG_RUNTIME_DIR") == "" {
		if _, err := os.Stat(run); err == nil { // a coding tool may start Devtil without it
			cmd.Env = append(cmd.Env, "XDG_RUNTIME_DIR="+run)
		}
	}
	var errb strings.Builder
	cmd.Stderr = &errb
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", errors.New("it did not answer")
	}
	if err != nil {
		if m := strings.TrimSpace(errb.String()); m != "" {
			return "", errors.New(m)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func decode(s string, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	if s == "" {
		return nil, errors.New("it is not there any more")
	}
	return base64.StdEncoding.DecodeString(s)
}

type keychain struct{}

const security = "/usr/bin/security"

func (keychain) name() string { return "The macOS keychain" }
func (keychain) available() error {
	_, err := os.Stat(security)
	return err
}
func (keychain) put(id string, key []byte) ([]byte, error) {
	// -i takes the command from standard input, and reports failure only there
	out, err := call(fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s\n", service, id, base64.StdEncoding.EncodeToString(key)), security, "-i")
	if err == nil && out != "" {
		err = errors.New(out)
	}
	return nil, err
}
func (keychain) get(id string, _ []byte) ([]byte, error) {
	return decode(call("", security, "find-generic-password", "-s", service, "-a", id, "-w"))
}
func (keychain) del(id string) error {
	_, err := call("", security, "delete-generic-password", "-s", service, "-a", id)
	return err
}

type secretService struct{}

func (secretService) name() string { return "The system's keyring" }
func (secretService) available() error {
	if _, err := exec.LookPath("secret-tool"); err != nil {
		return errors.New("it needs the secret-tool command (package libsecret-tools or libsecret) and a keyring such as GNOME Keyring or KWallet")
	}
	return nil
}
func (secretService) put(id string, key []byte) ([]byte, error) {
	_, err := call(base64.StdEncoding.EncodeToString(key), "secret-tool", "store", "--label=Devtil", "service", service, "id", id)
	return nil, err
}
func (secretService) get(id string, _ []byte) ([]byte, error) {
	return decode(call("", "secret-tool", "lookup", "service", service, "id", id))
}
func (secretService) del(id string) error {
	_, err := call("", "secret-tool", "clear", "service", service, "id", id)
	return err
}
