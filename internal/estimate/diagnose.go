package estimate

import (
	"fmt"
	"math"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
	"github.com/woniuxiaodidi234-bit/nettest/internal/settings"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

// Monitoring parameters of docs/03 section 13.
const (
	// A leg is "worse" when its loss grew by this many percentage points…
	worseLossPP = 1.0
	// …or its RTT grew by this fraction over the baseline.
	worseRTTFrac = 0.30
	// Share of candidates whose leg got worse that blames a shared end.
	sharedShare = 0.70
	// The forwarding program is suspect when fwd is this much worse than
	// the two legs together.
	fwdLossPP = 1.0
	fwdRTTMs  = 20.0
	// Minutes without any end-to-end data that count as an outage.
	silentMinutes = 3
	// Results of a minute reach the hub within about this delay.
	reportDelay = 90 * time.Second
)

// Summary is a short aggregate used by monitoring.
type Summary struct {
	Minutes int      `json:"minutes"`
	LossPct *float64 `json:"loss_pct"`
	RTT     *float64 `json:"rtt"` // median of the per-minute RTT
}

// Summarize aggregates the points in [from, to).
func Summarize(ps []Point, from, to int64) Summary {
	sel := in(ps, from, to)
	s := Summary{Minutes: len(sel)}
	if len(sel) == 0 {
		return s
	}
	var rtts []float64
	loss := 0.0
	for _, p := range sel {
		loss += p.Loss
		if !math.IsNaN(p.RTT) {
			rtts = append(rtts, p.RTT)
		}
	}
	s.LossPct = measure.FloatPtr(100 * loss / float64(len(sel)))
	s.RTT = measure.FloatPtr(measure.Median(rtts))
	return s
}

// Check compares a recent window with the baseline of one path.
type Check struct {
	Recent Summary `json:"recent"`
	Base   Summary `json:"base"`
}

// Worse applies the "变差" rule: loss +1 point or RTT +30%.
func (c Check) Worse() bool { return c.Degradation() >= 1 }

// Degradation measures how much worse the path got, in units of the
// "变差" thresholds (≥ 1 means worse). Unknown values count as 0.
func (c Check) Degradation() float64 {
	if c.Recent.Minutes == 0 || c.Base.Minutes == 0 {
		return 0
	}
	d := 0.0
	if c.Recent.LossPct != nil && c.Base.LossPct != nil {
		d = math.Max(d, (*c.Recent.LossPct-*c.Base.LossPct)/worseLossPP)
	}
	if c.Recent.RTT != nil && c.Base.RTT != nil && *c.Base.RTT > 0 {
		d = math.Max(d, (*c.Recent.RTT / *c.Base.RTT - 1)/worseRTTFrac)
	}
	return d
}

// Health is the monitoring state of one candidate.
type Health struct {
	CandidateID int64  `json:"candidate_id"`
	Name        string `json:"name"`
	Level       string `json:"level"`
	Mode        string `json:"mode"`
	HasData     bool   `json:"has_data"`
	E2E         Check  `json:"e2e"`
	Leg1        Check  `json:"leg1"`
	Leg2        Check  `json:"leg2"`
	// Combined is the recent end-to-end estimate from the two p2p legs,
	// compared with the measured forward path (A level, fwd mode only).
	Combined *Summary `json:"combined,omitempty"`
	// Silent counts the latest minutes without end-to-end data.
	Silent int `json:"silent"`
	// RecentFrom and RecentTo delimit the recent window.
	RecentFrom int64 `json:"recent_from"`
	RecentTo   int64 `json:"recent_to"`
}

// MonitorEngine returns an engine covering the 24-hour baseline before now.
func MonitorEngine(f Fetcher, plan store.Plan, now time.Time) (*Engine, error) {
	return NewEngine(f, plan, 1, now, settings.Default().Score)
}

// Health evaluates a candidate over the last windowMin complete minutes
// against the preceding 24 hours.
func (e *Engine) Health(c store.Candidate, now time.Time, windowMin int) (Health, error) {
	h := Health{CandidateID: c.ID, Name: c.Name}
	d, err := e.own(c)
	if err != nil {
		return h, err
	}
	last := now.Add(-reportDelay).Unix()/60*60 - 60 // last complete minute
	h.RecentTo = last + 60
	h.RecentFrom = h.RecentTo - int64(windowMin)*60
	baseFrom := h.RecentFrom - 24*3600
	if d.level == "" {
		return h, nil
	}
	h.HasData, h.Level, h.Mode = true, d.level, d.mode
	chk := func(ps []Point) Check {
		return Check{Recent: Summarize(ps, h.RecentFrom, h.RecentTo), Base: Summarize(ps, baseFrom, h.RecentFrom)}
	}
	h.E2E, h.Leg1, h.Leg2 = chk(d.e2e), chk(d.leg1), chk(d.leg2)
	if d.mode == ModeForward && len(d.leg1) > 0 && len(d.leg2) > 0 {
		var m1, m2 []Minute
		for _, p := range in(d.leg1, h.RecentFrom, h.RecentTo) {
			m1 = append(m1, pointMinute(p))
		}
		for _, p := range in(d.leg2, h.RecentFrom, h.RecentTo) {
			m2 = append(m2, pointMinute(p))
		}
		s := Summarize(combine(m1, m2, 0), h.RecentFrom, h.RecentTo)
		h.Combined = &s
	}
	// Count trailing minutes without end-to-end data.
	have := map[int64]bool{}
	for _, p := range in(d.e2e, h.RecentTo-3600, h.RecentTo) {
		have[p.TS] = true
	}
	for ts := last; ts > last-3600 && !have[ts]; ts -= 60 {
		h.Silent++
	}
	return h, nil
}

// pointMinute turns a leg point back into a minute so legs can be combined
// (100 probes keep two decimals of the loss fraction).
func pointMinute(p Point) Minute {
	const n = 100
	return Minute{TS: p.TS, Sent: n, Recv: n - int(math.Round(p.Loss*n)), P50: p.RTT, Jitter: p.Jitter, Burst: p.Burst}
}

// Abnormal applies the alert conditions of docs/03 section 13.
func Abnormal(h Health, a settings.Alert) (bool, []string) {
	if !h.HasData {
		return false, nil
	}
	var why []string
	if h.Silent >= silentMinutes {
		why = append(why, fmt.Sprintf("已经连续 %d 分钟没有数据", h.Silent))
	}
	r, b := h.E2E.Recent, h.E2E.Base
	if r.LossPct != nil && *r.LossPct >= a.LossPct {
		why = append(why, fmt.Sprintf("最近 %d 分钟丢包 %.2f%%（阈值 %.2f%%）", r.Minutes, *r.LossPct, a.LossPct))
	}
	if r.RTT != nil && b.RTT != nil && *r.RTT >= *b.RTT*(1+a.RTTIncreasePct/100) {
		why = append(why, fmt.Sprintf("延迟中位数 %.1f ms，比 24 小时基线 %.1f ms 高出 %.0f%%", *r.RTT, *b.RTT, 100*(*r.RTT / *b.RTT - 1)))
	}
	return len(why) > 0, why
}

// Segments of the diagnosis.
const (
	SegLocal   = "local"
	SegLanding = "landing"
	SegForward = "forward"
	SegLeg1    = "leg1"
	SegLeg2    = "leg2"
	SegUnknown = "unknown"
)

// SegmentText is the Chinese description of a segment.
var SegmentText = map[string]string{
	SegLocal:   "本地网络异常",
	SegLanding: "落地网络异常",
	SegForward: "中转上的转发程序异常",
	SegLeg1:    "中转第一段（入口）异常",
	SegLeg2:    "中转第二段（出口）异常",
	SegUnknown: "暂时无法判断是哪一段的问题",
}

// Diagnosis is the outcome of the segment diagnosis.
type Diagnosis struct {
	Segment string `json:"segment"`
	Text    string `json:"text"`
	Detail  string `json:"detail"`
}

// Diagnose locates the problem of h using all candidates of the same plan
// (docs/03 section 13.3). The shared-end rules need at least two
// candidates with data; with one candidate a local problem cannot be told
// apart from a problem of the relay's first leg.
func Diagnose(h Health, plan []Health) Diagnosis {
	withData, worse1, worse2 := 0, 0, 0
	for _, o := range plan {
		if !o.HasData || o.Leg1.Recent.Minutes == 0 || o.Leg2.Recent.Minutes == 0 {
			continue
		}
		withData++
		if o.Leg1.Worse() {
			worse1++
		}
		if o.Leg2.Worse() {
			worse2++
		}
	}
	mk := func(seg, detail string) Diagnosis {
		return Diagnosis{Segment: seg, Text: SegmentText[seg], Detail: detail}
	}
	if withData >= 2 {
		if float64(worse1) >= sharedShare*float64(withData) {
			return mk(SegLocal, fmt.Sprintf("%d 个候选里有 %d 个的第一段同时变差", withData, worse1))
		}
		if float64(worse2) >= sharedShare*float64(withData) {
			return mk(SegLanding, fmt.Sprintf("%d 个候选里有 %d 个的第二段同时变差", withData, worse2))
		}
	}
	if h.Combined != nil && h.E2E.Recent.Minutes > 0 {
		f, c := h.E2E.Recent, *h.Combined
		if f.LossPct != nil && c.LossPct != nil && *f.LossPct-*c.LossPct > fwdLossPP {
			return mk(SegForward, fmt.Sprintf("经转发端口的丢包 %.2f%%，两段直连合计只有 %.2f%%", *f.LossPct, *c.LossPct))
		}
		if f.RTT != nil && c.RTT != nil && *f.RTT-*c.RTT > fwdRTTMs {
			return mk(SegForward, fmt.Sprintf("经转发端口的延迟 %.1f ms，比两段直连之和 %.1f ms 高 %.1f ms", *f.RTT, *c.RTT, *f.RTT-*c.RTT))
		}
	}
	d1, d2 := h.Leg1.Degradation(), h.Leg2.Degradation()
	switch {
	case d1 == 0 && d2 == 0:
		return mk(SegUnknown, "两段数据都没有明显变差")
	case d1 >= d2:
		return mk(SegLeg1, "第一段变差得更多")
	default:
		return mk(SegLeg2, "第二段变差得更多")
	}
}
