//go:build linux

package hardening

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

const (
	helperEnv   = "CODEFORGE_HARDENING_HELPER"
	secretEnv   = "CODEFORGE_HARDENING_SECRET"
	secretValue = "s3cret-value-for-test"
)

// TestMain doubles as the helper process: with helperEnv set it plays the
// server (optionally hardened), prints "ready" and waits for stdin to close.
func TestMain(m *testing.M) {
	if mode := os.Getenv(helperEnv); mode != "" {
		if mode == "protected" {
			if err := ProtectProcess(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(2)
			}
		}
		fmt.Println("ready")
		buf := make([]byte, 1)
		_, _ = os.Stdin.Read(buf)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// startHelper runs a helper process holding a secret in its environment and
// returns its pid once it is ready.
func startHelper(t *testing.T, mode string) int {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), helperEnv+"="+mode, secretEnv+"="+secretValue)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	buf := make([]byte, 16)
	n, err := stdout.Read(buf)
	if err != nil || !strings.HasPrefix(string(buf[:n]), "ready") {
		t.Fatalf("helper did not start: %q, %v", buf[:n], err)
	}
	return cmd.Process.Pid
}

// A process with the same UID must not be able to read the environment of a
// protected process. This is the property the server relies on.
func TestProtectProcess_SameUIDCannotReadEnviron(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses the check; run as an unprivileged user")
	}

	unprotected := startHelper(t, "plain")
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", unprotected))
	if err != nil {
		t.Skipf("cannot read environ of an unprotected same-UID process (%v); "+
			"the platform already restricts it, nothing to compare against", err)
	}
	if !strings.Contains(string(data), secretValue) {
		t.Fatal("control read did not contain the secret; test setup is wrong")
	}

	protected := startHelper(t, "protected")
	data, err = os.ReadFile(fmt.Sprintf("/proc/%d/environ", protected))
	if err == nil {
		t.Fatalf("read environ of a protected process (%d bytes, secret present: %v)",
			len(data), strings.Contains(string(data), secretValue))
	}
	if !errors.Is(err, fs.ErrPermission) && !errors.Is(err, syscall.EACCES) {
		t.Fatalf("unexpected error reading protected environ: %v", err)
	}
}
