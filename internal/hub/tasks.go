package hub

import (
	"sort"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

// Default and minimum intervals (docs/03 section 1).
const (
	icmpIntervalB  = 2000
	icmpIntervalC  = 10000
	icmpMinMs      = 1000
	tcpIntervalB   = 5000
	tcpIntervalC   = 10000
	tcpMinMs       = 2000
	udpIntervalMs  = 1000
	udpMinMs       = 200
	traceInterval  = int(30 * time.Minute / time.Millisecond)
	traceMinMs     = int(5 * time.Minute / time.Millisecond)
	icmpTimeoutMs  = 2000
	tcpTimeoutMs   = 3000
	udpTimeoutMs   = 2000
	icmpPayload    = 56
	udpPayload     = 64
	candRejected   = "rejected"
	sideBoth       = "both"
	sideEntry      = "entry"
	sideExit       = "exit"
	evidenceC      = "C"
	typePrivate    = "private_line"
	typeReference  = "reference"
	defaultTZ      = "Asia/Shanghai"
	defaultPeakBeg = 20
	defaultPeakEnd = 23
)

// targetInterval returns the effective interval of a target in ms.
func targetInterval(t store.Target) int {
	var def, minMs int
	switch t.Method {
	case proto.TaskTCP:
		def, minMs = tcpIntervalB, tcpMinMs
		if t.Evidence == evidenceC {
			def = tcpIntervalC
		}
	default:
		def, minMs = icmpIntervalB, icmpMinMs
		if t.Evidence == evidenceC {
			def = icmpIntervalC
		}
	}
	if t.IntervalMs <= 0 {
		return def
	}
	if t.IntervalMs < minMs {
		return minMs
	}
	return t.IntervalMs
}

func targetTask(t store.Target) proto.Task {
	task := proto.Task{Key: proto.TargetKey(t.ID, t.Method), Type: t.Method, Host: t.Host, IntervalMs: targetInterval(t)}
	if t.Method == proto.TaskTCP {
		task.Port, task.TimeoutMs = t.Port, tcpTimeoutMs
	} else {
		task.TimeoutMs, task.Size = icmpTimeoutMs, icmpPayload
	}
	return task
}

func udpTask(key, host string, port int) proto.Task {
	return proto.Task{Key: key, Type: proto.TaskUDP, Host: host, Port: port, IntervalMs: udpIntervalMs, TimeoutMs: udpTimeoutMs, Size: udpPayload}
}

// ComputeTasks derives every probe's task list from the configuration
// (docs/03 section 3). The result is deterministic: tasks are sorted by key.
func ComputeTasks(probes []store.Probe, plans []store.Plan, cands []store.Candidate) map[int64][]proto.Task {
	byID := map[int64]*store.Probe{}
	for i := range probes {
		byID[probes[i].ID] = &probes[i]
	}
	out := map[int64]map[string]proto.Task{}
	add := func(probe int64, t proto.Task) {
		if out[probe] == nil {
			out[probe] = map[string]proto.Task{}
		}
		out[probe][t.Key] = t
	}
	for _, pl := range plans {
		if !pl.Enabled || pl.OriginProbeID == nil || pl.LandingProbeID == nil {
			continue
		}
		o, l := byID[*pl.OriginProbeID], byID[*pl.LandingProbeID]
		if o == nil || l == nil {
			continue
		}
		for _, c := range cands {
			if c.Status == candRejected {
				continue
			}
			for _, t := range c.Targets {
				if !t.Enabled || t.Host == "" {
					continue
				}
				task := targetTask(t)
				onOrigin := t.Side == sideBoth || t.Side == sideEntry || t.Side == ""
				onLanding := t.Side == sideBoth || t.Side == sideExit || t.Side == ""
				if onOrigin {
					add(o.ID, task)
				}
				if onLanding {
					add(l.ID, task)
				}
				if t.Trace {
					tr := proto.Task{Key: proto.TraceKey(t.ID), Type: proto.TaskTrace, Host: t.Host, IntervalMs: traceInterval, TimeoutMs: 30000}
					if onOrigin {
						add(o.ID, tr)
					}
					if onLanding {
						add(l.ID, tr)
					}
				}
			}
			if c.RelayProbeID == nil {
				continue
			}
			r := byID[*c.RelayProbeID]
			if r == nil {
				continue
			}
			if h, p := r.EffectiveHost(), r.EffectivePort(); h != "" && p > 0 {
				add(o.ID, udpTask(proto.P2PKey(o.ID, r.ID), h, p))
			}
			if h, p := l.EffectiveHost(), l.EffectivePort(); h != "" && p > 0 {
				add(r.ID, udpTask(proto.P2PKey(r.ID, l.ID), h, p))
			}
			if c.ForwardHost != "" && c.ForwardPort > 0 {
				add(o.ID, udpTask(proto.FwdKey(c.ID), c.ForwardHost, c.ForwardPort))
			}
		}
	}
	res := map[int64][]proto.Task{}
	for pid, m := range out {
		list := make([]proto.Task, 0, len(m))
		for _, t := range m {
			list = append(list, t)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Key < list[j].Key })
		res[pid] = list
	}
	return res
}
