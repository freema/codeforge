//go:build !linux

package hardening

// ProtectProcess is a no-op outside Linux: the protection relies on the Linux
// dumpable flag. The published images are Linux-only.
func ProtectProcess() error { return nil }
