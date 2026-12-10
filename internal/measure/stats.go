// Package measure implements the network measurements used by nettest:
// ICMP echo, TCP connect latency, UDP echo with per-direction metrics,
// traceroute, TCP bandwidth and UDP burst tests, plus the statistics
// helpers shared by the probe aggregator and the estimate engine.
package measure

import (
	"math"
	"sort"
	"time"
)

// Percentile returns the p-th percentile (0..100) of an ascending sorted
// slice using linear interpolation between closest ranks. It returns NaN
// for an empty slice.
func Percentile(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return math.NaN()
	}
	if n == 1 {
		return sorted[0]
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[n-1]
	}
	rank := p / 100 * float64(n-1)
	lo := int(math.Floor(rank))
	hi := lo + 1
	if hi >= n {
		return sorted[n-1]
	}
	frac := rank - float64(lo)
	return sorted[lo] + (sorted[hi]-sorted[lo])*frac
}

// SortedCopy returns an ascending sorted copy of v.
func SortedCopy(v []float64) []float64 {
	c := make([]float64, len(v))
	copy(c, v)
	sort.Float64s(c)
	return c
}

// Median returns the median of v (NaN when empty). v is not modified.
func Median(v []float64) float64 {
	return Percentile(SortedCopy(v), 50)
}

// Mean returns the arithmetic mean of v (NaN when empty).
func Mean(v []float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	s := 0.0
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

// MeanAbsDiff returns mean(|v[i]-v[i-1]|), the jitter definition used
// throughout nettest. It returns NaN when fewer than two values exist.
func MeanAbsDiff(v []float64) float64 {
	if len(v) < 2 {
		return math.NaN()
	}
	s := 0.0
	for i := 1; i < len(v); i++ {
		s += math.Abs(v[i] - v[i-1])
	}
	return s / float64(len(v)-1)
}

// LossRuns returns the longest run of consecutive losses and the number of
// runs whose length is at least minRun. oks is ordered by send sequence.
func LossRuns(oks []bool, minRun int) (longest, runs int) {
	cur := 0
	flush := func() {
		if cur > longest {
			longest = cur
		}
		if minRun > 0 && cur >= minRun {
			runs++
		}
		cur = 0
	}
	for _, ok := range oks {
		if ok {
			flush()
			continue
		}
		cur++
	}
	flush()
	return longest, runs
}

// Ms converts a duration to float milliseconds.
func Ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// Round3 rounds to 3 decimals (microsecond precision for millisecond values).
func Round3(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	return math.Round(x*1000) / 1000
}

// FloatPtr returns a pointer to a rounded copy of x, or nil when x is NaN.
// It is used for nullable JSON fields.
func FloatPtr(x float64) *float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return nil
	}
	r := Round3(x)
	return &r
}

// RTTStats summarises a set of round trip times in milliseconds.
type RTTStats struct {
	Min, P50, Avg, P95, P99, Max float64
}

// ComputeRTTStats returns NaN fields when rtts is empty.
func ComputeRTTStats(rtts []float64) RTTStats {
	if len(rtts) == 0 {
		n := math.NaN()
		return RTTStats{n, n, n, n, n, n}
	}
	s := SortedCopy(rtts)
	return RTTStats{
		Min: s[0],
		P50: Percentile(s, 50),
		Avg: Mean(s),
		P95: Percentile(s, 95),
		P99: Percentile(s, 99),
		Max: s[len(s)-1],
	}
}

// PingSummary is the result of a one-off series of pings (CLI and "ping" job).
type PingSummary struct {
	Target  string   `json:"target"`
	Method  string   `json:"method"`
	Sent    int      `json:"sent"`
	Recv    int      `json:"recv"`
	LossPct float64  `json:"loss_pct"`
	Min     *float64 `json:"min"`
	P50     *float64 `json:"p50"`
	Avg     *float64 `json:"avg"`
	P95     *float64 `json:"p95"`
	Max     *float64 `json:"max"`
	Jitter  *float64 `json:"jitter"`
	Error   string   `json:"error,omitempty"`
}

// Summarize builds a PingSummary from ordered per-probe results.
// rtts[i] is the RTT in ms for probe i, or NaN when lost.
func Summarize(target, method string, rtts []float64) PingSummary {
	ok := make([]float64, 0, len(rtts))
	for _, r := range rtts {
		if !math.IsNaN(r) {
			ok = append(ok, r)
		}
	}
	st := ComputeRTTStats(ok)
	ps := PingSummary{Target: target, Method: method, Sent: len(rtts), Recv: len(ok)}
	if ps.Sent > 0 {
		ps.LossPct = Round3(100 * float64(ps.Sent-ps.Recv) / float64(ps.Sent))
	}
	ps.Min, ps.P50, ps.Avg, ps.P95, ps.Max = FloatPtr(st.Min), FloatPtr(st.P50), FloatPtr(st.Avg), FloatPtr(st.P95), FloatPtr(st.Max)
	ps.Jitter = FloatPtr(MeanAbsDiff(ok))
	return ps
}

func nan() float64 { return math.NaN() }
