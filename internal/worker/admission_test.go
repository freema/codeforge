package worker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAdmit(t *testing.T) {
	on := AdmissionOptions{Enabled: true, MaxLoadPerCPU: 1.5, MinMemAvailableMB: 1024}

	tests := []struct {
		name       string
		stats      HostStats
		opts       AdmissionOptions
		want       bool
		wantReason string
	}{
		{"disabled admits under pressure", HostStats{Load1: 50, CPUs: 2, MemAvailableMB: 10, MemKnown: true}, AdmissionOptions{MaxLoadPerCPU: 1, MinMemAvailableMB: 1024}, true, ""},
		{"calm host is admitted", HostStats{Load1: 1, CPUs: 2, MemAvailableMB: 4096, MemKnown: true}, on, true, ""},
		{"load per cpu over threshold", HostStats{Load1: 3.2, CPUs: 2, MemAvailableMB: 4096, MemKnown: true}, on, false, "load"},
		{"load exactly at threshold is admitted", HostStats{Load1: 3, CPUs: 2, MemAvailableMB: 4096, MemKnown: true}, on, true, ""},
		{"memory below minimum", HostStats{Load1: 0.5, CPUs: 2, MemAvailableMB: 512, MemKnown: true}, on, false, "memory"},
		{"unknown memory is not checked", HostStats{Load1: 0.5, CPUs: 2}, on, true, ""},
		{"zero thresholds are not checked", HostStats{Load1: 50, CPUs: 2, MemAvailableMB: 1, MemKnown: true}, AdmissionOptions{Enabled: true}, true, ""},
		{"unknown cpu count skips load check", HostStats{Load1: 50, MemAvailableMB: 4096, MemKnown: true}, on, true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := admit(tt.stats, tt.opts)
			if got != tt.want || reason != tt.wantReason {
				t.Errorf("admit() = %v, %q; want %v, %q", got, reason, tt.want, tt.wantReason)
			}
		})
	}
}

const meminfoFixture = `MemTotal:        8000000 kB
MemFree:          500000 kB
MemAvailable:    4194304 kB
Buffers:          100000 kB
`

func writeFixture(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProcHostReader(t *testing.T) {
	base := map[string]string{
		"proc/loadavg": "3.50 2.00 1.00 2/300 12345\n",
		"proc/meminfo": meminfoFixture,
	}
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}

	tests := []struct {
		name    string
		files   map[string]string
		want    HostStats
		wantErr bool
	}{
		{"bare host", base, HostStats{Load1: 3.5, CPUs: 4, MemAvailableMB: 4096, MemKnown: true}, false},
		{"cgroup without limits", with(map[string]string{
			"sys/fs/cgroup/cpu.max":    "max 100000\n",
			"sys/fs/cgroup/memory.max": "max\n",
		}), HostStats{Load1: 3.5, CPUs: 4, MemAvailableMB: 4096, MemKnown: true}, false},
		{"cgroup cpu quota narrows cpus", with(map[string]string{
			"sys/fs/cgroup/cpu.max": "200000 100000\n",
		}), HostStats{Load1: 3.5, CPUs: 2, MemAvailableMB: 4096, MemKnown: true}, false},
		{"cgroup memory limit narrows available memory", with(map[string]string{
			"sys/fs/cgroup/memory.max":     "2147483648\n",
			"sys/fs/cgroup/memory.current": "1610612736\n",
		}), HostStats{Load1: 3.5, CPUs: 4, MemAvailableMB: 512, MemKnown: true}, false},
		{"inactive page cache is not counted as used", with(map[string]string{
			"sys/fs/cgroup/memory.max":     "2147483648\n",
			"sys/fs/cgroup/memory.current": "1610612736\n",
			"sys/fs/cgroup/memory.stat":    "anon 1000\ninactive_file 536870912\n",
		}), HostStats{Load1: 3.5, CPUs: 4, MemAvailableMB: 1024, MemKnown: true}, false},
		{"missing loadavg is an error", map[string]string{"proc/meminfo": meminfoFixture}, HostStats{}, true},
		{"missing meminfo is an error", map[string]string{"proc/loadavg": "1 1 1 1/1 1\n"}, HostStats{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, tt.files)
			r := &ProcHostReader{Root: root, NumCPU: func() int { return 4 }}
			got, err := r.Read()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Read() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got != tt.want {
				t.Errorf("Read() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
