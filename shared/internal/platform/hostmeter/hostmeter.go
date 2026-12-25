// Package hostmeter measures one machine: processor, memory, network and disks. The operations panel of the server and the program on
// a person's computer both use it.
package hostmeter

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Machine is one reading of the machine; nil means that the file or the counter is not supported on this platform.
type Machine struct {
	CPUCount        int
	CPUPercent      *float64
	Load1           *float64
	Load5           *float64
	Load15          *float64
	MemoryTotal     *float64
	MemoryAvailable *float64
	SwapTotal       *float64
	SwapUsed        *float64
	NetRxBytesPerS  *float64
	NetTxBytesPerS  *float64
	UptimeSeconds   *float64
	ObservedAt      *time.Time
}

// Mount is one real filesystem, never a bind mount summed twice.
type Mount struct {
	Path           string
	Filesystem     string
	TotalBytes     *float64
	AvailableBytes *float64
	InodesTotal    *float64
	InodesFree     *float64
}

// cpuSample is one reading of the aggregate CPU counters of /proc/stat.
type cpuSample struct {
	busy, total float64
	at          time.Time
}

// netSample is one reading of the summed non-loopback byte counters.
type netSample struct {
	rx, tx float64
	at     time.Time
}

// Meter measures one machine. It keeps the previous counters, so a share of time and a rate appear from the second reading on. It is not safe
// for concurrent use.
type Meter struct {
	cpu *cpuSample
	net *netSample
}

// Disk measures the filesystem that holds path.
func Disk(path string) Mount { return statMount(path, "") }

// Read takes one sample from /proc: busy CPU share from counter deltas, memory, load, uptime and network byte rates. Files absent on this
// platform leave nil, never zero.
func (m *Meter) Read(now time.Time) Machine {
	host := Machine{CPUCount: runtime.NumCPU(), ObservedAt: &now}
	if fields := procFields("/proc/loadavg"); len(fields) >= 3 {
		host.Load1, host.Load5, host.Load15 = parseFloat(fields[0]), parseFloat(fields[1]), parseFloat(fields[2])
	}
	if fields := procFields("/proc/uptime"); len(fields) >= 1 {
		host.UptimeSeconds = parseFloat(fields[0])
	}
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		mem := map[string]float64{}
		for line := range strings.SplitSeq(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if n, err := strconv.ParseFloat(fields[1], 64); err == nil {
					mem[strings.TrimSuffix(fields[0], ":")] = n * 1024
				}
			}
		}
		host.MemoryTotal, host.MemoryAvailable = lookup(mem, "MemTotal"), lookup(mem, "MemAvailable")
		host.SwapTotal = lookup(mem, "SwapTotal")
		if total, free := lookup(mem, "SwapTotal"), lookup(mem, "SwapFree"); total != nil && free != nil {
			used := *total - *free
			host.SwapUsed = &used
		}
	}
	if sample, ok := readCPU(now); ok {
		if prev := m.cpu; prev != nil && sample.total > prev.total {
			percent := (sample.busy - prev.busy) / (sample.total - prev.total) * 100
			host.CPUPercent = &percent
		}
		m.cpu = &sample
	}
	if sample, ok := readNet(now); ok {
		if prev := m.net; prev != nil && sample.at.After(prev.at) {
			seconds := sample.at.Sub(prev.at).Seconds()
			if seconds > 0 && sample.rx >= prev.rx && sample.tx >= prev.tx {
				rx, tx := (sample.rx-prev.rx)/seconds, (sample.tx-prev.tx)/seconds
				host.NetRxBytesPerS, host.NetTxBytesPerS = &rx, &tx
			}
		}
		m.net = &sample
	}
	return host
}

func lookup(m map[string]float64, key string) *float64 {
	if v, ok := m[key]; ok {
		return &v
	}
	return nil
}

func parseFloat(s string) *float64 {
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		return &n
	}
	return nil
}

func procFields(path string) []string {
	data, err := os.ReadFile(path) //nolint:gosec // fixed /proc paths of this file only
	if err != nil {
		return nil
	}
	return strings.Fields(string(data))
}

func readCPU(at time.Time) (cpuSample, bool) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuSample{}, false
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 8 || fields[0] != "cpu" {
			continue
		}
		var values []float64
		for _, f := range fields[1:] {
			n, err := strconv.ParseFloat(f, 64)
			if err != nil {
				return cpuSample{}, false
			}
			values = append(values, n)
		}
		var total float64
		for _, v := range values {
			total += v
		}
		idle := values[3] + values[4]
		return cpuSample{busy: total - idle, total: total, at: at}, true
	}
	return cpuSample{}, false
}

func readNet(at time.Time) (netSample, bool) {
	data, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return netSample{}, false
	}
	sample := netSample{at: at}
	found := false
	for line := range strings.SplitSeq(string(data), "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(name) == "lo" {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 9 {
			continue
		}
		rx, err1 := strconv.ParseFloat(fields[0], 64)
		tx, err2 := strconv.ParseFloat(fields[8], 64)
		if err1 != nil || err2 != nil {
			continue
		}
		sample.rx += rx
		sample.tx += tx
		found = true
	}
	return sample, found
}

// realFilesystems are the mount types shown as storage; bind mounts of the
// same device are listed once.
//
//nolint:gochecknoglobals // fixed allow-list
var realFilesystems = map[string]bool{"ext4": true, "ext3": true, "ext2": true, "xfs": true, "btrfs": true, "zfs": true, "f2fs": true, "vfat": true, "ntfs": true, "exfat": true, "apfs": true}

// Mounts measures every real filesystem of the machine once.
func Mounts() []Mount {
	data, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return []Mount{statMount("/", "")}
	}
	seen := map[string]bool{}
	var mounts []Mount
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || !realFilesystems[fields[2]] || seen[fields[0]] {
			continue
		}
		seen[fields[0]] = true
		mounts = append(mounts, statMount(fields[1], fields[2]))
	}
	if len(mounts) == 0 {
		mounts = append(mounts, statMount("/", ""))
	}
	return mounts
}

func statMount(path, fs string) Mount {
	m := Mount{Path: path, Filesystem: fs}
	var stat syscall.Statfs_t
	done := make(chan error, 1)
	go func() { done <- syscall.Statfs(path, &stat) }()
	select {
	case err := <-done:
		if err != nil {
			return m
		}
	case <-time.After(statfsTimeout):
		// A hung mount leaves its figures unmeasured; the goroutine ends when the kernel answers.
		return m
	}
	total, available := float64(stat.Blocks)*float64(stat.Bsize), float64(stat.Bavail)*float64(stat.Bsize)
	inodes, free := float64(stat.Files), float64(stat.Ffree)
	m.TotalBytes, m.AvailableBytes, m.InodesTotal, m.InodesFree = &total, &available, &inodes, &free
	return m
}

// statfsTimeout bounds one filesystem measurement.
const statfsTimeout = 2 * time.Second
