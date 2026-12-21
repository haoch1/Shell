package remote

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"
)

// ServerStats holds lightweight remote host metrics sampled over an SSH exec channel.
type ServerStats struct {
	Hostname    string  `json:"hostname"`
	OS          string  `json:"os"`
	Kernel      string  `json:"kernel"`
	UptimeSec   int64   `json:"uptimeSec"`
	Load1       string  `json:"load1"`
	Load5       string  `json:"load5"`
	Load15      string  `json:"load15"`
	Processes   int     `json:"processes,omitempty"`
	CPUCores    int     `json:"cpuCores"`
	CPUPercent  float64 `json:"cpuPercent"`
	MemTotalMB  int64   `json:"memTotalMB"`
	MemUsedMB   int64   `json:"memUsedMB"`
	SwapTotalMB int64   `json:"swapTotalMB,omitempty"`
	SwapUsedMB  int64   `json:"swapUsedMB,omitempty"`
	DiskTotalGB float64 `json:"diskTotalGB"`
	DiskUsedGB  float64 `json:"diskUsedGB"`
	DiskPercent int     `json:"diskPercent"`
	NetRxBytes  int64   `json:"netRxBytes"`
	NetTxBytes  int64   `json:"netTxBytes"`
	LatencyMs   int64   `json:"latencyMs"`
	CollectedAt int64   `json:"collectedAt"`
}

const telemetryDynamicBody = `
if [ -r /proc/uptime ] || [ -r /proc/meminfo ] || [ -r /proc/stat ]; then
  if [ -r /proc/uptime ]; then read u _ < /proc/uptime; echo "U:${u%%.*}"; fi
  if [ -r /proc/loadavg ]; then read l1 l2 l3 pr _ < /proc/loadavg; echo "L:$l1 $l2 $l3 $pr"; fi
  if [ -r /proc/stat ]; then read _ a b c d e f g _ < /proc/stat; echo "P:$a $b $c $d $e $f $g"; fi
  f=""
  [ -r /proc/meminfo ] && f="$f /proc/meminfo"
  [ -r /proc/net/dev ] && f="$f /proc/net/dev"
  [ -n "$f" ] && awk "FILENAME==\"/proc/meminfo\"{if(\$1==\"MemTotal:\")t=\$2;else if(\$1==\"MemAvailable:\")a=\$2;else if(\$1==\"MemFree:\")f=\$2;else if(\$1==\"Buffers:\")b=\$2;else if(\$1==\"Cached:\")c=\$2;else if(\$1==\"SwapTotal:\")st=\$2;else if(\$1==\"SwapFree:\")sf=\$2} FILENAME==\"/proc/net/dev\"&&FNR>2{hasn=1;sub(/:/,\" \");if(\$1!=\"lo\"){rx+=\$2;tx+=\$10}} END{if(t>0){if(a==0)a=f+b+c;print \"M:\"int(t/1024),int((t-a)/1024);if(st>0)print \"S:\"int(st/1024),int((st-sf)/1024)} if(hasn)printf \"N:%.0f %.0f\n\",rx,tx}" $f 2>/dev/null
else
  bt=$(sysctl -n kern.boottime 2>/dev/null | awk "{for(i=1;i<=NF;i++)if(\$i==\"sec\"&&\$(i+1)==\"=\"){gsub(/,/,\"\",\$(i+2));print \$(i+2);exit}}")
  [ -n "$bt" ] && echo "U:$(($(date +%s)-bt))"
  sysctl -n vm.loadavg 2>/dev/null | awk "{gsub(/[{}]/,\"\");if(NF>=3)print \"L:\"\$1,\$2,\$3}"
  cp=$(sysctl -n kern.cp_time 2>/dev/null)
  if [ -n "$cp" ]; then
    set -- $cp
    [ $# -ge 5 ] && echo "P:$1 $2 $3 $5 0 $4 0"
  elif command -v top >/dev/null 2>&1; then
    top -l 1 -n 0 -s 0 2>/dev/null | awk "/CPU usage:/{gsub(/%/,\"\");print \"A:\"\$3+\$5;exit}"
  fi
  if command -v vm_stat >/dev/null 2>&1; then
    tot=$(sysctl -n hw.memsize 2>/dev/null)
    vm_stat 2>/dev/null | awk -v t="$tot" "/page size of/{ps=\$8} /^Pages active:/{ac=\$3} /^Pages wired down:/{wi=\$4} /^Pages occupied by compressor:/{co=\$5} END{if(ps==0)ps=4096;gsub(/\./,\"\",ac);gsub(/\./,\"\",wi);gsub(/\./,\"\",co);if(t>0)print \"M:\"int(t/1048576),int(((ac+wi+co)*ps)/1048576)}"
  else
    tot=$(sysctl -n hw.physmem 2>/dev/null)
    ps=$(sysctl -n hw.pagesize 2>/dev/null)
    fr=$(sysctl -n vm.stats.vm.v_free_count 2>/dev/null)
    inact=$(sysctl -n vm.stats.vm.v_inactive_count 2>/dev/null)
    if [ -n "$tot" ] && [ -n "$ps" ]; then
      awk -v t="$tot" -v p="$ps" -v f="${fr:-0}" -v ia="${inact:-0}" "BEGIN{avail=(f+ia)*p;used=t-avail;if(used<0)used=0;print \"M:\"int(t/1048576),int(used/1048576)}"
    fi
  fi
  netstat -ibn 2>/dev/null | awk "NR>1&&\$1!~/^lo/&&\$3~/^<Link#/{if(NF>=11&&\$11~/^[0-9]+$/){rx+=\$8;tx+=\$11}else if(NF>=10){rx+=\$7;tx+=\$10}} END{if(rx>0||tx>0)printf \"N:%.0f %.0f\n\",rx,tx}"
fi
df -Pk / 2>/dev/null | { read _; read _ d1 d2 _ d4 _; [ -n "$d1" ] && echo "D:$d1 $d2 $d4"; }
`

const telemetryFullBody = `
echo "H:$(hostname 2>/dev/null || uname -n)"
echo "K:$(uname -sr 2>/dev/null)"
if [ -r /etc/os-release ]; then
  echo "O:$(. /etc/os-release 2>/dev/null; echo "${PRETTY_NAME:-$NAME}")"
elif command -v sw_vers >/dev/null 2>&1; then
  echo "O:$(sw_vers -productName 2>/dev/null) $(sw_vers -productVersion 2>/dev/null)"
else
  echo "O:$(uname -sr 2>/dev/null || uname -s 2>/dev/null)"
fi
echo "C:$(nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || grep -c ^processor /proc/cpuinfo 2>/dev/null || echo 1)"` + telemetryDynamicBody

const (
	telemetryFullScript = `sh -c '` + telemetryFullBody + `'`
	telemetryFastScript = `sh -c '` + telemetryDynamicBody + `'`
)

func (s *Session) execTelemetry(parentCtx, runCtx context.Context, body, oneShotScript string, maxBytes int64) (string, error) {
	setupCtx := s.sessionCtx
	if setupCtx == nil {
		setupCtx = parentCtx
	}
	res, err := s.execWithWorker(setupCtx, runCtx, body, oneShotScript, maxBytes, context.Canceled)
	if err == nil && res.ExitCode != 0 {
		return res.Stdout, &ExitStatusError{Code: res.ExitCode, Stderr: res.Stderr}
	}
	return res.Stdout, err
}

// FetchStats samples live Linux/POSIX telemetry with zero remote sleep and static metadata caching.
func (s *Session) FetchStats(ctx context.Context) (ServerStats, error) {
	s.statsMu.Lock()
	hasStatic := s.staticHost != "" || s.staticOS != ""
	s.statsMu.Unlock()

	body, script := telemetryFullBody, telemetryFullScript
	if hasStatic {
		body, script = telemetryDynamicBody, telemetryFastScript
	}
	execCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	t0 := time.Now()
	out, err := s.execTelemetry(ctx, execCtx, body, script, 16<<10)
	rtt := max(int64(1), time.Since(t0).Milliseconds())
	if err != nil && strings.TrimSpace(out) == "" {
		return ServerStats{}, err
	}

	stats, snap, hasSnap := parseTelemetryWithCPU(out)
	s.statsMu.Lock()
	syncStr := func(dst, cache *string) {
		if *dst != "" {
			*cache = *dst
		} else {
			*dst = *cache
		}
	}
	syncStr(&stats.Hostname, &s.staticHost)
	syncStr(&stats.OS, &s.staticOS)
	syncStr(&stats.Kernel, &s.staticKernel)
	if stats.CPUCores > 0 {
		s.staticCores = stats.CPUCores
	} else {
		stats.CPUCores = s.staticCores
	}
	if hasSnap {
		if s.hasPrevCPU {
			stats.CPUPercent = calcCPUPercent(s.prevCPU, snap)
		}
		s.prevCPU, s.hasPrevCPU = snap, true
	}
	s.statsMu.Unlock()

	if s.LatencyMs() == 0 {
		s.latencyMs.CompareAndSwap(0, rtt)
	}
	stats.LatencyMs = s.LatencyMs()
	stats.CollectedAt = time.Now().Unix()
	return stats, nil
}

func clampPercent(pct float64) float64 {
	return math.Round(min(100, max(0, pct))*10) / 10
}

func calcCPUPercent(a, b [7]float64) float64 {
	var tot1, tot2 float64
	for i := range 7 {
		tot1 += a[i]
		tot2 += b[i]
	}
	dt := tot2 - tot1
	if dt <= 0 {
		return 0
	}
	return clampPercent((1 - ((b[3] + b[4]) - (a[3] + a[4]))/dt) * 100)
}

func parseTelemetryWithCPU(raw string) (ServerStats, [7]float64, bool) {
	var st ServerStats
	var snap [7]float64
	var hasSnap bool
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 2 || line[1] != ':' {
			continue
		}
		tag, val := line[0], strings.TrimSpace(line[2:])
		parts := strings.Fields(val)
		switch tag {
		case 'H':
			st.Hostname = val
		case 'K':
			st.Kernel = val
		case 'O':
			st.OS = val
		case 'U':
			st.UptimeSec, _ = strconv.ParseInt(val, 10, 64)
		case 'C':
			st.CPUCores, _ = strconv.Atoi(val)
		case 'L':
			if len(parts) >= 3 {
				st.Load1, st.Load5, st.Load15 = parts[0], parts[1], parts[2]
			}
			if len(parts) >= 4 {
				procStr := parts[3]
				if idx := strings.LastIndexByte(procStr, '/'); idx >= 0 {
					procStr = procStr[idx+1:]
				}
				if p, err := strconv.Atoi(procStr); err == nil && p > 0 {
					st.Processes = p
				}
			}
		case 'P':
			if len(parts) >= 14 {
				var a, b [7]float64
				for i := range 7 {
					a[i], _ = strconv.ParseFloat(parts[i], 64)
					b[i], _ = strconv.ParseFloat(parts[i+7], 64)
				}
				st.CPUPercent, snap, hasSnap = calcCPUPercent(a, b), b, true
			} else if len(parts) >= 7 {
				for i := range 7 {
					snap[i], _ = strconv.ParseFloat(parts[i], 64)
				}
				hasSnap = true
			}
		case 'A':
			if !hasSnap {
				if pct, err := strconv.ParseFloat(strings.TrimSuffix(val, "%"), 64); err == nil {
					st.CPUPercent = clampPercent(pct)
				}
			}
		case 'M':
			if len(parts) >= 2 {
				st.MemTotalMB, _ = strconv.ParseInt(parts[0], 10, 64)
				v, _ := strconv.ParseInt(parts[1], 10, 64)
				st.MemUsedMB = max(int64(0), v)
			}
		case 'S':
			if len(parts) >= 2 {
				t, _ := strconv.ParseInt(parts[0], 10, 64)
				u, _ := strconv.ParseInt(parts[1], 10, 64)
				st.SwapTotalMB, st.SwapUsedMB = max(int64(0), t), max(int64(0), u)
			}
		case 'D':
			if len(parts) >= 3 {
				totKB, _ := strconv.ParseFloat(parts[0], 64)
				usedKB, _ := strconv.ParseFloat(parts[1], 64)
				st.DiskTotalGB = math.Round((totKB/(1024*1024))*10) / 10
				st.DiskUsedGB = math.Round((usedKB/(1024*1024))*10) / 10
				st.DiskPercent, _ = strconv.Atoi(strings.TrimSuffix(parts[2], "%"))
			}
		case 'N':
			if len(parts) >= 2 {
				st.NetRxBytes, _ = strconv.ParseInt(parts[0], 10, 64)
				st.NetTxBytes, _ = strconv.ParseInt(parts[1], 10, 64)
			}
		}
	}
	return st, snap, hasSnap
}
