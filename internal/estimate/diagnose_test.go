package estimate

import (
	"strings"
	"testing"

	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/settings"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

// monitorFixture builds n B-level candidates whose legs are steady for a
// day; bad1/bad2 degrade leg 1/leg 2 of the listed candidates during the
// last 15 minutes.
func monitorFixture(t *testing.T, n int, bad1, bad2 map[int64]Minute) (*Engine, []store.Candidate) {
	t.Helper()
	f := newFake()
	e, err := MonitorEngine(f, testPlan(), now)
	if err != nil {
		t.Fatal(err)
	}
	badFrom := e.W.To - 15*60
	var cands []store.Candidate
	for i := int64(1); i <= int64(n); i++ {
		cands = append(cands, store.Candidate{ID: i, Name: "c", Type: "vps", Status: "active",
			Targets: []store.Target{target(i, "1.1.1.1", "icmp", "both", "B")}})
		for probe, base := range map[int64]float64{pO: 20, pL: 30} {
			bad := bad1
			if probe == pL {
				bad = bad2
			}
			f.put(probe, proto.TargetKey(i, "icmp"), e.W.From, e.W.To, func(ts int64) Minute {
				if m, ok := bad[i]; ok && ts >= badFrom {
					return m
				}
				return Minute{Sent: 30, Recv: 30, P50: base, Jitter: 1}
			})
		}
	}
	return e, cands
}

func healthAll(t *testing.T, e *Engine, cands []store.Candidate) []Health {
	t.Helper()
	var hs []Health
	for _, c := range cands {
		h, err := e.Health(c, now, 5)
		if err != nil {
			t.Fatal(err)
		}
		hs = append(hs, h)
	}
	return hs
}

func TestDiagnoseShared(t *testing.T) {
	alert := settings.Default().Alert
	slow := Minute{Sent: 30, Recv: 30, P50: 60, Jitter: 1}
	// Leg 1 of every candidate got slow: the local network.
	e, cands := monitorFixture(t, 3, map[int64]Minute{1: slow, 2: slow, 3: slow}, nil)
	hs := healthAll(t, e, cands)
	ab, why := Abnormal(hs[0], alert)
	if !ab || !strings.Contains(strings.Join(why, "|"), "基线") {
		t.Fatalf("slow path not abnormal: %v %+v", why, hs[0].E2E)
	}
	if d := Diagnose(hs[0], hs); d.Segment != SegLocal {
		t.Errorf("want local, got %+v", d)
	}
	// Leg 2 of every candidate lost packets: the landing network.
	lossy := Minute{Sent: 30, Recv: 27, P50: 30, Jitter: 1}
	e, cands = monitorFixture(t, 3, nil, map[int64]Minute{1: lossy, 2: lossy, 3: lossy})
	hs = healthAll(t, e, cands)
	if ab, _ := Abnormal(hs[1], alert); !ab {
		t.Fatalf("10%% loss not abnormal: %+v", hs[1].E2E)
	}
	if d := Diagnose(hs[1], hs); d.Segment != SegLanding {
		t.Errorf("want landing, got %+v", d)
	}
	// Only one candidate's exit got worse: that relay's second leg.
	e, cands = monitorFixture(t, 3, nil, map[int64]Minute{2: lossy})
	hs = healthAll(t, e, cands)
	if ab, _ := Abnormal(hs[0], alert); ab {
		t.Errorf("healthy candidate flagged: %+v", hs[0].E2E)
	}
	if d := Diagnose(hs[1], hs); d.Segment != SegLeg2 {
		t.Errorf("want leg2, got %+v", d)
	}
	// One candidate alone cannot blame the local network.
	e, cands = monitorFixture(t, 1, map[int64]Minute{1: slow}, nil)
	hs = healthAll(t, e, cands)
	if d := Diagnose(hs[0], hs); d.Segment != SegLeg1 {
		t.Errorf("single candidate: want leg1, got %+v", d)
	}
}

func TestDiagnoseForwardAndSilence(t *testing.T) {
	alert := settings.Default().Alert
	f := newFake()
	e, err := MonitorEngine(f, testPlan(), now)
	if err != nil {
		t.Fatal(err)
	}
	c := store.Candidate{ID: 9, Type: "nat", Status: "active", RelayProbeID: i64(pR), ForwardHost: "9.9.9.9", ForwardPort: 30000}
	badFrom := e.W.To - 15*60
	f.put(pO, proto.P2PKey(pO, pR), e.W.From, e.W.To, steady(20, 1, 60, 60))
	f.put(pR, proto.P2PKey(pR, pL), e.W.From, e.W.To, steady(30, 1, 60, 60))
	f.put(pO, proto.FwdKey(9), e.W.From, e.W.To, func(ts int64) Minute {
		if ts >= badFrom {
			return Minute{Sent: 60, Recv: 54, P50: 51, Jitter: 1}
		}
		return Minute{Sent: 60, Recv: 60, P50: 51, Jitter: 1}
	})
	h, err := e.Health(c, now, 5)
	if err != nil {
		t.Fatal(err)
	}
	if h.Mode != ModeForward || h.Combined == nil {
		t.Fatalf("health %+v", h)
	}
	if ab, _ := Abnormal(h, alert); !ab {
		t.Fatalf("forward loss not abnormal: %+v", h.E2E)
	}
	if d := Diagnose(h, []Health{h}); d.Segment != SegForward {
		t.Errorf("want forward, got %+v", d)
	}

	// Data stops 10 minutes ago: silence alert.
	g := newFake()
	e2, _ := MonitorEngine(g, testPlan(), now)
	cand := store.Candidate{ID: 1, Type: "vps", Targets: []store.Target{target(1, "1.1.1.1", "icmp", "both", "B")}}
	g.put(pO, proto.TargetKey(1, "icmp"), e2.W.From, e2.W.To-600, steady(20, 1, 30, 30))
	g.put(pL, proto.TargetKey(1, "icmp"), e2.W.From, e2.W.To-600, steady(30, 1, 30, 30))
	h, _ = e2.Health(cand, now, 5)
	ab, why := Abnormal(h, alert)
	if !ab || h.Silent < 3 || !strings.Contains(strings.Join(why, "|"), "没有数据") {
		t.Errorf("silence: abnormal %v silent %d why %v", ab, h.Silent, why)
	}
	// No data at all: nothing to alert about.
	h, _ = e2.Health(store.Candidate{ID: 2, Type: "vps"}, now, 5)
	if ab, _ := Abnormal(h, alert); ab || h.HasData {
		t.Error("candidate without data must not alert")
	}
}
