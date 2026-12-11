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

// telemetryDynamicBody collects live CPU/Mem/Swap/Disk/Net/Load/Uptime with a single merged awk
// for /proc/meminfo + /proc/net/dev on Linux, and a clean Darwin/FreeBSD fallback when /proc is absent.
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

// telemetryFullScript runs once on the first sample (zero sleep!).
const telemetryFullScript = `sh -c '` + telemetryFullBody + `'`

// telemetryFastScript runs on subsequent ticks: zero sleep, no hostname/uname/os-release forks.
const telemetryFastScript = `sh -c '` + telemetryDynamicBody + `'`

// execTelemetry runs a telemetry probe preferring the persistent `sh -s` worker (passing raw POSIX
// body directly without spawning an extra `sh -c` child) and ensures a 4s poll timeout never
// cancels shared SSH transport channel setup.
func (s *Session) execTelemetry(parentCtx, runCtx context.Context, body, oneShotScript string, maxBytes int64) (string, error) {
	if s.closed.Load() {
		return "", context.Canceled
	}
	if !s.noPersistentExec.Load() {
		s.waitWarmInFlight(runCtx)
		if err := runCtx.Err(); err != nil {
			return "", err
		}
		if s.closed.Load() {
			return "", context.Canceled
		}
	}
	if !s.noPersistentExec.Load() && s.execWorkerMu.TryLock() {
		defer s.execWorkerMu.Unlock()
		if s.execWorker == nil || s.execWorker.isClosed() {
			setupCtx := s.sessionCtx
			if setupCtx == nil {
				setupCtx = parentCtx
			}
			w, err := startExecWorker(setupCtx, s.client)
			if err != nil {
				if !s.closed.Load() && setupCtx.Err() == nil {
					s.noPersistentExec.Store(true)
				}
				if runCtx.Err() != nil {
					return "", runCtx.Err()
				}
				res, oneErr := s.execOneShotWithSetupCtx(setupCtx, runCtx, oneShotScript, maxBytes)
				return res.Stdout, oneErr
			}
			if s.closed.Load() {
				w.close()
				return "", context.Canceled
			}
			s.execWorker = w
		}
		res, dispatched, err := s.execWorker.run(runCtx, body, maxBytes)
		if err == nil {
			if res.ExitCode != 0 {
				return res.Stdout, &ExitStatusError{Code: res.ExitCode, Stderr: res.Stderr}
			}
			return res.Stdout, nil
		}
		s.execWorker.close()
		s.execWorker = nil
		if !dispatched && runCtx.Err() == nil && !s.closed.Load() {
			setupCtx := s.sessionCtx
			if setupCtx == nil {
				setupCtx = parentCtx
			}
			oneRes, oneErr := s.execOneShotWithSetupCtx(setupCtx, runCtx, oneShotScript, maxBytes)
			return oneRes.Stdout, oneErr
		}
		return res.Stdout, err
	}
	setupCtx := s.sessionCtx
	if setupCtx == nil {
		setupCtx = parentCtx
	}
	res, err := s.execOneShotWithSetupCtx(setupCtx, runCtx, oneShotScript, maxBytes)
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

	body := telemetryFullBody
	script := telemetryFullScript
	if hasStatic {
		body = telemetryDynamicBody
		script = telemetryFastScript
	}

	execCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	t0 := time.Now()
	out, err := s.execTelemetry(ctx, execCtx, body, script, 16<<10)
	rtt := time.Since(t0).Milliseconds()
	if err != nil && strings.TrimSpace(out) == "" {
		return ServerStats{}, err
	}

	stats, snap, hasSnap := parseTelemetryWithCPU(out)

	s.statsMu.Lock()
	if stats.Hostname != "" {
		s.staticHost = stats.Hostname
	} else {
		stats.Hostname = s.staticHost
	}
	if stats.OS != "" {
		s.staticOS = stats.OS
	} else {
		stats.OS = s.staticOS
	}
	if stats.Kernel != "" {
		s.staticKernel = stats.Kernel
	} else {
		stats.Kernel = s.staticKernel
	}
	if stats.CPUCores > 0 {
		s.staticCores = stats.CPUCores
	} else {
		stats.CPUCores = s.staticCores
	}
	if hasSnap {
		if s.hasPrevCPU {
			stats.CPUPercent = calcCPUPercent(s.prevCPU, snap)
		}
		s.prevCPU = snap
		s.hasPrevCPU = true
	}
	s.statsMu.Unlock()

	if rtt < 1 {
		rtt = 1
	}
	if s.LatencyMs() > 0 {
		stats.LatencyMs = s.LatencyMs()
	} else {
		s.latencyMs.CompareAndSwap(0, rtt)
		stats.LatencyMs = s.LatencyMs()
	}
	stats.CollectedAt = time.Now().Unix()
	return stats, nil
}

func calcCPUPercent(a, b [7]float64) float64 {
	idle1 := a[3] + a[4]
	idle2 := b[3] + b[4]
	tot1 := a[0] + a[1] + a[2] + a[3] + a[4] + a[5] + a[6]
	tot2 := b[0] + b[1] + b[2] + b[3] + b[4] + b[5] + b[6]
	dt := tot2 - tot1
	di := idle2 - idle1
	if dt <= 0 {
		return 0
	}
	pct := (1 - di/dt) * 100
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return math.Round(pct*10) / 10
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
			parts := strings.Fields(val)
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
			parts := strings.Fields(val)
			if len(parts) >= 14 {
				var a, b [7]float64
				for i := 0; i < 7; i++ {
					a[i], _ = strconv.ParseFloat(parts[i], 64)
					b[i], _ = strconv.ParseFloat(parts[i+7], 64)
				}
				st.CPUPercent = calcCPUPercent(a, b)
				snap = b
				hasSnap = true
			} else if len(parts) >= 7 {
				for i := 0; i < 7; i++ {
					snap[i], _ = strconv.ParseFloat(parts[i], 64)
				}
				hasSnap = true
			}
		case 'A':
			if !hasSnap {
				if pct, err := strconv.ParseFloat(strings.TrimSuffix(val, "%"), 64); err == nil {
					if pct < 0 {
						pct = 0
					}
					if pct > 100 {
						pct = 100
					}
					st.CPUPercent = math.Round(pct*10) / 10
				}
			}
		case 'M':
			parts := strings.Fields(val)
			if len(parts) >= 2 {
				st.MemTotalMB, _ = strconv.ParseInt(parts[0], 10, 64)
				st.MemUsedMB, _ = strconv.ParseInt(parts[1], 10, 64)
				if st.MemUsedMB < 0 {
					st.MemUsedMB = 0
				}
			}
		case 'S':
			parts := strings.Fields(val)
			if len(parts) >= 2 {
				st.SwapTotalMB, _ = strconv.ParseInt(parts[0], 10, 64)
				st.SwapUsedMB, _ = strconv.ParseInt(parts[1], 10, 64)
				if st.SwapTotalMB < 0 {
					st.SwapTotalMB = 0
				}
				if st.SwapUsedMB < 0 {
					st.SwapUsedMB = 0
				}
			}
		case 'D':
			parts := strings.Fields(val)
			if len(parts) >= 3 {
				totKB, _ := strconv.ParseFloat(parts[0], 64)
				usedKB, _ := strconv.ParseFloat(parts[1], 64)
				st.DiskTotalGB = math.Round((totKB/(1024*1024))*10) / 10
				st.DiskUsedGB = math.Round((usedKB/(1024*1024))*10) / 10
				pctStr := strings.TrimSuffix(parts[2], "%")
				st.DiskPercent, _ = strconv.Atoi(pctStr)
			}
		case 'N':
			parts := strings.Fields(val)
			if len(parts) >= 2 {
				st.NetRxBytes, _ = strconv.ParseInt(parts[0], 10, 64)
				st.NetTxBytes, _ = strconv.ParseInt(parts[1], 10, 64)
			}
		}
	}
	return st, snap, hasSnap
}
