//go:build darwin

package bench

import (
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// darwinMonitor is best-effort and only intended for local smoke runs; the
// authoritative S3b/S3c measurements run on Linux where /proc provides
// per-process CPU deltas against system jiffies.
type darwinMonitor struct {
	numCPU int
}

func newPlatformMonitor() platformMonitor {
	return &darwinMonitor{numCPU: runtime.NumCPU()}
}

var psLineRe = regexp.MustCompile(`^\s*(\d+)\s+(\d+)\s+([\d.]+)\s+(.*)$`)

func parseVMStat(avail *uint64) {
	out, err := exec.Command("vm_stat").Output()
	if err != nil {
		return
	}
	pageSize := uint64(4096)
	var pagesFree, pagesInactive, pagesSpeculative uint64
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "page size of") {
			fields := strings.Fields(line)
			for i, f := range fields {
				if f == "page" && i+2 < len(fields) {
					if v, err := strconv.ParseUint(fields[i+2], 10, 64); err == nil {
						pageSize = v
					}
				}
			}
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(val), "."))
		v, err := strconv.ParseUint(val, 10, 64)
		if err != nil {
			continue
		}
		switch key {
		case "Pages free":
			pagesFree = v
		case "Pages inactive":
			pagesInactive = v
		case "Pages speculative":
			pagesSpeculative = v
		}
	}
	*avail = (pagesFree + pagesInactive + pagesSpeculative) * pageSize
}

func readSysctlValue(args ...string) string {
	out, err := exec.Command("sysctl", args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (m *darwinMonitor) Sample(roles []string, bin string, dt time.Duration) []metricRow {
	var rows []metricRow
	roleSet := map[string]bool{}
	for _, r := range roles {
		roleSet[r] = true
	}
	roleCPU := map[string]float64{}
	roleRSS := map[string]float64{}
	// Host CPU approximation: sum of ps %cpu divided by core count (best effort).
	hostCPUSum := 0.0
	if out, err := exec.Command("ps", "-A", "-o", "%cpu=").Output(); err == nil {
		for _, f := range strings.Fields(string(out)) {
			if v, err := strconv.ParseFloat(f, 64); err == nil {
				hostCPUSum += v
			}
		}
	}
	if out, err := exec.Command("ps", "-axo", "pid=,rss=,%cpu=,args=").Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			match := psLineRe.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			rss, _ := strconv.ParseFloat(match[2], 64)
			cpu, _ := strconv.ParseFloat(match[3], 64)
			args := strings.Fields(match[4])
			if len(args) < 2 {
				continue
			}
			if filepath.Base(args[0]) != bin || !roleSet[args[1]] {
				continue
			}
			roleCPU[args[1]] += cpu
			roleRSS[args[1]] += rss
		}
	}
	for role, cpu := range roleCPU {
		rows = append(rows,
			metricRow{"proc", role, "cpu_pct", cpu},
			metricRow{"proc", role, "rss_kb", roleRSS[role]},
		)
	}
	hostCPU := 0.0
	if m.numCPU > 0 {
		hostCPU = hostCPUSum / float64(m.numCPU)
		if hostCPU > 100 {
			hostCPU = 100
		}
	}
	memTotal := 0.0
	if raw := readSysctlValue("-n", "hw.memsize"); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil {
			memTotal = v
		}
	}
	var memAvail uint64
	parseVMStat(&memAvail)
	memUsed := 0.0
	if memTotal >= float64(memAvail) {
		memUsed = memTotal - float64(memAvail)
	}
	load1 := 0.0
	if raw := readSysctlValue("-n", "vm.loadavg"); raw != "" {
		clean := strings.NewReplacer("{", " ", "}", " ").Replace(raw)
		if fields := strings.Fields(clean); len(fields) > 0 {
			load1, _ = strconv.ParseFloat(fields[0], 64)
		}
	}
	var diskUsed, diskTotal float64
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err == nil {
		diskTotal = float64(st.Blocks) * float64(st.Bsize)
		diskUsed = float64(st.Blocks-st.Bfree) * float64(st.Bsize)
	}
	rows = append(rows,
		metricRow{"host", "", "cpu_pct", hostCPU},
		metricRow{"host", "", "mem_used_bytes", memUsed},
		metricRow{"host", "", "mem_avail_bytes", float64(memAvail)},
		metricRow{"host", "", "mem_total_bytes", memTotal},
		metricRow{"host", "", "load1", load1},
		metricRow{"host", "", "disk_used_bytes", diskUsed},
		metricRow{"host", "", "disk_total_bytes", diskTotal},
		metricRow{"host", "", "net_rx_bytes_per_sec", 0},
		metricRow{"host", "", "net_tx_bytes_per_sec", 0},
	)
	return rows
}
