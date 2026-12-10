package estimate

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/settings"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

// ---- test fixtures (synthetic data lives only in tests) ----

type seriesKey struct {
	probe int64
	key   string
}

type fakeFetcher struct {
	data map[seriesKey][]Minute
	errs map[seriesKey]string
}

func newFake() *fakeFetcher {
	return &fakeFetcher{data: map[seriesKey][]Minute{}, errs: map[seriesKey]string{}}
}

func (f *fakeFetcher) Info(probe int64, key string, from, to int64) (SeriesInfo, error) {
	var in SeriesInfo
	for _, m := range f.data[seriesKey{probe, key}] {
		if m.TS >= from && m.TS < to {
			in.Minutes++
			in.Recv += m.Recv
		}
	}
	in.LastErr = f.errs[seriesKey{probe, key}]
	return in, nil
}

func (f *fakeFetcher) Minutes(probe int64, key string, from, to int64) ([]Minute, error) {
	var out []Minute
	for _, m := range f.data[seriesKey{probe, key}] {
		if m.TS >= from && m.TS < to {
			out = append(out, m)
		}
	}
	return out, nil
}

// put generates one minute per ts in [from, to) with gen.
func (f *fakeFetcher) put(probe int64, key string, from, to int64, gen func(ts int64) Minute) {
	k := seriesKey{probe, key}
	for ts := from; ts < to; ts += 60 {
		m := gen(ts)
		m.TS = ts
		f.data[k] = append(f.data[k], m)
	}
}

func steady(p50, jitter float64, sent, recv int) func(int64) Minute {
	return func(int64) Minute { return Minute{Sent: sent, Recv: recv, P50: p50, Jitter: jitter} }
}

const (
	pO = 1 // origin probe
	pL = 2 // landing probe
	pR = 3 // relay probe
)

var shanghai, _ = time.LoadLocation("Asia/Shanghai")

// now is 2026-12-01 12:00:30 in Shanghai.
var now = time.Date(2026, 12, 1, 12, 0, 30, 0, shanghai)

func i64(v int64) *int64 { return &v }

func testPlan() store.Plan {
	return store.Plan{ID: 1, Name: "p", OriginProbeID: i64(pO), LandingProbeID: i64(pL), TZ: "Asia/Shanghai", PeakStart: 20, PeakEnd: 23, Enabled: true}
}

func engine(t *testing.T, f Fetcher, days int) *Engine {
	t.Helper()
	e, err := NewEngine(f, testPlan(), days, now, settings.Default().Score)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func target(id int64, host, method, side, evidence string) store.Target {
	return store.Target{ID: id, Host: host, Method: method, Side: side, Evidence: evidence, Enabled: true}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func val(p *float64) float64 {
	if p == nil {
		return math.NaN()
	}
	return *p
}

// ---- section 5.2: minute combination ----

func TestCombine(t *testing.T) {
	a := []Minute{
		{TS: 0, Sent: 30, Recv: 30, P50: 20, Jitter: 3, Burst: 0},
		{TS: 60, Sent: 30, Recv: 27, P50: 21, Jitter: 1, Burst: 2},
		{TS: 120, Sent: 30, Recv: 0, P50: math.NaN(), Jitter: math.NaN(), Burst: 30},
		{TS: 240, Sent: 30, Recv: 30, P50: 20, Jitter: 1},
	}
	b := []Minute{
		{TS: 0, Sent: 60, Recv: 60, P50: 30, Jitter: 4},
		{TS: 60, Sent: 60, Recv: 54, P50: 31, Jitter: math.NaN(), Burst: 4},
		{TS: 120, Sent: 60, Recv: 60, P50: 30, Jitter: 2},
		{TS: 180, Sent: 60, Recv: 60, P50: 30, Jitter: 2}, // no leg-1 minute: skipped
	}
	ps := combine(a, b, 5)
	if len(ps) != 3 {
		t.Fatalf("want 3 combined minutes, got %d", len(ps))
	}
	if p := ps[0]; !near(p.RTT, 55) || !near(p.Loss, 0) || !near(p.Jitter, 5) || p.Burst != 0 {
		t.Errorf("minute 0: %+v", p)
	}
	// loss = 1 − (1 − 0.1)(1 − 0.1) = 0.19
	if p := ps[1]; !near(p.RTT, 57) || !near(p.Loss, 0.19) || !math.IsNaN(p.Jitter) || p.Burst != 4 {
		t.Errorf("minute 1: %+v", p)
	}
	if p := ps[2]; !math.IsNaN(p.RTT) || !near(p.Loss, 1) || p.Burst != 30 {
		t.Errorf("minute 2 (leg 1 all lost): %+v", p)
	}
}

// ---- section 6: peak hours ----

func TestPeakHours(t *testing.T) {
	w := Window{Loc: shanghai, PeakStart: 20, PeakEnd: 23}
	for h, want := range map[int]bool{19: false, 20: true, 22: true, 23: false, 0: false} {
		if w.IsPeakHour(h) != want {
			t.Errorf("20–23 hour %d: %v", h, !want)
		}
	}
	wrap := Window{Loc: shanghai, PeakStart: 22, PeakEnd: 2}
	for h, want := range map[int]bool{21: false, 22: true, 23: true, 0: true, 1: true, 2: false, 12: false} {
		if wrap.IsPeakHour(h) != want {
			t.Errorf("22–2 hour %d: %v", h, !want)
		}
	}
	// 12:00 UTC is 20:00 in Shanghai: peak in the plan's zone.
	ts := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).Unix()
	if !w.IsPeak(ts) {
		t.Error("12:00 UTC should be peak in Asia/Shanghai")
	}
}

// ---- section 7: window statistics ----

func TestStats(t *testing.T) {
	var ps []Point
	for i := range 60 {
		p := Point{TS: int64(i * 60), RTT: float64(10 + i), Loss: 0, Jitter: 2, Burst: 0}
		if i < 6 {
			p.Loss, p.Burst = 0.1, 3 // six minutes with a 3-loss burst
		}
		ps = append(ps, p)
	}
	ps = append(ps, Point{TS: 3600, RTT: math.NaN(), Loss: 1, Jitter: math.NaN(), Burst: 30})
	st := computeStats(ps)
	if st.Minutes != 61 {
		t.Fatalf("minutes %d", st.Minutes)
	}
	sorted := make([]float64, 60)
	for i := range sorted {
		sorted[i] = float64(10 + i)
	}
	if !near(val(st.RTTP50), measure.Round3(measure.Percentile(sorted, 50))) || !near(val(st.RTTP95), measure.Round3(measure.Percentile(sorted, 95))) {
		t.Errorf("rtt p50 %v p95 %v", val(st.RTTP50), val(st.RTTP95))
	}
	if !near(val(st.Spike), measure.Round3(measure.Percentile(sorted, 95)-measure.Percentile(sorted, 50))) {
		t.Errorf("spike %v", val(st.Spike))
	}
	if !near(val(st.LossPct), measure.Round3(100*(0.6+1)/61)) {
		t.Errorf("loss %v", val(st.LossPct))
	}
	if !near(val(st.Jitter), 2) {
		t.Errorf("jitter %v", val(st.Jitter))
	}
	if !near(val(st.BurstPerHour), measure.Round3(7/(61.0/60))) {
		t.Errorf("burst per hour %v", val(st.BurstPerHour))
	}
	if empty := computeStats(nil); empty.Minutes != 0 || empty.RTTP50 != nil || empty.LossPct != nil {
		t.Errorf("empty stats %+v", empty)
	}
}

func TestDegradation(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	if d := degradation(Stats{Minutes: 60, RTTP50: f(60)}, Stats{Minutes: 600, RTTP50: f(50)}); !near(val(d), 20) {
		t.Errorf("degr %v", val(d))
	}
	if d := degradation(Stats{Minutes: 60, RTTP50: f(45)}, Stats{Minutes: 600, RTTP50: f(50)}); !near(val(d), 0) {
		t.Errorf("negative degr must be 0, got %v", val(d))
	}
	if d := degradation(Stats{Minutes: 10, RTTP50: f(60)}, Stats{Minutes: 600, RTTP50: f(50)}); d != nil {
		t.Error("too little peak data must give no degradation")
	}
}

// ---- section 9: scoring ----

func TestScoring(t *testing.T) {
	th := settings.Threshold{60, 250}
	for x, want := range map[float64]float64{40: 100, 60: 100, 155: 50, 250: 0, 300: 0} {
		if got := linearScore(x, th); !near(got, want) {
			t.Errorf("linear(%v) = %v want %v", x, got, want)
		}
	}
	lt := settings.Threshold{0.1, 5}
	if got := logScore(0.1, lt); !near(got, 100) {
		t.Errorf("log at good %v", got)
	}
	if got := logScore(5, lt); !near(got, 0) {
		t.Errorf("log at bad %v", got)
	}
	// geometric mean of good and bad scores 50
	if got := logScore(math.Sqrt(0.1*5), lt); !near(got, 50) {
		t.Errorf("log midpoint %v", got)
	}
	if got := logScore(0, lt); !near(got, 100) {
		t.Errorf("log at zero %v", got)
	}
	f := func(v float64) *float64 { return &v }
	sc := settings.Default().Score.Game
	perfect := Stats{RTTP50: f(30), Jitter: f(1), LossPct: f(0), Spike: f(2)}
	if s := sceneScore(sc, perfect, nil); val(s) != 100 {
		t.Errorf("perfect without degr %v", val(s))
	}
	// lat 155 → 50 (w .25), everything else perfect, degr unknown:
	// (0.25*50 + 0.20*100 + 0.30*100 + 0.10*100) / 0.85 = 85.29 → 85
	mid := Stats{RTTP50: f(155), Jitter: f(1), LossPct: f(0), Spike: f(2)}
	if s := sceneScore(sc, mid, nil); val(s) != 85 {
		t.Errorf("weighted score %v", val(s))
	}
	if s := sceneScore(sc, Stats{}, nil); s != nil {
		t.Error("no metrics must give no score")
	}
	for s, g := range map[float64]string{85: "优", 84: "良", 70: "良", 69: "中", 55: "中", 54: "差"} {
		if got := Grade(&s); got != g {
			t.Errorf("grade(%v) = %s want %s", s, got, g)
		}
	}
}

func TestSufficiency(t *testing.T) {
	cases := []struct {
		min, peak int
		want      string
	}{
		{1000, 200, SuffLow}, {1440, 59, SuffLow}, {1440, 100, SuffLow},
		{1440, 120, SuffBasic}, {4320, 300, SuffBasic}, {4320, 360, SuffEnough},
	}
	for _, c := range cases {
		if got := sufficiency(c.min, c.peak); got != c.want {
			t.Errorf("sufficiency(%d,%d) = %s want %s", c.min, c.peak, got, c.want)
		}
	}
}

// ---- section 5.1 and 8: leg selection and evidence ----

func TestLegSelection(t *testing.T) {
	f := newFake()
	e := engine(t, f, 1)
	from, to := e.W.From, e.W.To
	c := store.Candidate{ID: 10, Name: "c", Type: "nat", Location: "香港", Status: "watching", Targets: []store.Target{
		target(100, "10.0.0.1", "icmp", "both", "C"),  // C with many replies
		target(101, "10.0.0.2", "icmp", "both", "B"),  // B: preferred
		target(102, "10.0.0.3", "icmp", "entry", "B"), // B entry with fewer replies
		target(103, "10.0.0.4", "icmp", "exit", "B"),  // blocked from the landing
	}}
	f.put(pO, proto.TargetKey(100, "icmp"), from, to, steady(40, 1, 30, 30))
	f.put(pL, proto.TargetKey(100, "icmp"), from, to, steady(40, 1, 30, 30))
	f.put(pO, proto.TargetKey(101, "icmp"), from, to, steady(20, 1, 30, 29))
	f.put(pL, proto.TargetKey(101, "icmp"), from, to, steady(30, 1, 30, 29))
	f.put(pO, proto.TargetKey(102, "icmp"), from, to, steady(25, 1, 30, 10))
	f.put(pL, proto.TargetKey(103, "icmp"), from, to, steady(math.NaN(), math.NaN(), 30, 0))
	f.errs[seriesKey{pL, proto.TargetKey(103, "icmp")}] = "ICMP 不可用"
	d, err := e.own(c)
	if err != nil {
		t.Fatal(err)
	}
	if d.level != LevelB || d.mode != ModeLegs || len(d.sources) != 2 {
		t.Fatalf("own %+v", d)
	}
	if d.sources[0].TargetID != 101 || d.sources[1].TargetID != 101 {
		t.Errorf("B target with most replies should win: %+v", d.sources)
	}
	if !near(d.e2e[0].RTT, 50) {
		t.Errorf("e2e rtt %v", d.e2e[0].RTT)
	}
	if len(d.warnings) != 1 || !strings.Contains(d.warnings[0], "10.0.0.4") || !strings.Contains(d.warnings[0], "ICMP 不可用") {
		t.Errorf("blocked target warning %v", d.warnings)
	}

	// Without the B target, the C target is used and the level is C.
	c.Targets[1].Enabled = false
	c.Targets[2].Enabled = false
	d, _ = e.own(c)
	if d.level != LevelC || d.sources[0].TargetID != 100 {
		t.Errorf("C fallback %+v", d)
	}

	// Mixed levels: leg 1 from B (entry), leg 2 from C → level C.
	c.Targets[2].Enabled = true
	d, _ = e.own(c)
	if d.level != LevelC || d.sources[0].TargetID != 102 || d.sources[1].TargetID != 100 {
		t.Errorf("mixed %+v", d.sources)
	}

	// Only an entry target: leg 2 is missing.
	only := store.Candidate{ID: 11, Type: "vps", Targets: []store.Target{target(102, "10.0.0.3", "icmp", "entry", "B")}}
	d, _ = e.own(only)
	if d.level != "" || !strings.Contains(d.reason, "第二段") {
		t.Errorf("missing leg 2: %+v", d)
	}
	none := store.Candidate{ID: 12, Type: "vps"}
	if d, _ = e.own(none); d.reason != "没有测试点" {
		t.Errorf("no targets: %q", d.reason)
	}
}

func TestPrivateLine(t *testing.T) {
	f := newFake()
	e := engine(t, f, 1)
	from, to := e.W.From, e.W.To
	c := store.Candidate{ID: 20, Type: "private_line", PrivateLatencyMs: 8, Targets: []store.Target{
		target(200, "1.0.0.1", "icmp", "entry", "B"),
		target(201, "2.0.0.1", "icmp", "exit", "B"),
	}}
	f.put(pO, proto.TargetKey(200, "icmp"), from, to, steady(10, 1, 30, 30))
	f.put(pL, proto.TargetKey(201, "icmp"), from, to, steady(5, 1, 30, 30))
	d, _ := e.own(c)
	if d.level != LevelB || !near(d.e2e[0].RTT, 23) {
		t.Fatalf("private line: level %s rtt %v", d.level, d.e2e[0].RTT)
	}
	// No exit target: leg 2 uses the landing's measurement of a "both"
	// target and the level drops from B to C.
	c2 := store.Candidate{ID: 21, Type: "private_line", PrivateLatencyMs: 8, Targets: []store.Target{
		target(210, "1.0.0.2", "icmp", "both", "B"),
	}}
	f.put(pO, proto.TargetKey(210, "icmp"), from, to, steady(10, 1, 30, 30))
	f.put(pL, proto.TargetKey(210, "icmp"), from, to, steady(40, 1, 30, 30))
	d, _ = e.own(c2)
	if d.level != LevelC || !near(d.e2e[0].RTT, 58) {
		t.Fatalf("private line fallback: level %s rtt %v", d.level, d.e2e[0].RTT)
	}
	found := false
	for _, w := range d.warnings {
		found = found || strings.Contains(w, "降一级")
	}
	if !found {
		t.Errorf("missing downgrade warning: %v", d.warnings)
	}
	// Missing nominal latency is flagged.
	c.PrivateLatencyMs = 0
	d, _ = e.own(c)
	if !strings.Contains(strings.Join(d.warnings, "|"), "标称延迟") {
		t.Errorf("missing nominal latency warning: %v", d.warnings)
	}
}

func TestLevelA(t *testing.T) {
	f := newFake()
	e := engine(t, f, 1)
	to := e.W.To
	c := store.Candidate{ID: 30, Type: "nat", RelayProbeID: i64(pR), Targets: []store.Target{target(300, "3.0.0.1", "icmp", "both", "B")}}
	f.put(pO, proto.TargetKey(300, "icmp"), e.W.From, to, steady(20, 1, 30, 30))
	f.put(pL, proto.TargetKey(300, "icmp"), e.W.From, to, steady(30, 1, 30, 30))
	// Only 5 minutes of p2p data: not enough for A.
	f.put(pO, proto.P2PKey(pO, pR), to-300, to, steady(22, 1, 60, 60))
	f.put(pR, proto.P2PKey(pR, pL), to-300, to, steady(33, 1, 60, 60))
	d, _ := e.own(c)
	if d.level != LevelB || !strings.Contains(strings.Join(d.warnings, "|"), "不足 10 分钟") {
		t.Fatalf("A with too little data: %+v", d)
	}
	// 20 minutes of p2p data: A, combined from the two legs.
	f.data = map[seriesKey][]Minute{}
	f.put(pO, proto.P2PKey(pO, pR), to-1200, to, steady(22, 1, 60, 60))
	f.put(pR, proto.P2PKey(pR, pL), to-1200, to, steady(33, 1, 60, 60))
	d, _ = e.own(c)
	if d.level != LevelA || d.mode != ModeLegs || len(d.e2e) != 20 || !near(d.e2e[0].RTT, 55) {
		t.Fatalf("A from p2p: level %s mode %s n %d", d.level, d.mode, len(d.e2e))
	}
	// With a forwarding port, the measured end-to-end path is used.
	c.ForwardHost, c.ForwardPort = "3.0.0.1", 30000
	f.put(pO, proto.FwdKey(30), to-1200, to, steady(61, 2, 60, 57))
	d, _ = e.own(c)
	if d.level != LevelA || d.mode != ModeForward || !near(d.e2e[0].RTT, 61) || !near(d.e2e[0].Loss, 0.05) {
		t.Fatalf("A from fwd: %+v", d)
	}
	if len(d.leg1) != 20 || len(d.leg2) != 20 {
		t.Errorf("legs kept for diagnosis: %d %d", len(d.leg1), len(d.leg2))
	}
	// A forwarding port that never answers is reported and p2p is used.
	f.data[seriesKey{pO, proto.FwdKey(30)}] = nil
	f.put(pO, proto.FwdKey(30), to-1200, to, steady(math.NaN(), math.NaN(), 60, 0))
	d, _ = e.own(c)
	if d.mode != ModeLegs || !strings.Contains(strings.Join(d.warnings, "|"), "转发") {
		t.Fatalf("dead forward port: %+v", d)
	}
	// A relay whose echo port is closed is reported.
	f.data = map[seriesKey][]Minute{}
	f.put(pO, proto.TargetKey(300, "icmp"), e.W.From, to, steady(20, 1, 30, 30))
	f.put(pL, proto.TargetKey(300, "icmp"), e.W.From, to, steady(30, 1, 30, 30))
	f.put(pO, proto.P2PKey(pO, pR), to-1200, to, steady(math.NaN(), math.NaN(), 60, 0))
	c.ForwardHost, c.ForwardPort = "", 0
	d, _ = e.own(c)
	if d.level != LevelB || !strings.Contains(strings.Join(d.warnings, "|"), "回显端口") {
		t.Fatalf("closed relay port: %+v", d)
	}
}

// ---- full plan evaluation, D level, ranking and recommendations ----

// putPath writes a candidate's two legs over the whole window with peak
// minutes (20–23 Shanghai) slower by peakExtra.
func putPath(f *fakeFetcher, e *Engine, tid int64, leg1, leg2, peakExtra float64, lossPeak int) {
	gen := func(base float64) func(int64) Minute {
		return func(ts int64) Minute {
			if e.W.IsPeak(ts) {
				return Minute{Sent: 30, Recv: 30 - lossPeak, P50: base + peakExtra/2, Jitter: 2}
			}
			return Minute{Sent: 30, Recv: 30, P50: base, Jitter: 1}
		}
	}
	f.put(pO, proto.TargetKey(tid, "icmp"), e.W.From, e.W.To, gen(leg1))
	f.put(pL, proto.TargetKey(tid, "icmp"), e.W.From, e.W.To, gen(leg2))
}

func TestEvaluatePlan(t *testing.T) {
	f := newFake()
	e := engine(t, f, 3)
	pid := i64(7)
	cands := []store.Candidate{
		{ID: 1, Name: "好线", ProviderID: pid, ProviderName: "甲", Type: "optimized", Location: "香港", RouteType: "CN2 GIA", Status: "watching",
			Targets: []store.Target{target(1, "1.1.1.1", "icmp", "both", "B")}},
		{ID: 2, Name: "晚高峰差", ProviderName: "乙", Type: "vps", Location: "东京", RouteType: "普通", Status: "watching",
			Targets: []store.Target{target(2, "2.2.2.2", "icmp", "both", "B")}},
		{ID: 3, Name: "没测试点", ProviderID: pid, ProviderName: "甲", Type: "nat", Location: " 香港 ", RouteType: "cn2 gia", Status: "watching"},
		{ID: 4, Name: "孤儿", ProviderName: "丙", Type: "nat", Location: "新加坡", Status: "watching"},
		{ID: 5, Name: "参考点", Type: "reference", Location: "东京", RouteType: "普通", Status: "watching",
			Targets: []store.Target{target(5, "5.5.5.5", "icmp", "both", "C")}},
		{ID: 6, Name: "已淘汰", ProviderName: "乙", Type: "vps", Location: "首尔", Status: "rejected",
			Targets: []store.Target{target(6, "6.6.6.6", "icmp", "both", "B")}},
	}
	putPath(f, e, 1, 20, 25, 4, 0)  // ~45 ms, mild peak
	putPath(f, e, 2, 40, 60, 80, 3) // ~100 ms, bad peak with 10% loss
	putPath(f, e, 5, 38, 55, 10, 0)
	putPath(f, e, 6, 30, 30, 0, 0)
	pr, err := e.Evaluate(cands, 3, now)
	if err != nil {
		t.Fatal(err)
	}
	r1, r2, r3, r4 := pr.Find(1), pr.Find(2), pr.Find(3), pr.Find(4)
	if r1.Level != LevelB || !r1.HasEstimate || r1.Days != 4 || r1.Minutes != 3*1440 {
		t.Fatalf("r1 level %s days %d minutes %d", r1.Level, r1.Days, r1.Minutes)
	}
	if r1.PeakMinutes != 3*180 || r1.ScoredOn != "peak" || r1.Sufficiency != SuffEnough {
		t.Errorf("r1 peak %d scored on %s sufficiency %s", r1.PeakMinutes, r1.ScoredOn, r1.Sufficiency)
	}
	if !near(val(r1.Offpeak.RTTP50), 45) || !near(val(r1.Peak.RTTP50), 49) || !near(val(r1.DegrPct), measure.Round3(100*(49.0/45-1))) {
		t.Errorf("r1 stats peak %v off %v degr %v", val(r1.Peak.RTTP50), val(r1.Offpeak.RTTP50), val(r1.DegrPct))
	}
	if val(r1.ScoreGame) <= val(r2.ScoreGame) || r2.GradeGame != "差" {
		t.Errorf("scores: good %v bad %v (%s)", val(r1.ScoreGame), val(r2.ScoreGame), r2.GradeGame)
	}
	// Peak loss: 1 − (1 − 0.1)² = 19%.
	if !near(val(r2.Peak.LossPct), 19) || !near(val(r2.Offpeak.LossPct), 0) {
		t.Errorf("r2 loss peak %v off %v", val(r2.Peak.LossPct), val(r2.Offpeak.LossPct))
	}
	// D: borrows from the same location and route type (case and spaces ignored).
	if r3.Level != LevelD || r3.Peers != 1 || r3.PeerIDs[0] != 1 || val(r3.ScoreGame) != val(r1.ScoreGame) || r3.Mode != ModePeers {
		t.Errorf("r3 D level %+v", r3)
	}
	if r4.Level != LevelE || r4.HasEstimate {
		t.Errorf("r4 E level %+v", r4)
	}

	rk := pr.Rank("game")
	if len(rk.Items) != 2 || rk.Items[0].CandidateID != 1 || rk.Items[1].CandidateID != 2 {
		t.Errorf("ranking items %v", ids(rk.Items))
	}
	if len(rk.Pending) != 2 || rk.Pending[0].CandidateID != 3 || rk.Pending[1].CandidateID != 4 {
		t.Errorf("pending %v", ids(rk.Pending))
	}
	if len(rk.References) != 1 || len(rk.Rejected) != 1 {
		t.Errorf("references %v rejected %v", ids(rk.References), ids(rk.Rejected))
	}

	rec := pr.Recommend("game")
	if len(rec.Locations) != 2 || rec.Locations[0].Location != "香港" || rec.Locations[0].Count != 2 || rec.Locations[0].BestGame.CandidateID != 1 {
		t.Fatalf("locations %+v", rec.Locations)
	}
	tokyo := rec.Locations[1]
	if tokyo.Location != "东京" || tokyo.Count != 2 || tokyo.BestLevel != LevelB || tokyo.BestGame.CandidateID != 5 {
		t.Errorf("tokyo %+v (reference point counts for locations)", tokyo)
	}
	if len(rec.Providers) != 3 || rec.Providers[0].Provider != "甲" || rec.Providers[0].Count != 2 || rec.Providers[0].BestGame.CandidateID != 1 {
		t.Errorf("providers %+v", rec.Providers)
	}
	for _, p := range rec.Providers {
		if p.Provider == "" {
			t.Error("reference point must not appear in the provider summary")
		}
		if p.Provider == "丙" && (p.BestGame != nil || p.Rated != 0) {
			t.Errorf("provider without rated candidates %+v", p)
		}
	}

	det, err := e.Detail(cands[0], *r1)
	if err != nil {
		t.Fatal(err)
	}
	if len(det.Legs) != 2 || det.Legs[0].Leg != 1 || !near(val(det.Legs[0].Offpeak.RTTP50), 20) || len(det.Hourly) != 24 {
		t.Errorf("detail legs %+v", det.Legs)
	}
	if !det.Hourly[21].Peak || det.Hourly[12].Peak || !near(val(det.Hourly[21].RTTP50), 49) || !near(val(det.Hourly[12].RTTP50), 45) {
		t.Errorf("hourly %+v %+v", det.Hourly[21], det.Hourly[12])
	}
	if det.Series.Step != 300 || len(det.Series.TS) != len(det.Series.RTT) || len(det.Series.TS) > MaxChartPoints {
		t.Errorf("series step %d len %d", det.Series.Step, len(det.Series.TS))
	}
}

func ids(rs []Result) []int64 {
	var out []int64
	for _, r := range rs {
		out = append(out, r.CandidateID)
	}
	return out
}

func TestScoreWithoutPeak(t *testing.T) {
	f := newFake()
	e := engine(t, f, 1)
	c := store.Candidate{ID: 1, Type: "vps", Targets: []store.Target{target(1, "1.1.1.1", "icmp", "both", "B")}}
	// Data only for the last two hours (10:00–12:00 Shanghai, no peak yet).
	f.put(pO, proto.TargetKey(1, "icmp"), e.W.To-7200, e.W.To, steady(20, 1, 30, 30))
	f.put(pL, proto.TargetKey(1, "icmp"), e.W.To-7200, e.W.To, steady(20, 1, 30, 30))
	pr, _ := e.Evaluate([]store.Candidate{c}, 1, now)
	r := pr.Results[0]
	if r.ScoredOn != "all" || r.DegrPct != nil || r.Sufficiency != SuffLow || r.ScoreGame == nil {
		t.Fatalf("no-peak result %+v", r)
	}
	if !strings.Contains(strings.Join(r.Warnings, "|"), "晚高峰") {
		t.Errorf("warnings %v", r.Warnings)
	}
}

func TestDownsampleSteps(t *testing.T) {
	for days, want := range map[int]int64{1: 60, 3: 300, 7: 300, 14: 600, 30: 1800} {
		w := NewWindow(days, now, shanghai, 20, 23)
		if got := stepFor(w.From, w.To, MaxChartPoints); got != want {
			t.Errorf("%d days: step %d want %d", days, got, want)
		}
	}
	w := Window{From: 0, To: 600, Loc: time.UTC}
	ps := []Point{{TS: 0, RTT: 10, Loss: 0, Jitter: 1}, {TS: 60, RTT: 30, Loss: 0.5, Jitter: 3}, {TS: 120, RTT: math.NaN(), Loss: 1, Jitter: math.NaN()}}
	s := downsample(w, ps, nil, nil, 5)
	if s.Step != 120 || len(s.TS) != 5 || val(s.RTT[0]) != 20 || val(s.LossPct[0]) != 25 || val(s.LossPct[1]) != 100 || s.RTT[1] != nil || s.RTT[2] != nil {
		t.Errorf("downsample %+v rtt0 %v", s, val(s.RTT[0]))
	}
}

func TestJudgeBurst(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	a := settings.Default().Acceptance
	ok := measure.BurstResult{Sent: 3000, Recv: 2990, LossPct: 0.33, MaxBurst: 2, RTTP50: f(50), RTTP95: f(60)}
	if v := JudgeBurst(ok, a); !v.Pass || len(v.Reasons) != 0 {
		t.Errorf("should pass: %+v", v)
	}
	bad := measure.BurstResult{Sent: 3000, Recv: 2900, LossPct: 3.3, MaxBurst: 7, RTTP50: f(50), RTTP95: f(95)}
	if v := JudgeBurst(bad, a); v.Pass || len(v.Reasons) != 3 {
		t.Errorf("should fail three ways: %+v", v)
	}
	if v := JudgeBurst(measure.BurstResult{Sent: 100}, a); v.Pass {
		t.Error("no replies must fail")
	}
}
