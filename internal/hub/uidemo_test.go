package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

// TestUIDemo serves the web UI from ../../web with generated demo data, for
// looking at the pages in a browser. It is skipped unless NETTEST_UI_DEMO
// names a listen address:
//
//	NETTEST_UI_DEMO=127.0.0.1:19480 go test ./internal/hub -run TestUIDemo -v -timeout 0
//
// The admin token is printed and, with NETTEST_UI_DEMO_TOKEN=<file>, also
// written to that file. NETTEST_UI_DEMO_MINUTES limits how long it serves
// (default 60). Every number here is made up: this exists only so that the
// charts and tables can be checked without days of real measurements.
func TestUIDemo(t *testing.T) {
	addr := os.Getenv("NETTEST_UI_DEMO")
	if addr == "" {
		t.Skip("set NETTEST_UI_DEMO=127.0.0.1:19480 to serve the demo UI")
	}
	mins, _ := strconv.Atoi(os.Getenv("NETTEST_UI_DEMO_MINUTES"))
	if mins <= 0 {
		mins = 60
	}
	h, err := New(Options{DataDir: t.TempDir(), TLSMode: "off", Logger: testLogger(), Resolver: noDNS{},
		WebFS: os.DirFS("../../web"), DistDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	d := &demo{t: t, h: h, now: time.Now(), rnd: rand.New(rand.NewPCG(1, 2))}
	d.seed()

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if f := os.Getenv("NETTEST_UI_DEMO_TOKEN"); f != "" {
		if err := os.WriteFile(f, []byte(h.AdminToken()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Printf("demo UI: http://%s/  admin token: %s\n", ln.Addr(), h.AdminToken())
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(mins)*time.Minute)
	defer cancel()
	// Keep the demo probes online.
	go func() {
		tk := time.NewTicker(20 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				for _, id := range d.online {
					_ = h.st.TouchProbe(id, time.Now().Unix(), "127.0.0.1")
				}
			}
		}
	}()
	_ = h.Serve(ctx, ln)
}

type demo struct {
	t      *testing.T
	h      *Hub
	now    time.Time
	rnd    *rand.Rand
	online []int64
	loc    *time.Location
}

// path describes one generated measurement series.
type demoPath struct {
	base, peak       float64 // RTT off-peak and extra at the height of the peak
	jit              float64
	loss, peakLoss   float64 // percent
	spikes           float64 // chance per minute of a latency spike
	sent             int
	from             time.Duration // how far back the data starts
	burstUp, burstDn bool          // UDP rounds report lost directions
}

func (d *demo) probe(name, role, host string, port int, caps string, seen time.Duration, skew int64, osArch [2]string) store.Probe {
	p := store.Probe{Name: name, Role: role, ListenPort: 9481, PublicHost: host, PublicPort: port, Token: randHex(32)}
	if err := d.h.st.CreateProbe(&p); err != nil {
		d.t.Fatal(err)
	}
	if seen >= 0 {
		p.LastSeen = d.now.Add(-seen).Unix()
		p.RemoteIP, p.Version, p.OS, p.Arch, p.Hostname = "127.0.0.1", "0.1.0-demo", osArch[0], osArch[1], "demo-"+role
		p.ClockSkewMs, p.Caps = skew, caps
		if err := d.h.st.UpdateProbeHello(&p); err != nil {
			d.t.Fatal(err)
		}
		if seen < time.Minute {
			d.online = append(d.online, p.ID)
		}
	}
	return p
}

// peakness is 0 off-peak and rises to 1 in the middle of 20:00–23:00
// (plan time), with shoulders an hour either side.
func (d *demo) peakness(ts int64) float64 {
	t := time.Unix(ts, 0).In(d.loc)
	h := float64(t.Hour()) + float64(t.Minute())/60
	switch {
	case h >= 20 && h < 23:
		return 1 - math.Abs(h-21.5)/3
	case h >= 19 && h < 20:
		return (h - 19) * 0.5
	case h >= 23:
		return (24 - h) * 0.5
	}
	return 0
}

func (d *demo) series(probe int64, key string, p demoPath) {
	f := func(v float64) *float64 { v = math.Round(v*100) / 100; return &v }
	end := d.now.Unix()/60*60 - 60
	start := end - int64(p.from/time.Second)
	var rs []proto.Round
	for ts := start; ts <= end; ts += 60 {
		k := d.peakness(ts)
		weekend := time.Unix(ts, 0).In(d.loc).Weekday() == time.Saturday || time.Unix(ts, 0).In(d.loc).Weekday() == time.Sunday
		if weekend {
			k *= 1.25
		}
		rtt := p.base + p.peak*k + d.rnd.NormFloat64()*p.jit*0.3
		if rtt < p.base*0.98 {
			rtt = p.base * (0.98 + 0.02*d.rnd.Float64())
		}
		lossPct := p.loss + (p.peakLoss-p.loss)*k
		recv := 0
		burst := 0
		run := 0
		for i := 0; i < p.sent; i++ {
			if d.rnd.Float64()*100 >= lossPct {
				recv++
				run = 0
			} else {
				run++
				burst = max(burst, run)
			}
		}
		jit := p.jit * (1 + k) * (0.6 + 0.8*d.rnd.Float64())
		spike := jit * 2
		if d.rnd.Float64() < p.spikes*(1+2*k) {
			spike += 20 + 60*d.rnd.Float64()
		}
		r := proto.Round{Key: key, TS: ts, Sent: p.sent, Recv: recv, Burst: burst}
		if recv > 0 {
			r.Min, r.P50, r.Avg = f(rtt-jit), f(rtt), f(rtt+jit*0.3)
			r.P95, r.Max, r.Jitter = f(rtt+spike), f(rtt+spike+jit), f(jit)
		} else {
			r.Err = "全部超时"
		}
		if p.burstUp || p.burstDn {
			up := (p.sent - recv) / 2
			dn := p.sent - recv - up
			r.UpLost, r.DownLost = &up, &dn
			r.UpJitter, r.DownJitter = f(jit*0.6), f(jit*0.5)
		}
		rs = append(rs, r)
	}
	for i := 0; i < len(rs); i += 2000 {
		if err := d.h.st.UpsertRounds(probe, rs[i:min(i+2000, len(rs))]); err != nil {
			d.t.Fatal(err)
		}
	}
}

func (d *demo) cand(c store.Candidate, targets ...store.Target) store.Candidate {
	if c.ProviderName != "" {
		id, err := d.h.st.ProviderIDByName(c.ProviderName)
		if err != nil {
			d.t.Fatal(err)
		}
		c.ProviderID = &id
	}
	if c.Status == "" {
		c.Status = "watching"
	}
	if err := d.h.st.CreateCandidate(&c); err != nil {
		d.t.Fatal(err)
	}
	for i := range targets {
		t := &targets[i]
		t.CandidateID, t.Enabled = c.ID, true
		if t.Side == "" {
			t.Side = "both"
		}
		if t.Evidence == "" {
			t.Evidence = "B"
		}
		if err := d.h.st.CreateTarget(t); err != nil {
			d.t.Fatal(err)
		}
	}
	c, err := d.h.st.Candidate(c.ID)
	if err != nil {
		d.t.Fatal(err)
	}
	return c
}

func (d *demo) traces(probe int64, t store.Target, routes [][]string, change time.Duration) {
	f := func(v float64) *float64 { return &v }
	end := d.now.Unix()
	for ts := end - int64((3*24*time.Hour)/time.Second); ts <= end; ts += 1800 {
		hops := routes[0]
		if len(routes) > 1 && ts > end-int64(change/time.Second) {
			hops = routes[1]
		}
		tr := proto.Trace{Key: proto.TraceKey(t.ID), TS: ts, Dest: t.Host, Reached: true}
		rtt := 0.6
		for i, ip := range hops {
			hp := measure.Hop{TTL: i + 1, IP: ip}
			if ip != "" {
				rtt += 2 + 6*d.rnd.Float64()
				if i > 4 {
					rtt += 15
				}
				hp.RTT = f(math.Round(rtt*10) / 10)
			} else {
				hp.Loss = 1
			}
			tr.Hops = append(tr.Hops, hp)
		}
		if _, err := d.h.st.InsertTrace(probe, tr); err != nil {
			d.t.Fatal(err)
		}
	}
}

func (d *demo) seed() {
	st := d.h.st
	var err error
	if d.loc, err = time.LoadLocation("Asia/Shanghai"); err != nil {
		d.t.Fatal(err)
	}
	linux := [2]string{"linux", "amd64"}
	o := d.probe("家里电信", proto.RoleOrigin, "", 0, `{"icmp":"raw","trace":true,"responder":true}`, 5*time.Second, 180, [2]string{"linux", "arm64"})
	l := d.probe("洛杉矶家宽", proto.RoleLanding, "203.0.113.10", 0, `{"icmp":"raw","trace":true,"responder":true}`, 8*time.Second, -40, linux)
	r := d.probe("香港 NAT 中转", proto.RoleRelay, "198.51.100.20", 20481, `{"icmp":"udp","trace":false,"responder":true}`, 3*time.Second, 6200, linux)
	d.probe("备用落地", proto.RoleLanding, "203.0.113.77", 0, `{"icmp":"none","trace":false,"responder":true}`, 3*24*time.Hour, 0, [2]string{"windows", "amd64"})
	d.probe("公司宽带", proto.RoleOrigin, "", 0, "", -1, 0, linux)

	oid, lid := o.ID, l.ID
	plan := store.Plan{Name: "家里电信 → 洛杉矶家宽", OriginProbeID: &oid, LandingProbeID: &lid, TZ: "Asia/Shanghai", PeakStart: 20, PeakEnd: 23, Enabled: true}
	if err := st.CreatePlan(&plan); err != nil {
		d.t.Fatal(err)
	}
	for _, p := range []store.Provider{{Name: "甲云", Website: "https://example.com/a"}, {Name: "乙数据"}, {Name: "丙主机"}, {Name: "丁云"}, {Name: "戊网络"}} {
		p := p
		if err := st.CreateProvider(&p); err != nil {
			d.t.Fatal(err)
		}
	}
	week := 8 * 24 * time.Hour
	key := func(t store.Target) string { return proto.TargetKey(t.ID, t.Method) }

	// A-level: relay probe installed, with a test IP measured for a week.
	rid := r.ID
	hk := d.cand(store.Candidate{Name: "香港 CN2 GIA NAT 1 号", ProviderName: "甲云", Type: "nat", Location: "香港", RouteType: "CN2 GIA",
		Status: "active", Price: "¥35/月", Bandwidth: "100Mbps", UDP: "yes", RelayProbeID: &rid,
		RefundDeadline: d.now.AddDate(0, 0, 2).In(d.loc).Format("2006-01-02"), Note: "演示数据：供应商公布的测试 IP 已经测了一周，买下后装了中转探针。"},
		store.Target{Host: "198.51.100.20", Method: "icmp", Trace: true})
	t0 := hk.Targets[0]
	d.series(o.ID, key(t0), demoPath{base: 31, peak: 6, jit: 1.2, loss: 0.05, peakLoss: 0.4, spikes: 0.01, sent: 30, from: week})
	d.series(l.ID, key(t0), demoPath{base: 152, peak: 3, jit: 0.8, loss: 0.05, peakLoss: 0.2, spikes: 0.005, sent: 30, from: week})
	d.series(o.ID, proto.P2PKey(o.ID, r.ID), demoPath{base: 33, peak: 7, jit: 1.4, loss: 0.1, peakLoss: 0.5, spikes: 0.01, sent: 60, from: 46 * time.Hour, burstUp: true})
	d.series(r.ID, proto.P2PKey(r.ID, l.ID), demoPath{base: 150, peak: 2, jit: 0.9, loss: 0.05, peakLoss: 0.2, spikes: 0.005, sent: 60, from: 46 * time.Hour, burstUp: true})
	cn2 := []string{"192.168.1.1", "100.64.0.1", "", "202.97.33.1", "59.43.246.1", "59.43.180.1", "59.43.130.2", "198.51.100.20"}
	cn2b := []string{"192.168.1.1", "100.64.0.1", "", "202.97.33.1", "202.97.90.1", "202.97.50.9", "198.51.100.20"}
	d.traces(o.ID, t0, [][]string{cn2, cn2b}, 5*time.Hour)
	d.traces(l.ID, t0, [][]string{{"10.0.0.1", "203.0.113.1", "", "203.0.113.65", "59.43.16.1", "198.51.100.20"}}, 0)
	for _, info := range []store.IPInfo{{IP: "202.97.33.1", ASN: 4134, ASName: "CHINANET-BACKBONE"}, {IP: "59.43.246.1", ASN: 4809, ASName: "CHINATELECOM-CN2"},
		{IP: "59.43.180.1", ASN: 4809, ASName: "CHINATELECOM-CN2"}, {IP: "59.43.130.2", ASN: 4809, ASName: "CHINATELECOM-CN2"}} {
		info.UpdatedAt = d.now.Unix()
		if err := st.PutIPInfo(info); err != nil {
			d.t.Fatal(err)
		}
	}
	// A finished acceptance run.
	batch := fmt.Sprintf("acc-%d-demo", d.now.Add(-26*time.Hour).Unix())
	for i, pj := range acceptanceJobs(o, l, r, hk) {
		params, _ := json.Marshal(pj.params)
		cid, pid := hk.ID, plan.ID
		j := store.Job{ProbeID: pj.probe, Type: pj.typ, Params: params, Batch: batch, Seq: i + 1, Label: pj.label, CandidateID: &cid, PlanID: &pid}
		if err := st.CreateJob(&j); err != nil {
			d.t.Fatal(err)
		}
		var res any
		if pj.typ == proto.JobUDPBurst {
			p50, p95, jit := 34.0+float64(i)*110, 41.0+float64(i)*112, 1.8
			res = measure.BurstResult{Target: "demo", Rate: 100, DurationS: 60, Size: 200, Sent: 6000, Recv: 5991, LossPct: 0.15,
				UpLost: 5, DownLost: 4, RTTP50: &p50, RTTP95: &p95, Jitter: &jit, MaxBurst: 2}
		} else {
			res = measure.BWResult{Target: "demo", Mode: "upload", Streams: 1, DurationS: 10, Mbps: 92.4 - float64(i)*6, MinSecMbps: 61.2 - float64(i)*4}
		}
		b, _ := json.Marshal(res)
		if err := st.FinishJob(j.ID, j.ProbeID, true, b, "", d.now.Add(-25*time.Hour).Unix()); err != nil {
			d.t.Fatal(err)
		}
	}

	// B-level candidates with a week of test-IP data.
	tk := d.cand(store.Candidate{Name: "东京 IIJ 优化 VPS", ProviderName: "乙数据", Type: "optimized", Location: "东京", RouteType: "IIJ", Price: "$6/月", Bandwidth: "1Gbps 共享", UDP: "yes"},
		store.Target{Host: "192.0.2.30", Method: "tcp", Port: 443, Trace: true})
	d.series(o.ID, key(tk.Targets[0]), demoPath{base: 57, peak: 38, jit: 3, loss: 0.3, peakLoss: 3.5, spikes: 0.05, sent: 15, from: week})
	d.series(l.ID, key(tk.Targets[0]), demoPath{base: 104, peak: 4, jit: 1, loss: 0.1, peakLoss: 0.3, spikes: 0.01, sent: 15, from: week})
	d.traces(o.ID, tk.Targets[0], [][]string{{"192.168.1.1", "100.64.0.1", "202.97.33.1", "202.97.90.30", "", "192.0.2.1", "192.0.2.30"}}, 0)

	la := d.cand(store.Candidate{Name: "洛杉矶 9929 VPS", ProviderName: "丙主机", Type: "vps", Location: "洛杉矶", RouteType: "9929", Price: "$9/月", UDP: "yes"},
		store.Target{Host: "192.0.2.40", Method: "icmp"})
	d.series(o.ID, key(la.Targets[0]), demoPath{base: 148, peak: 14, jit: 2, loss: 0.2, peakLoss: 1.1, spikes: 0.02, sent: 30, from: week})
	d.series(l.ID, key(la.Targets[0]), demoPath{base: 2.4, peak: 0.4, jit: 0.2, loss: 0, peakLoss: 0.05, spikes: 0.002, sent: 30, from: week})

	pl := d.cand(store.Candidate{Name: "香港 IPLC 专线", ProviderName: "戊网络", Type: "private_line", Location: "香港", RouteType: "IPLC", Status: "trial",
		PrivateLatencyMs: 3, Price: "¥180/月", Bandwidth: "20Mbps", UDP: "yes", RefundDeadline: d.now.AddDate(0, 0, 5).In(d.loc).Format("2006-01-02")},
		store.Target{Host: "198.51.100.60", Method: "icmp", Side: "entry"},
		store.Target{Host: "192.0.2.61", Method: "tcp", Port: 443, Side: "exit"})
	d.series(o.ID, key(pl.Targets[0]), demoPath{base: 11, peak: 2, jit: 0.6, loss: 0, peakLoss: 0.1, spikes: 0.003, sent: 30, from: 3 * 24 * time.Hour})
	d.series(l.ID, key(pl.Targets[1]), demoPath{base: 136, peak: 1, jit: 0.5, loss: 0, peakLoss: 0.05, spikes: 0.002, sent: 15, from: 3 * 24 * time.Hour})

	// C-level location reference, a D candidate (no data, same location
	// and type as the A one), an E candidate and a rejected one.
	ref := d.cand(store.Candidate{Name: "首尔参考点", Type: "reference", Location: "首尔"},
		store.Target{Host: "192.0.2.50", Method: "icmp", Evidence: "C"})
	d.series(o.ID, key(ref.Targets[0]), demoPath{base: 44, peak: 12, jit: 2, loss: 0.2, peakLoss: 1.5, spikes: 0.02, sent: 30, from: week})
	d.series(l.ID, key(ref.Targets[0]), demoPath{base: 131, peak: 2, jit: 1, loss: 0.1, peakLoss: 0.2, spikes: 0.01, sent: 30, from: week})
	d.cand(store.Candidate{Name: "香港 CN2 GIA NAT 2 号", ProviderName: "甲云", Type: "nat", Location: "香港", RouteType: "CN2 GIA", Price: "¥28/月"})
	d.cand(store.Candidate{Name: "新加坡 NAT", ProviderName: "丁云", Type: "nat", Location: "新加坡"})
	rj := d.cand(store.Candidate{Name: "东京 NAT（晚高峰丢包）", ProviderName: "丁云", Type: "nat", Location: "东京", Status: "rejected"},
		store.Target{Host: "192.0.2.70", Method: "icmp"})
	d.series(o.ID, key(rj.Targets[0]), demoPath{base: 66, peak: 80, jit: 6, loss: 1, peakLoss: 12, spikes: 0.1, sent: 30, from: 3 * 24 * time.Hour})
	d.series(l.ID, key(rj.Targets[0]), demoPath{base: 110, peak: 6, jit: 1, loss: 0.1, peakLoss: 0.5, spikes: 0.01, sent: 30, from: 3 * 24 * time.Hour})

	// Two alerts in the history.
	cid, pid := hk.ID, plan.ID
	for _, a := range []store.AlertRec{
		{TS: d.now.Add(-30 * time.Hour).Unix(), Kind: "alert", Title: "【nettest】香港 CN2 GIA NAT 1 号 线路异常",
			Message: "方案：家里电信 → 洛杉矶家宽\n最近 5 分钟全程丢包 3.1%\n诊断：第一段（本地 → 中转）变差", Sent: true},
		{TS: d.now.Add(-29 * time.Hour).Unix(), Kind: "recovery", Title: "【nettest】香港 CN2 GIA NAT 1 号 已恢复正常",
			Message: "方案：家里电信 → 洛杉矶家宽", Sent: false, Err: "Webhook 请求失败: dial tcp: i/o timeout"},
	} {
		a.CandidateID, a.PlanID = &cid, &pid
		if err := st.InsertAlert(&a); err != nil {
			d.t.Fatal(err)
		}
	}
}
