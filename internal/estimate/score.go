package estimate

import (
	"fmt"
	"math"

	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
	"github.com/woniuxiaodidi234-bit/nettest/internal/settings"
)

const (
	// minPeakMinutes is the peak data needed to score on the peak.
	minPeakMinutes = 30
	// minDegrMinutes is the data each period needs for degr_pct.
	minDegrMinutes = 30
	// minAMinutes is the A-level data needed (docs/03 section 8).
	minAMinutes = 10
)

// Sufficiency levels (docs/03 section 10).
const (
	SuffLow    = "不足"
	SuffBasic  = "基本"
	SuffEnough = "充分"
)

// sufficiency rates the amount of end-to-end data. Anything below "基本"
// is "不足".
func sufficiency(minutes, peakMinutes int) string {
	switch {
	case minutes >= 3*1440 && peakMinutes >= 360:
		return SuffEnough
	case minutes >= 1440 && peakMinutes >= 120:
		return SuffBasic
	default:
		return SuffLow
	}
}

// linearScore maps x to 100 at good or better and 0 at bad or worse.
func linearScore(x float64, th settings.Threshold) float64 {
	good, bad := th[0], th[1]
	switch {
	case x <= good:
		return 100
	case x >= bad:
		return 0
	default:
		return 100 * (bad - x) / (bad - good)
	}
}

// logScore is the logarithmic loss score of docs/03 section 9.
func logScore(x float64, th settings.Threshold) float64 {
	good, bad := th[0], th[1]
	s := 100 * (math.Log(bad) - math.Log(math.Max(x, 0.001))) / (math.Log(bad) - math.Log(good))
	return math.Max(0, math.Min(100, s))
}

// sceneScore computes a weighted 0–100 score; metrics without a value
// (nil) do not take part. It returns nil when nothing can be scored.
func sceneScore(sc settings.Scene, st Stats, degr *float64) *float64 {
	type metric struct {
		key string
		val *float64
		fn  func(float64, settings.Threshold) float64
		th  settings.Threshold
	}
	ms := []metric{
		{"lat", st.RTTP50, linearScore, sc.Lat},
		{"jit", st.Jitter, linearScore, sc.Jit},
		{"loss", st.LossPct, logScore, sc.Loss},
		{"spike", st.Spike, linearScore, sc.Spike},
		{"degr", degr, linearScore, sc.Degr},
	}
	sum, wsum := 0.0, 0.0
	for _, m := range ms {
		w := sc.Weights[m.key]
		if m.val == nil || w <= 0 {
			continue
		}
		sum += w * m.fn(*m.val, m.th)
		wsum += w
	}
	if wsum == 0 {
		return nil
	}
	v := math.Round(sum / wsum)
	return &v
}

// Grade turns a score into 优/良/中/差.
func Grade(score *float64) string {
	if score == nil {
		return ""
	}
	switch s := *score; {
	case s >= 85:
		return "优"
	case s >= 70:
		return "良"
	case s >= 55:
		return "中"
	default:
		return "差"
	}
}

// Verdict is the pass/fail outcome of an acceptance UDP burst.
type Verdict struct {
	Pass    bool     `json:"pass"`
	Reasons []string `json:"reasons"`
}

// JudgeBurst applies the acceptance criteria of docs/03 section 12.
func JudgeBurst(r measure.BurstResult, a settings.Acceptance) Verdict {
	v := Verdict{Pass: true, Reasons: []string{}}
	fail := func(format string, args ...any) {
		v.Pass = false
		v.Reasons = append(v.Reasons, fmt.Sprintf(format, args...))
	}
	if r.Recv == 0 || r.RTTP50 == nil || r.RTTP95 == nil {
		fail("没有收到任何回包")
		return v
	}
	if r.LossPct > a.UDPLossPct {
		fail("丢包 %.2f%% 超过上限 %.2f%%", r.LossPct, a.UDPLossPct)
	}
	if r.MaxBurst >= a.UDPMaxBurst {
		fail("最长连续丢包 %d 个，应少于 %d 个", r.MaxBurst, a.UDPMaxBurst)
	}
	if spike := *r.RTTP95 - *r.RTTP50; spike > a.UDPSpikeMs {
		fail("延迟尖刺（p95 − p50）%.1f ms 超过上限 %.1f ms", spike, a.UDPSpikeMs)
	}
	return v
}
