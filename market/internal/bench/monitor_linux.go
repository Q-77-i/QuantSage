//go:build linux

package bench

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type linuxMonitor struct {
	havePrev bool
	prevCPU  uint64
	prevIdle uint64
	prevRx   uint64
	prevTx   uint64
	prevProc map[string]uint64
	numCPU   int
}

func newPlatformMonitor() platformMonitor {
	return &linuxMonitor{prevProc: map[string]uint64{}, numCPU: runtime.NumCPU()}
}

func readProcCPU() (total, idle uint64, ok bool) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)[1:]
		vals := make([]uint64, 0, 8)
		for i := 0; i < len(fields) && i < 8; i++ {
			v, err := strconv.ParseUint(fields[i], 10, 64)
			if err != nil {
				return 0, 0, false
			}
			vals = append(vals, v)
		}
		if len(vals) < 5 {
			return 0, 0, false
		}
		for _, v := range vals {
			total += v
		}
		idle = vals[3] + vals[4]
		return total, idle, true
	}
	return 0, 0, false
}

func readMemInfo() (total, avail uint64) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	var free, buffers, cached uint64
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total = v * 1024
		case "MemAvailable:":
			avail = v * 1024
		case "MemFree:":
			free = v * 1024
		case "Buffers:":
			buffers = v * 1024
		case "Cached:":
			cached = v * 1024
		}
	}
	if avail == 0 {
		avail = free + buffers + cached
	}
	return total, avail
}

func readLoad1() float64 {
	raw, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(fields[0], 64)
	return v
}

func readNetDev() (rx, tx uint64) {
	raw, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		idx := strings.Index(line, ":")
		if idx < 0 {
			continue
		}
		name := strings.TrimSpace(line[:idx])
		if name == "lo" || name == "" {
			continue
		}
		fields := strings.Fields(line[idx+1:])
		if len(fields) < 16 {
			continue
		}
		r, _ := strconv.ParseUint(fields[0], 10, 64)
		t, _ := strconv.ParseUint(fields[8], 10, 64)
		rx += r
		tx += t
	}
	return rx, tx
}

func readDisk() (used, total uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil {
		return 0, 0
	}
	bsize := uint64(st.Bsize)
	total = st.Blocks * bsize
	used = (st.Blocks - st.Bfree) * bsize
	return used, total
}

func readProcTicksAndRSS(pid string) (ticks uint64, rssKB int64, ok bool) {
	statRaw, err := os.ReadFile(filepath.Join("/proc", pid, "stat"))
	if err != nil {
		return 0, 0, false
	}
	s := string(statRaw)
	closeIdx := strings.LastIndex(s, ")")
	if closeIdx < 0 || closeIdx+2 >= len(s) {
		return 0, 0, false
	}
	fields := strings.Fields(s[closeIdx+2:])
	// fields[0] is state (field 3); utime is field 14 (index 11), stime 15 (index 12).
	if len(fields) < 13 {
		return 0, 0, false
	}
	u, err1 := strconv.ParseUint(fields[11], 10, 64)
	st, err2 := strconv.ParseUint(fields[12], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	statusRaw, err := os.ReadFile(filepath.Join("/proc", pid, "status"))
	if err == nil {
		for _, line := range strings.Split(string(statusRaw), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				fs := strings.Fields(line)
				if len(fs) >= 2 {
					v, _ := strconv.ParseInt(fs[1], 10, 64)
					rssKB += v
				}
				break
			}
		}
	}
	return u + st, rssKB, true
}

func (m *linuxMonitor) Sample(roles []string, bin string, dt time.Duration) []metricRow {
	var rows []metricRow
	total, idle, okCPU := readProcCPU()
	var deltaTotal, deltaIdle uint64
	if okCPU && m.havePrev && total >= m.prevCPU && idle >= m.prevIdle {
		deltaTotal = total - m.prevCPU
		deltaIdle = idle - m.prevIdle
	}
	cpuPct := 0.0
	if deltaTotal > 0 {
		cpuPct = float64(deltaTotal-deltaIdle) / float64(deltaTotal) * 100
	}
	// Process scan uses the same /proc/stat window before updating prev.
	roleSet := map[string]bool{}
	for _, r := range roles {
		roleSet[r] = true
	}
	procTicks := map[string]uint64{}
	procRSS := map[string]int64{}
	if entries, err := os.ReadDir("/proc"); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			pid := e.Name()
			if pid == "" || pid[0] < '0' || pid[0] > '9' {
				continue
			}
			cmdRaw, err := os.ReadFile(filepath.Join("/proc", pid, "cmdline"))
			if err != nil || len(cmdRaw) == 0 {
				continue
			}
			parts := strings.Split(strings.TrimRight(string(cmdRaw), "\x00"), "\x00")
			if len(parts) < 2 {
				continue
			}
			if filepath.Base(parts[0]) != bin || !roleSet[parts[1]] {
				continue
			}
			ticks, rss, ok := readProcTicksAndRSS(pid)
			if !ok {
				continue
			}
			procTicks[parts[1]] += ticks
			procRSS[parts[1]] += rss
		}
	}
	for role, ticks := range procTicks {
		pct := 0.0
		if prev, ok := m.prevProc[role]; ok && ticks >= prev && deltaTotal > 0 {
			pct = float64(ticks-prev) / float64(deltaTotal) * float64(m.numCPU) * 100
		}
		rows = append(rows,
			metricRow{"proc", role, "cpu_pct", pct},
			metricRow{"proc", role, "rss_kb", float64(procRSS[role])},
		)
	}
	m.prevProc = procTicks

	if okCPU {
		m.prevCPU = total
		m.prevIdle = idle
	}
	memTotal, memAvail := readMemInfo()
	memUsed := float64(0)
	if memTotal >= memAvail {
		memUsed = float64(memTotal - memAvail)
	}
	rx, tx := readNetDev()
	var rxRate, txRate float64
	if m.havePrev && dt > 0 {
		if rx >= m.prevRx {
			rxRate = float64(rx-m.prevRx) / dt.Seconds()
		}
		if tx >= m.prevTx {
			txRate = float64(tx-m.prevTx) / dt.Seconds()
		}
	}
	m.prevRx, m.prevTx = rx, tx
	m.havePrev = true
	diskUsed, diskTotal := readDisk()
	rows = append(rows,
		metricRow{"host", "", "cpu_pct", cpuPct},
		metricRow{"host", "", "mem_used_bytes", memUsed},
		metricRow{"host", "", "mem_avail_bytes", float64(memAvail)},
		metricRow{"host", "", "mem_total_bytes", float64(memTotal)},
		metricRow{"host", "", "load1", readLoad1()},
		metricRow{"host", "", "disk_used_bytes", float64(diskUsed)},
		metricRow{"host", "", "disk_total_bytes", float64(diskTotal)},
		metricRow{"host", "", "net_rx_bytes_per_sec", rxRate},
		metricRow{"host", "", "net_tx_bytes_per_sec", txRate},
	)
	return rows
}
