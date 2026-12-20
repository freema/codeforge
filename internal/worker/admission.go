package worker

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// AdmissionOptions are the host-pressure thresholds a worker checks before it
// takes the next session. A zero threshold is not checked.
type AdmissionOptions struct {
	Enabled           bool
	MaxLoadPerCPU     float64
	MinMemAvailableMB int64
	CheckInterval     time.Duration
}

// HostStats is a snapshot of host pressure, already narrowed to the cgroup
// limits when the process runs in one.
type HostStats struct {
	Load1          float64
	CPUs           float64
	MemAvailableMB int64
	MemKnown       bool
}

// HostReader reads the current host pressure.
type HostReader interface {
	Read() (HostStats, error)
}

// admit decides whether a worker may take the next session. The reason names
// the first threshold that was exceeded.
func admit(s HostStats, o AdmissionOptions) (bool, string) {
	if !o.Enabled {
		return true, ""
	}
	if o.MaxLoadPerCPU > 0 && s.CPUs > 0 && s.Load1/s.CPUs > o.MaxLoadPerCPU {
		return false, "load"
	}
	if o.MinMemAvailableMB > 0 && s.MemKnown && s.MemAvailableMB < o.MinMemAvailableMB {
		return false, "memory"
	}
	return true, ""
}

// ProcHostReader reads /proc and cgroup v2 files below Root ("/" in
// production, a fixture directory in tests).
type ProcHostReader struct {
	Root   string
	NumCPU func() int
}

// NewProcHostReader returns a reader for the live host.
func NewProcHostReader() *ProcHostReader {
	return &ProcHostReader{Root: "/", NumCPU: runtime.NumCPU}
}

func (r *ProcHostReader) path(p string) string {
	return filepath.Join(r.Root, p)
}

// Read returns load, CPUs and available memory. The cgroup files are optional;
// /proc/loadavg and /proc/meminfo are not.
func (r *ProcHostReader) Read() (HostStats, error) {
	var s HostStats

	load, err := os.ReadFile(r.path("proc/loadavg"))
	if err != nil {
		return s, fmt.Errorf("reading loadavg: %w", err)
	}
	fields := strings.Fields(string(load))
	if len(fields) == 0 {
		return s, fmt.Errorf("parsing loadavg: empty")
	}
	if s.Load1, err = strconv.ParseFloat(fields[0], 64); err != nil {
		return s, fmt.Errorf("parsing loadavg: %w", err)
	}

	numCPU := runtime.NumCPU
	if r.NumCPU != nil {
		numCPU = r.NumCPU
	}
	s.CPUs = float64(numCPU())
	if quota, ok := r.cgroupCPUs(); ok && quota < s.CPUs {
		s.CPUs = quota
	}

	memInfo, err := os.ReadFile(r.path("proc/meminfo"))
	if err != nil {
		return s, fmt.Errorf("reading meminfo: %w", err)
	}
	availKB, ok := meminfoValue(memInfo, "MemAvailable")
	if !ok {
		return s, fmt.Errorf("parsing meminfo: MemAvailable missing")
	}
	s.MemAvailableMB = availKB / 1024
	s.MemKnown = true
	if cgAvail, ok := r.cgroupMemAvailable(); ok && cgAvail/(1024*1024) < s.MemAvailableMB {
		s.MemAvailableMB = cgAvail / (1024 * 1024)
	}

	return s, nil
}

func (r *ProcHostReader) cgroupCPUs() (float64, bool) {
	b, err := os.ReadFile(r.path("sys/fs/cgroup/cpu.max"))
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(b))
	if len(f) != 2 || f[0] == "max" {
		return 0, false
	}
	quota, err1 := strconv.ParseFloat(f[0], 64)
	period, err2 := strconv.ParseFloat(f[1], 64)
	if err1 != nil || err2 != nil || period <= 0 || quota <= 0 {
		return 0, false
	}
	return quota / period, true
}

// cgroupMemAvailable returns memory.max minus the working set (memory.current
// without inactive page cache), in bytes.
func (r *ProcHostReader) cgroupMemAvailable() (int64, bool) {
	maxB, err := os.ReadFile(r.path("sys/fs/cgroup/memory.max"))
	if err != nil {
		return 0, false
	}
	maxStr := strings.TrimSpace(string(maxB))
	if maxStr == "max" {
		return 0, false
	}
	limit, err := strconv.ParseInt(maxStr, 10, 64)
	if err != nil {
		return 0, false
	}
	curB, err := os.ReadFile(r.path("sys/fs/cgroup/memory.current"))
	if err != nil {
		return 0, false
	}
	current, err := strconv.ParseInt(strings.TrimSpace(string(curB)), 10, 64)
	if err != nil {
		return 0, false
	}
	if stat, err := os.ReadFile(r.path("sys/fs/cgroup/memory.stat")); err == nil {
		if inactive, ok := keyValue(stat, "inactive_file"); ok && inactive < current {
			current -= inactive
		}
	}
	avail := limit - current
	if avail < 0 {
		avail = 0
	}
	return avail, true
}

func meminfoValue(b []byte, key string) (int64, bool) {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok || name != key {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			return 0, false
		}
		v, err := strconv.ParseInt(f[0], 10, 64)
		return v, err == nil
	}
	return 0, false
}

func keyValue(b []byte, key string) (int64, bool) {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && f[0] == key {
			v, err := strconv.ParseInt(f[1], 10, 64)
			return v, err == nil
		}
	}
	return 0, false
}
