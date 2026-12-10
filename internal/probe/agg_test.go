package probe

import (
	"math"
	"testing"
	"time"
)

func TestAggregator(t *testing.T) {
	base := time.Unix(1765267200, 0) // a minute boundary
	a := newAggregator("tgt:1:icmp", 2*time.Second)
	add := func(sec float64, ok bool, rtt float64) {
		a.add(sample{sentAt: base.Add(time.Duration(sec * float64(time.Second))), ok: ok, rtt: rtt})
	}
	// Added out of order on purpose: statistics follow the send order.
	add(3, false, 0)
	add(1, true, 10)
	add(2, true, 12)
	add(4, false, 0)
	add(5, true, 11)
	add(61, true, 20) // next minute
	if got := a.collect(base.Add(62*time.Second), false); len(got) != 0 {
		t.Fatalf("minute closed too early: %+v", got)
	}
	got := a.collect(base.Add(63*time.Second), false)
	if len(got) != 1 {
		t.Fatalf("want 1 closed minute, got %d", len(got))
	}
	r := got[0]
	if r.TS != base.Unix() || r.Sent != 5 || r.Recv != 3 || r.Burst != 2 {
		t.Fatalf("round %+v", r)
	}
	if *r.P50 != 11 || *r.Min != 10 || *r.Max != 12 || math.Abs(*r.Jitter-1.5) > 1e-9 {
		t.Fatalf("rtt stats p50=%v min=%v max=%v jitter=%v", *r.P50, *r.Min, *r.Max, *r.Jitter)
	}
	if r.UpLost != nil || r.UpJitter != nil {
		t.Fatal("non-UDP round must not carry directional fields")
	}
	rest := a.collect(base.Add(70*time.Second), true)
	if len(rest) != 1 || rest[0].TS != base.Unix()+60 || rest[0].Sent != 1 {
		t.Fatalf("forced collect %+v", rest)
	}
}

func TestAggregatorUDP(t *testing.T) {
	base := time.Unix(1765267200, 0)
	a := newAggregator("p2p:1:2:udp", time.Second)
	nan := math.NaN()
	a.add(sample{sentAt: base, ok: true, rtt: 30, udp: true, upIPDV: nan, downIPDV: nan})
	a.add(sample{sentAt: base.Add(time.Second), ok: false, udp: true})
	a.add(sample{sentAt: base.Add(2 * time.Second), ok: false, udp: true})
	// This reply reveals that one of the two lost requests never arrived.
	a.add(sample{sentAt: base.Add(3 * time.Second), ok: true, rtt: 32, udp: true, upLost: 1, upIPDV: 2, downIPDV: 1})
	r := a.collect(base.Add(time.Hour), false)[0]
	if r.Sent != 4 || r.Recv != 2 || *r.UpLost != 1 || *r.DownLost != 1 || *r.UpJitter != 2 || *r.DownJitter != 1 {
		t.Fatalf("udp round %+v up=%v down=%v", r, *r.UpLost, *r.DownLost)
	}
	// All lost: no RTT statistics, all loss attributed as unknown direction (down).
	b := newAggregator("p2p:1:2:udp", time.Second)
	b.add(sample{sentAt: base, ok: false, udp: true})
	r = b.collect(base.Add(time.Hour), false)[0]
	if r.Recv != 0 || r.P50 != nil || r.Jitter != nil || *r.UpLost != 0 || *r.DownLost != 1 {
		t.Fatalf("all-lost round %+v", r)
	}
}
