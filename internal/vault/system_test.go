//go:build !windows

package vault

import (
	"bytes"
	"os"
	"testing"
)

// Uses the real keychain of the machine, so only when asked to:
// DEVTIL_TEST_KEYCHAIN=1 go test ./internal/vault
func TestSystemKeychain(t *testing.T) {
	if os.Getenv("DEVTIL_TEST_KEYCHAIN") == "" {
		t.Skip("DEVTIL_TEST_KEYCHAIN is not set")
	}
	key := bytes.Repeat([]byte{7, 0, 255, 10}, 8)
	w, err := system.put("devtil-test", key)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := system.get("devtil-test", w); err != nil || !bytes.Equal(got, key) {
		t.Errorf("%v %v", got, err)
	}
	if err := system.del("devtil-test"); err != nil {
		t.Error(err)
	}
	if _, err := system.get("devtil-test", w); err == nil {
		t.Error("it is still there")
	}
}
