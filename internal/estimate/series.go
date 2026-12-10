// Package estimate turns minute statistics into the per-candidate
// estimates of docs/03 sections 5–11 and the segment diagnosis of
// section 13. It is pure: all data comes through a Fetcher.
package estimate

import (
	"math"
	"sort"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
)

// Minute is one stored minute of a measurement series. P50 and Jitter are
// NaN when unknown.
type Minute struct {
	TS     int64
	Sent   int
	Recv   int
	P50    float64
	Jitter float64
	Burst  int
}

// SeriesInfo summarises a series over a window without loading it.
type SeriesInfo struct {
	Minutes int    // minutes with at least one probe sent
	Recv    int    // replies received
	LastErr string // most recent error text, if any
}

// Fetcher loads measurement data for [from, to).
type Fetcher interface {
	Info(probeID int64, key string, from, to int64) (SeriesInfo, error)
	Minutes(probeID int64, key string, from, to int64) ([]Minute, error)
}

// Point is one minute of a path (a single leg or the end-to-end path).
type Point struct {
	TS     int64
	RTT    float64 // ms; NaN when nothing came back
	Loss   float64 // fraction 0..1
	Jitter float64 // ms; NaN when unknown
	Burst  int
}

// single converts a measured series into points.
func single(ms []Minute, extraMs float64) []Point {
	out := make([]Point, 0, len(ms))
	for _, m := range ms {
		if m.Sent <= 0 {
			continue
		}
		rtt := math.NaN()
		if m.Recv > 0 && !math.IsNaN(m.P50) {
			rtt = m.P50 + extraMs
		}
		out = append(out, Point{TS: m.TS, RTT: rtt, Loss: float64(m.Sent-m.Recv) / float64(m.Sent), Jitter: m.Jitter, Burst: m.Burst})
	}
	return out
}

// combine merges two legs minute by minute (docs/03 section 5.2). Minutes
// missing from either leg are skipped.
func combine(a, b []Minute, extraMs float64) []Point {
	out := make([]Point, 0, min(len(a), len(b)))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		x, y := a[i], b[j]
		switch {
		case x.TS < y.TS:
			i++
			continue
		case x.TS > y.TS:
			j++
			continue
		}
		i++
		j++
		if x.Sent <= 0 || y.Sent <= 0 {
			continue
		}
		l1 := float64(x.Sent-x.Recv) / float64(x.Sent)
		l2 := float64(y.Sent-y.Recv) / float64(y.Sent)
		p := Point{TS: x.TS, RTT: math.NaN(), Jitter: math.NaN(), Loss: 1 - (1-l1)*(1-l2), Burst: max(x.Burst, y.Burst)}
		if x.Recv > 0 && y.Recv > 0 && !math.IsNaN(x.P50) && !math.IsNaN(y.P50) {
			p.RTT = x.P50 + y.P50 + extraMs
		}
		if !math.IsNaN(x.Jitter) && !math.IsNaN(y.Jitter) {
			p.Jitter = math.Sqrt(x.Jitter*x.Jitter + y.Jitter*y.Jitter)
		}
		out = append(out, p)
	}
	return out
}

// Window is the evaluation period and the plan's peak definition.
type Window struct {
	From, To  int64 // [From, To), minute aligned
	Loc       *time.Location
	PeakStart int
	PeakEnd   int
}

// NewWindow returns the window of the last days days before now.
func NewWindow(days int, now time.Time, loc *time.Location, peakStart, peakEnd int) Window {
	if loc == nil {
		loc = time.UTC
	}
	to := now.Unix()/60*60 + 60
	return Window{From: to - int64(days)*86400, To: to, Loc: loc, PeakStart: peakStart, PeakEnd: peakEnd}
}

// Hour returns the local hour of ts.
func (w Window) Hour(ts int64) int { return time.Unix(ts, 0).In(w.Loc).Hour() }

// IsPeakHour applies docs/03 section 6; start > end wraps past midnight.
func (w Window) IsPeakHour(h int) bool {
	if w.PeakStart < w.PeakEnd {
		return h >= w.PeakStart && h < w.PeakEnd
	}
	return h >= w.PeakStart || h < w.PeakEnd
}

// IsPeak reports whether the minute starting at ts is in the peak.
func (w Window) IsPeak(ts int64) bool { return w.IsPeakHour(w.Hour(ts)) }

// in keeps the points inside [from, to).
func in(ps []Point, from, to int64) []Point {
	lo := sort.Search(len(ps), func(i int) bool { return ps[i].TS >= from })
	hi := sort.Search(len(ps), func(i int) bool { return ps[i].TS >= to })
	return ps[lo:hi]
}

// split divides points into peak and off-peak minutes.
func (w Window) split(ps []Point) (peak, off []Point) {
	for _, p := range ps {
		if w.IsPeak(p.TS) {
			peak = append(peak, p)
		} else {
			off = append(off, p)
		}
	}
	return peak, off
}

// days counts the distinct local dates covered.
func (w Window) days(ps []Point) int {
	seen := map[int]bool{}
	for _, p := range ps {
		y, m, d := time.Unix(p.TS, 0).In(w.Loc).Date()
		seen[y*10000+int(m)*100+d] = true
	}
	return len(seen)
}

// Stats are the window statistics of docs/03 section 7.
type Stats struct {
	Minutes      int      `json:"minutes"`
	RTTP50       *float64 `json:"rtt_p50"`
	RTTP95       *float64 `json:"rtt_p95"`
	LossPct      *float64 `json:"loss_pct"`
	Jitter       *float64 `json:"jitter"`
	Spike        *float64 `json:"spike"`
	BurstPerHour *float64 `json:"burst_per_hour"`
}

func computeStats(ps []Point) Stats {
	st := Stats{Minutes: len(ps)}
	if len(ps) == 0 {
		return st
	}
	var rtts, jits []float64
	loss, bursts := 0.0, 0
	for _, p := range ps {
		if !math.IsNaN(p.RTT) {
			rtts = append(rtts, p.RTT)
		}
		if !math.IsNaN(p.Jitter) {
			jits = append(jits, p.Jitter)
		}
		loss += p.Loss
		if p.Burst >= 3 {
			bursts++
		}
	}
	sort.Float64s(rtts)
	p50, p95 := measure.Percentile(rtts, 50), measure.Percentile(rtts, 95)
	st.RTTP50, st.RTTP95 = measure.FloatPtr(p50), measure.FloatPtr(p95)
	st.Spike = measure.FloatPtr(p95 - p50)
	st.LossPct = measure.FloatPtr(100 * loss / float64(len(ps)))
	st.Jitter = measure.FloatPtr(measure.Mean(jits))
	st.BurstPerHour = measure.FloatPtr(float64(bursts) / (float64(len(ps)) / 60))
	return st
}

// degradation is docs/03 section 7's degr_pct. Both periods need at least
// minDegrMinutes minutes, otherwise it is unknown (nil).
func degradation(peak, off Stats) *float64 {
	if peak.Minutes < minDegrMinutes || off.Minutes < minDegrMinutes || peak.RTTP50 == nil || off.RTTP50 == nil || *off.RTTP50 <= 0 {
		return nil
	}
	return measure.FloatPtr(math.Max(0, 100*(*peak.RTTP50 / *off.RTTP50 - 1)))
}

// Hour is one hour of the 24-hour profile.
type Hour struct {
	Hour    int      `json:"hour"`
	Peak    bool     `json:"peak"`
	Minutes int      `json:"minutes"`
	RTTP50  *float64 `json:"rtt_p50"`
	LossPct *float64 `json:"loss_pct"`
	Jitter  *float64 `json:"jitter"`
}

// hourly returns the 24-hour profile in the plan's time zone.
func (w Window) hourly(ps []Point) []Hour {
	var rtt, loss, jit [24][]float64
	var n [24]int
	for _, p := range ps {
		h := w.Hour(p.TS)
		n[h]++
		loss[h] = append(loss[h], p.Loss)
		if !math.IsNaN(p.RTT) {
			rtt[h] = append(rtt[h], p.RTT)
		}
		if !math.IsNaN(p.Jitter) {
			jit[h] = append(jit[h], p.Jitter)
		}
	}
	out := make([]Hour, 24)
	for h := range 24 {
		out[h] = Hour{Hour: h, Peak: w.IsPeakHour(h), Minutes: n[h],
			RTTP50: measure.FloatPtr(measure.Median(rtt[h])), Jitter: measure.FloatPtr(measure.Mean(jit[h]))}
		if n[h] > 0 {
			out[h].LossPct = measure.FloatPtr(100 * measure.Mean(loss[h]))
		}
	}
	return out
}

// Series is a downsampled time series for charts: every slice has one
// entry per bucket, null where there is no data.
type Series struct {
	Step    int64      `json:"step"` // seconds per bucket
	TS      []int64    `json:"ts"`
	RTT     []*float64 `json:"rtt"`
	Leg1RTT []*float64 `json:"leg1_rtt"`
	Leg2RTT []*float64 `json:"leg2_rtt"`
	LossPct []*float64 `json:"loss_pct"`
	Jitter  []*float64 `json:"jitter"`
}

var niceSteps = []int64{1, 2, 5, 10, 15, 20, 30, 60, 120, 180, 360, 720, 1440}

// stepFor picks the smallest nice bucket (in seconds) that keeps the
// series within maxPoints buckets.
func stepFor(from, to int64, maxPoints int) int64 {
	minutes := (to - from) / 60
	for _, s := range niceSteps {
		if minutes/s <= int64(maxPoints) {
			return s * 60
		}
	}
	return niceSteps[len(niceSteps)-1] * 60
}

type bucketAcc struct {
	rtt  []float64
	loss []float64
	jit  []float64
}

func bucketize(ps []Point, from, step int64, n int) []bucketAcc {
	out := make([]bucketAcc, n)
	for _, p := range ps {
		i := int((p.TS - from) / step)
		if i < 0 || i >= n {
			continue
		}
		out[i].loss = append(out[i].loss, p.Loss)
		if !math.IsNaN(p.RTT) {
			out[i].rtt = append(out[i].rtt, p.RTT)
		}
		if !math.IsNaN(p.Jitter) {
			out[i].jit = append(out[i].jit, p.Jitter)
		}
	}
	return out
}

// downsample builds the chart series of the end-to-end path and both legs.
// Buckets use the median RTT and the mean loss and jitter.
func downsample(w Window, e2e, leg1, leg2 []Point, maxPoints int) Series {
	step := stepFor(w.From, w.To, maxPoints)
	from := w.From / step * step
	n := int((w.To - from + step - 1) / step)
	s := Series{Step: step, TS: make([]int64, n), RTT: make([]*float64, n), Leg1RTT: make([]*float64, n),
		Leg2RTT: make([]*float64, n), LossPct: make([]*float64, n), Jitter: make([]*float64, n)}
	be, b1, b2 := bucketize(e2e, from, step, n), bucketize(leg1, from, step, n), bucketize(leg2, from, step, n)
	for i := range n {
		s.TS[i] = from + int64(i)*step
		s.RTT[i] = measure.FloatPtr(measure.Median(be[i].rtt))
		s.Jitter[i] = measure.FloatPtr(measure.Mean(be[i].jit))
		if len(be[i].loss) > 0 {
			s.LossPct[i] = measure.FloatPtr(100 * measure.Mean(be[i].loss))
		}
		s.Leg1RTT[i] = measure.FloatPtr(measure.Median(b1[i].rtt))
		s.Leg2RTT[i] = measure.FloatPtr(measure.Median(b2[i].rtt))
	}
	return s
}
