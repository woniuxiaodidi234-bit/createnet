package measure

import (
	"context"
	"math"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/netsim"
)

func near(a, b, eps float64) bool { return math.Abs(a-b) <= eps }

func TestPercentile(t *testing.T) {
	s := []float64{1, 2, 3, 4, 5}
	if v := Percentile(s, 50); v != 3 {
		t.Fatalf("p50=%v", v)
	}
	if v := Percentile(s, 95); !near(v, 4.8, 1e-9) {
		t.Fatalf("p95=%v", v)
	}
	if v := Percentile(s, 0); v != 1 {
		t.Fatalf("p0=%v", v)
	}
	if v := Percentile(s, 100); v != 5 {
		t.Fatalf("p100=%v", v)
	}
	if !math.IsNaN(Percentile(nil, 50)) {
		t.Fatal("empty should be NaN")
	}
	if v := Median([]float64{5, 1, 3, 2}); v != 2.5 {
		t.Fatalf("median=%v", v)
	}
}

func TestJitterAndRuns(t *testing.T) {
	if v := MeanAbsDiff([]float64{10, 12, 11, 15}); !near(v, (2+1+4)/3.0, 1e-9) {
		t.Fatalf("jitter=%v", v)
	}
	if !math.IsNaN(MeanAbsDiff([]float64{1})) {
		t.Fatal("single value jitter should be NaN")
	}
	oks := []bool{true, false, false, true, false, false, false, true, false}
	longest, runs := LossRuns(oks, 3)
	if longest != 3 || runs != 1 {
		t.Fatalf("longest=%d runs=%d", longest, runs)
	}
	longest, runs = LossRuns(oks, 1)
	if longest != 3 || runs != 3 {
		t.Fatalf("longest=%d runs=%d", longest, runs)
	}
}

func TestSummarize(t *testing.T) {
	s := Summarize("x", "icmp", []float64{10, math.NaN(), 20, 30})
	if s.Sent != 4 || s.Recv != 3 || s.LossPct != 25 {
		t.Fatalf("bad summary %+v", s)
	}
	if *s.P50 != 20 || *s.Jitter != 10 {
		t.Fatalf("bad stats p50=%v jitter=%v", *s.P50, *s.Jitter)
	}
}

func TestEchoPacketRoundTrip(t *testing.T) {
	auth := DeriveAuth("k1")
	p := EchoPacket{Type: echoTypeReply, Session: 0x1122334455667788, Seq: 42, SendNs: 123456789, RecvNs: 987654321, Count: 7}
	b := make([]byte, 100)
	p.MarshalHeader(b, auth)
	q, ok := ParseEcho(b, auth)
	if !ok || q != p {
		t.Fatalf("round trip failed: %+v ok=%v", q, ok)
	}
	if _, ok := ParseEcho(b, DeriveAuth("k2")); ok {
		t.Fatal("wrong key accepted")
	}
	if _, ok := ParseEcho(b[:40], auth); ok {
		t.Fatal("short packet accepted")
	}
}

func startResponder(t *testing.T, key string) *Responder {
	t.Helper()
	r, err := ListenResponder("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.SetMeshKey(key)
	t.Cleanup(func() { r.Close() })
	return r
}

func TestUDPPingLoopback(t *testing.T) {
	r := startResponder(t, "mesh")
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(r.Port()))
	rtts, err := UDPPingSeries(context.Background(), addr, DeriveAuth("mesh"), 5, 20*time.Millisecond, time.Second, 64)
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range rtts {
		if math.IsNaN(v) || v > 100 {
			t.Fatalf("probe %d rtt=%v", i, v)
		}
	}
	// Wrong key: every probe is dropped by the responder.
	rtts, _ = UDPPingSeries(context.Background(), addr, DeriveAuth("other"), 3, 10*time.Millisecond, 200*time.Millisecond, 64)
	for _, v := range rtts {
		if !math.IsNaN(v) {
			t.Fatal("responder answered a request with a wrong key")
		}
	}
}

func TestUDPBurstDirectionalLoss(t *testing.T) {
	r := startResponder(t, "mesh")
	upstream := net.JoinHostPort("127.0.0.1", strconv.Itoa(r.Port()))
	relay, err := netsim.NewUDPRelay(upstream,
		netsim.Impairment{Loss: 0.10, Delay: 5 * time.Millisecond},
		netsim.Impairment{Loss: 0.05, Delay: 5 * time.Millisecond, Jitter: 2 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	res, err := UDPBurst(context.Background(), relay.Addr(), DeriveAuth("mesh"), BurstOptions{Rate: 400, Duration: 5 * time.Second, Size: 100, Timeout: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	// Expected: up ≈ 10%, down ≈ 0.9*5% = 4.5% of sent, total ≈ 14.5%.
	t.Logf("sent=%d recv=%d loss=%.2f%% up=%.2f%% down=%.2f%% p50=%v jitter=%v up_jit=%v down_jit=%v",
		res.Sent, res.Recv, res.LossPct, res.UpLossPct, res.DownLossPct, *res.RTTP50, *res.Jitter, *res.UpJitter, *res.DownJitter)
	if res.Sent < 1900 {
		t.Fatalf("sent too few: %d", res.Sent)
	}
	if !near(res.UpLossPct, 10, 2) {
		t.Fatalf("up loss %.2f%% not within 10±2%%", res.UpLossPct)
	}
	if !near(res.DownLossPct, 4.5, 2) {
		t.Fatalf("down loss %.2f%% not within 4.5±2%%", res.DownLossPct)
	}
	if *res.RTTP50 < 9 || *res.RTTP50 > 30 {
		t.Fatalf("p50 %.2fms, expected ≈11ms", *res.RTTP50)
	}
	// Only the downstream direction has jitter.
	if *res.DownJitter <= *res.UpJitter {
		t.Fatalf("down jitter %.3f should exceed up jitter %.3f", *res.DownJitter, *res.UpJitter)
	}
	if res.MaxBurst < 1 || len(res.PerSec) < 5 {
		t.Fatalf("unexpected burst stats: max=%d secs=%d", res.MaxBurst, len(res.PerSec))
	}
}

func TestBandwidthLoopback(t *testing.T) {
	r := startResponder(t, "mesh")
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(r.Port()))
	for _, mode := range []string{"upload", "download"} {
		res, err := BandwidthTest(context.Background(), addr, DeriveAuth("mesh"), mode, 2*time.Second, 2)
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		t.Logf("%s: %.1f Mbps, per-sec %v", mode, res.Mbps, res.PerSecMbps)
		if res.Mbps < 50 || len(res.PerSecMbps) != 2 {
			t.Fatalf("%s: implausible result %+v", mode, res)
		}
	}
	if _, err := BandwidthTest(context.Background(), addr, DeriveAuth("bad"), "upload", time.Second, 1); err == nil {
		t.Fatal("wrong key accepted")
	}
}

func TestTCPPing(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	rtt, err := TCPPing(context.Background(), ln.Addr().String(), time.Second)
	if err != nil || rtt <= 0 || rtt > 100*time.Millisecond {
		t.Fatalf("rtt=%v err=%v", rtt, err)
	}
	addr := ln.Addr().String()
	ln.Close()
	_, err = TCPPing(context.Background(), addr, time.Second)
	if err != ErrRefused {
		t.Fatalf("expected refused, got %v", err)
	}
}

func TestICMPLoopback(t *testing.T) {
	p := NewICMPPinger()
	defer p.Close()
	rtts, err := PingSeries(context.Background(), p, net.IPv4(127, 0, 0, 1), 3, 20*time.Millisecond, time.Second, 56)
	if err == ErrICMPUnavailable {
		t.Skip("ICMP not permitted in this environment")
	}
	for i, v := range rtts {
		if math.IsNaN(v) {
			t.Fatalf("probe %d lost (mode=%s err=%v)", i, p.Mode(), err)
		}
	}
	t.Logf("mode=%s rtts=%v", p.Mode(), rtts)
}

func TestTracerouteLoopback(t *testing.T) {
	res, err := Traceroute(context.Background(), "127.0.0.1", TraceOptions{Wait: time.Second})
	if err == ErrTraceUnavailable {
		t.Skip("raw sockets not permitted")
	}
	if err != nil {
		t.Fatal(err)
	}
	if !res.Reached || len(res.Hops) != 1 || res.Hops[0].IP != "127.0.0.1" {
		t.Fatalf("unexpected trace %+v", res)
	}
}

func TestBuildHops(t *testing.T) {
	ip := net.IPv4(9, 9, 9, 9)
	ms := time.Millisecond
	ans := []traceAnswer{
		{ttl: 1, from: net.IPv4(192, 168, 1, 1), rtt: 1 * ms},
		{ttl: 1, from: net.IPv4(192, 168, 1, 1), rtt: 3 * ms},
		{ttl: 3, from: net.IPv4(10, 0, 0, 1), rtt: 9 * ms},
		{ttl: 4, from: ip, rtt: 20 * ms, reached: true},
		{ttl: 5, from: ip, rtt: 20 * ms, reached: true},
	}
	res := buildHops(ip, ans, 30, 2)
	if !res.Reached || len(res.Hops) != 4 {
		t.Fatalf("bad hops %+v", res)
	}
	if res.Hops[0].Loss != 0 || *res.Hops[0].RTT != 2 || res.Hops[1].IP != "" || res.Hops[1].Loss != 1 || res.Hops[2].Loss != 0.5 {
		t.Fatalf("bad hop stats %+v", res.Hops)
	}
	if sig := RouteSignature(res.Hops); sig != "192.168.1.1>*>10.0.0.1>9.9.9.9" {
		t.Fatalf("sig=%s", sig)
	}
}
