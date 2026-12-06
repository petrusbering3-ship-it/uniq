package stats

import "testing"

const sample = `#mem
MemTotal:       16303580 kB
MemFree:         1203580 kB
MemAvailable:   12582912 kB
SwapTotal:       3145724 kB
SwapFree:        2097148 kB
#load
1.52 0.80 0.40 2/400 12345
#cpus
12
#temp
41000
67500
#gpu
NVIDIA GeForce RTX 2060, 4800, 6144, 87, 71
`

func TestParse(t *testing.T) {
	n := Parse(sample)
	if n.MemTotalMB != 15921 || n.MemAvailMB != 12288 || n.SwapUsedMB != 1024 {
		t.Fatalf("mem: %+v", n)
	}
	if n.Load1 != 1.52 || n.CPUs != 12 || n.TempC != 67 {
		t.Fatalf("load/temp: %+v", n)
	}
	if len(n.GPUs) != 1 || n.GPUs[0].MemTotalMB != 6144 || n.GPUs[0].MemUsedMB != 4800 || n.GPUs[0].TempC != 71 || n.GPUs[0].UtilPct != 87 {
		t.Fatalf("gpu: %+v", n.GPUs)
	}
	if n.MemUsedPct() != 23 {
		t.Fatalf("pct %d", n.MemUsedPct())
	}
	// a node without nvidia-smi or thermal zones
	n = Parse("#mem\nMemTotal: 8000000 kB\nMemAvailable: 4000000 kB\n#load\n0.1 0 0 1/1 1\n#cpus\n4\n#temp\n#gpu\n")
	if n.GPUs != nil || n.TempC != 0 || n.MemAvailMB != 3906 {
		t.Fatalf("plain node: %+v", n)
	}
}
