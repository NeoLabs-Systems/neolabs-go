package telemetry

import (
	"bufio"
	"context"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	gib = 1024 * 1024 * 1024
	mib = 1024 * 1024
)

// Band is the range v falls in, given ascending edges: below the first edge it
// is "<e0" (or "0" when the first edge is 1 and v is below it), between two
// edges "a-b", and from the last edge on "last+". Reports carry bands instead
// of exact numbers.
func Band(v float64, edges ...float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) || len(edges) == 0 {
		return "unknown"
	}
	if v < edges[0] {
		if edges[0] == 1 && v >= 0 {
			return "0"
		}
		return "<" + num(edges[0])
	}
	for i := 0; i < len(edges)-1; i++ {
		if v < edges[i+1] {
			return num(edges[i]) + "-" + num(edges[i+1])
		}
	}
	return num(edges[len(edges)-1]) + "+"
}

// CountBand is the standard band for counts of things (users, files, keys).
func CountBand(n int) string {
	return Band(float64(n), 1, 2, 5, 10, 25, 50, 100, 250, 1000, 10000)
}

// SizeBand is the standard band for sizes in GiB.
func SizeBand(bytes int64) string {
	return Band(float64(bytes)/gib, 1, 10, 50, 100, 500, 1000, 5000)
}

// DurationBand is the standard band for request and job durations.
func DurationBand(d time.Duration) string {
	switch s := d.Seconds(); {
	case s < 1:
		return "<1s"
	case s < 3:
		return "1-3s"
	case s < 10:
		return "3-10s"
	case s < 30:
		return "10-30s"
	case s < 120:
		return "30-120s"
	default:
		return "120s+"
	}
}

// Pow2Band is the power-of-two range a capacity falls in, e.g. "8-16".
func Pow2Band(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return "unknown"
	}
	upper := math.Pow(2, math.Ceil(math.Log2(v)))
	if upper < 1 {
		upper = 1
	}
	return num(upper/2) + "-" + num(upper)
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// hostSnapshot is the built-in host event: platform and coarse machine bands,
// never a hostname, an address or an exact size.
func (c *Client) hostSnapshot(context.Context) (Props, bool) {
	p := Props{
		"os":          platformName(runtime.GOOS),
		"arch":        archName(runtime.GOARCH),
		"cpu_cores":   Pow2Band(float64(runtime.NumCPU())),
		"ram_gib":     "unknown",
		"memory_used": "unknown",
		"process_mib": Pow2Band(float64(processMemory()) / mib),
	}
	if total := totalMemory(); total > 0 {
		p["ram_gib"] = Pow2Band(float64(total) / gib)
		if free, ok := freeMemory(); ok {
			p["memory_used"] = Band((1-float64(free)/float64(total))*100, 25, 50, 75, 90)
		}
	}
	return p, true
}

func platformName(goos string) string {
	switch goos {
	case "windows":
		return "win32"
	case "darwin", "linux", "freebsd", "openbsd":
		return goos
	}
	return "unknown"
}

func archName(goarch string) string {
	switch goarch {
	case "amd64":
		return "x64"
	case "386":
		return "ia32"
	case "arm64", "arm":
		return goarch
	}
	return "unknown"
}

func processMemory() uint64 {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.Sys
}

func totalMemory() uint64 {
	if runtime.GOOS == "darwin" {
		raw, err := exec.Command("sysctl", "-n", "hw.memsize").Output()
		if err != nil {
			return 0
		}
		v, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
		if err != nil {
			return 0
		}
		return v
	}
	total, _, ok := procMemInfo()
	if !ok {
		return 0
	}
	return total
}

func freeMemory() (uint64, bool) {
	if runtime.GOOS != "linux" {
		return 0, false
	}
	_, avail, ok := procMemInfo()
	return avail, ok
}

// procMemInfo reads MemTotal and MemAvailable from /proc/meminfo.
func procMemInfo() (total, avail uint64, ok bool) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	var haveTotal, haveAvail bool
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total, haveTotal = kb*1024, true
		case "MemAvailable:":
			avail, haveAvail = kb*1024, true
		}
	}
	return total, avail, haveTotal && haveAvail
}
