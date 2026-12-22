//go:build linux

package hardening

import (
	"fmt"
	"syscall"
)

// prctl(2) option, from <linux/prctl.h>.
const prSetDumpable = 4

// ProtectProcess marks the server process as non-dumpable.
//
// The AI CLI is a child of the server and, in the published image, runs under
// the same UID. For a dumpable process the kernel lets any process with that
// UID read /proc/<pid>/environ and /proc/<pid>/mem and attach with ptrace, so
// the allowlisted environment the CLI is started with would not stop it from
// reading the server's own environment (encryption key, operator token, Redis
// URL). Clearing the dumpable flag makes the kernel own those /proc entries as
// root and refuse ptrace access from unprivileged processes.
//
// The flag is per process and is reset on execve, so child processes are not
// affected. It also disables core dumps of the server, which would contain the
// same secrets.
//
// This does not protect files the shared UID can read (the SQLite database,
// other workspaces) or network services such as Redis.
func ProtectProcess() error {
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetDumpable, 0, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("prctl(PR_SET_DUMPABLE, 0): %w", errno)
	}
	return nil
}
