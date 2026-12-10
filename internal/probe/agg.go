package probe

import (
	"math"
	"sort"
	"sync"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
)

// sample is one probe attempt as seen by the aggregator.
type sample struct {
	sentAt   time.Time
	ok       bool
	rtt      float64 // ms
	err      string
	udp      bool
	upLost   int
	upIPDV   float64
	downIPDV float64
}

// aggregator groups samples of one task into minute buckets (docs/03 §4).
type aggregator struct {
	key     string
	timeout time.Duration

	mu      sync.Mutex
	buckets map[int64][]sample
}

func newAggregator(key string, timeout time.Duration) *aggregator {
	return &aggregator{key: key, timeout: timeout, buckets: map[int64][]sample{}}
}

func minuteOf(t time.Time) int64 { return t.Unix() / 60 * 60 }

func (a *aggregator) add(s sample) {
	m := minuteOf(s.sentAt)
	a.mu.Lock()
	a.buckets[m] = append(a.buckets[m], s)
	a.mu.Unlock()
}

// collect returns the rounds of closed minutes. With force, every bucket is
// returned (used when a task stops).
func (a *aggregator) collect(now time.Time, force bool) []proto.Round {
	a.mu.Lock()
	var ready []int64
	for m := range a.buckets {
		end := time.Unix(m+60, 0).Add(a.timeout + time.Second)
		if force || !now.Before(end) {
			ready = append(ready, m)
		}
	}
	sort.Slice(ready, func(i, j int) bool { return ready[i] < ready[j] })
	out := make([]proto.Round, 0, len(ready))
	for _, m := range ready {
		out = append(out, buildRound(a.key, m, a.buckets[m]))
		delete(a.buckets, m)
	}
	a.mu.Unlock()
	return out
}

// buildRound computes the minute statistics of docs/03 section 4.
func buildRound(key string, ts int64, ss []sample) proto.Round {
	sort.Slice(ss, func(i, j int) bool { return ss[i].sentAt.Before(ss[j].sentAt) })
	r := proto.Round{Key: key, TS: ts, Sent: len(ss)}
	oks := make([]bool, len(ss))
	var rtts []float64
	var upLost int
	var upIPDV, downIPDV []float64
	isUDP := false
	for i, s := range ss {
		oks[i] = s.ok
		if s.err != "" {
			r.Err = s.err
		}
		if s.udp {
			isUDP = true
		}
		if !s.ok {
			continue
		}
		r.Recv++
		rtts = append(rtts, s.rtt)
		upLost += s.upLost
		if !math.IsNaN(s.upIPDV) {
			upIPDV = append(upIPDV, s.upIPDV)
		}
		if !math.IsNaN(s.downIPDV) {
			downIPDV = append(downIPDV, s.downIPDV)
		}
	}
	st := measure.ComputeRTTStats(rtts)
	r.Min, r.P50, r.Avg, r.P95, r.Max = measure.FloatPtr(st.Min), measure.FloatPtr(st.P50), measure.FloatPtr(st.Avg), measure.FloatPtr(st.P95), measure.FloatPtr(st.Max)
	r.Jitter = measure.FloatPtr(measure.MeanAbsDiff(rtts))
	r.Burst, _ = measure.LossRuns(oks, 0)
	if isUDP {
		lost := r.Sent - r.Recv
		if upLost > lost {
			upLost = lost
		}
		down := lost - upLost
		r.UpLost, r.DownLost = &upLost, &down
		r.UpJitter = measure.FloatPtr(measure.Mean(upIPDV))
		r.DownJitter = measure.FloatPtr(measure.Mean(downIPDV))
	}
	return r
}
