package measure

import (
	"math"
	"net"
	"sort"
	"time"
)

// Hop is one traceroute hop.
type Hop struct {
	TTL  int      `json:"ttl"`
	IP   string   `json:"ip"`  // empty when no router answered
	RTT  *float64 `json:"rtt"` // average RTT in ms of the answers
	Loss float64  `json:"loss"`
	// Filled in by the hub:
	ASN    int    `json:"asn,omitempty"`
	ASName string `json:"as_name,omitempty"`
	Label  string `json:"label,omitempty"`
}

// TraceResult is the outcome of a traceroute.
type TraceResult struct {
	Dest    string `json:"dest"`
	Reached bool   `json:"reached"`
	Hops    []Hop  `json:"hops"`
}

// TraceOptions configures Traceroute.
type TraceOptions struct {
	MaxHops int           // default 30
	Probes  int           // probes per TTL, default 2
	Wait    time.Duration // total wait for answers, default 3s
}

func (o *TraceOptions) defaults() {
	if o.MaxHops <= 0 || o.MaxHops > 64 {
		o.MaxHops = 30
	}
	if o.Probes <= 0 || o.Probes > 5 {
		o.Probes = 2
	}
	if o.Wait <= 0 {
		o.Wait = 3 * time.Second
	}
}

// traceAnswer is one answer collected during a traceroute.
type traceAnswer struct {
	ttl     int
	from    net.IP
	rtt     time.Duration
	reached bool
}

// buildHops turns raw answers into the hop list: it stops at the first TTL
// that reached the destination and trims unanswered trailing hops.
func buildHops(dest net.IP, answers []traceAnswer, maxHops, probes int) *TraceResult {
	res := &TraceResult{Dest: dest.String()}
	byTTL := map[int][]traceAnswer{}
	reachTTL := math.MaxInt
	for _, a := range answers {
		byTTL[a.ttl] = append(byTTL[a.ttl], a)
		if a.reached && a.ttl < reachTTL {
			reachTTL = a.ttl
		}
	}
	last := 0
	if reachTTL != math.MaxInt {
		res.Reached = true
		last = reachTTL
	} else {
		for ttl := range byTTL {
			if ttl > last {
				last = ttl
			}
		}
	}
	if last > maxHops {
		last = maxHops
	}
	for ttl := 1; ttl <= last; ttl++ {
		as := byTTL[ttl]
		h := Hop{TTL: ttl, Loss: 1}
		if len(as) > 0 {
			// Most frequent responder wins.
			count := map[string]int{}
			var sum float64
			for _, a := range as {
				count[a.from.String()]++
				sum += Ms(a.rtt)
			}
			keys := make([]string, 0, len(count))
			for k := range count {
				keys = append(keys, k)
			}
			sort.Slice(keys, func(i, j int) bool {
				if count[keys[i]] != count[keys[j]] {
					return count[keys[i]] > count[keys[j]]
				}
				return keys[i] < keys[j]
			})
			h.IP = keys[0]
			h.RTT = FloatPtr(sum / float64(len(as)))
			answered := len(as)
			if answered > probes {
				answered = probes
			}
			h.Loss = Round3(1 - float64(answered)/float64(probes))
		}
		res.Hops = append(res.Hops, h)
	}
	return res
}

// RouteSignature returns a stable string identifying the path.
func RouteSignature(hops []Hop) string {
	s := ""
	for i, h := range hops {
		if i > 0 {
			s += ">"
		}
		if h.IP == "" {
			s += "*"
		} else {
			s += h.IP
		}
	}
	return s
}
