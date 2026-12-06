// Package stats reads what a node is using right now (RAM, GPU memory, load,
// temperature) with one shell command over ssh, and parses the answer.
package stats

import (
	"bufio"
	"strconv"
	"strings"
	"time"
)

// Command prints every section after a "#name" marker. Missing tools (no
// nvidia-smi on a node without a GPU) just leave their section empty.
const Command = `echo '#mem'; cat /proc/meminfo; ` +
	`echo '#load'; cat /proc/loadavg; ` +
	`echo '#cpus'; nproc 2>/dev/null; ` +
	`echo '#temp'; cat /sys/class/thermal/thermal_zone*/temp 2>/dev/null; ` +
	`echo '#gpu'; nvidia-smi --query-gpu=name,memory.used,memory.total,utilization.gpu,temperature.gpu --format=csv,noheader,nounits 2>/dev/null; ` +
	`true`

type GPU struct {
	Name       string `json:"name"`
	MemUsedMB  int    `json:"memUsedMB"`
	MemTotalMB int    `json:"memTotalMB"`
	UtilPct    int    `json:"utilPct"`
	TempC      int    `json:"tempC"`
}

type Node struct {
	MemTotalMB int       `json:"memTotalMB"`
	MemAvailMB int       `json:"memAvailMB"`
	SwapUsedMB int       `json:"swapUsedMB"`
	Load1      float64   `json:"load1"`
	CPUs       int       `json:"cpus"`
	TempC      int       `json:"tempC"` // hottest thermal zone, 0 = unknown
	GPUs       []GPU     `json:"gpus,omitempty"`
	At         time.Time `json:"at"`
}

// MemUsedPct is the share of RAM in use (0-100).
func (n Node) MemUsedPct() int {
	if n.MemTotalMB == 0 {
		return 0
	}
	return 100 - n.MemAvailMB*100/n.MemTotalMB
}

// Parse reads the output of Command.
func Parse(out string) Node {
	var n Node
	section := ""
	mem := map[string]int{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "#") {
			section = line[1:]
			continue
		}
		if line == "" {
			continue
		}
		switch section {
		case "mem":
			// MemAvailable:   1234567 kB
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			f := strings.Fields(v)
			if len(f) > 0 {
				kb, _ := strconv.Atoi(f[0])
				mem[k] = kb / 1024
			}
		case "load":
			if f := strings.Fields(line); len(f) > 0 {
				n.Load1, _ = strconv.ParseFloat(f[0], 64)
			}
		case "cpus":
			n.CPUs, _ = strconv.Atoi(line)
		case "temp":
			if m, err := strconv.Atoi(line); err == nil && m/1000 > n.TempC && m/1000 < 150 {
				n.TempC = m / 1000
			}
		case "gpu":
			f := strings.Split(line, ",")
			if len(f) < 5 {
				continue
			}
			num := func(s string) int { v, _ := strconv.Atoi(strings.TrimSpace(s)); return v }
			n.GPUs = append(n.GPUs, GPU{Name: strings.TrimSpace(f[0]), MemUsedMB: num(f[1]), MemTotalMB: num(f[2]), UtilPct: num(f[3]), TempC: num(f[4])})
		}
	}
	n.MemTotalMB = mem["MemTotal"]
	n.MemAvailMB = mem["MemAvailable"]
	if n.MemAvailMB == 0 {
		n.MemAvailMB = mem["MemFree"] + mem["Cached"]
	}
	n.SwapUsedMB = mem["SwapTotal"] - mem["SwapFree"]
	return n
}
