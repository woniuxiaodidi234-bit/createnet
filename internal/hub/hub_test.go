package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

// noDNS fails every lookup so tests never query the network.
type noDNS struct{}

func (noDNS) LookupTXT(context.Context, string) ([]string, error) {
	return nil, fmt.Errorf("dns disabled in tests")
}

func testLogger() *log.Logger {
	if testing.Verbose() {
		return log.New(os.Stderr, "[hub] ", log.Lmicroseconds)
	}
	return log.New(io.Discard, "", 0)
}

type testHub struct {
	*Hub
	t    *testing.T
	base string
}

func startHub(t *testing.T, dir string) *testHub {
	t.Helper()
	h, err := New(Options{DataDir: dir, TLSMode: "off", PollWait: 2 * time.Second, Logger: testLogger(), Resolver: noDNS{}})
	if err != nil {
		t.Fatal(err)
	}
	return serveHub(t, h)
}

// serveHub serves h on a loopback port until the test ends.
func serveHub(t *testing.T, h *Hub) *testHub {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = h.Serve(ctx, ln)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		h.Close()
	})
	return &testHub{Hub: h, t: t, base: "http://" + ln.Addr().String()}
}

// call performs a request with the given bearer token and decodes the reply.
func (th *testHub) call(token, method, path string, in, out any) int {
	th.t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, th.base+path, body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		th.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(b, out); err != nil {
			th.t.Fatalf("%s %s: decode %v: %s", method, path, err, b)
		}
	}
	if resp.StatusCode != http.StatusOK && testing.Verbose() {
		th.t.Logf("%s %s -> %d %s", method, path, resp.StatusCode, b)
	}
	return resp.StatusCode
}

func (th *testHub) admin(method, path string, in, out any) int {
	return th.call(th.AdminToken(), method, path, in, out)
}

func (th *testHub) mustAdmin(method, path string, in, out any) {
	th.t.Helper()
	if code := th.admin(method, path, in, out); code != http.StatusOK {
		th.t.Fatalf("%s %s: status %d", method, path, code)
	}
}

func (th *testHub) probeToken(id int64) string {
	p, err := th.Store().Probe(id)
	if err != nil {
		th.t.Fatal(err)
	}
	return p.Token
}

type created struct {
	ID int64 `json:"id"`
}

// setup creates origin, landing and relay probes and a plan.
func (th *testHub) setup() (o, l, r, plan int64) {
	var p created
	th.mustAdmin("POST", "/api/probes", map[string]any{"name": "本地", "role": "origin"}, &p)
	o = p.ID
	th.mustAdmin("POST", "/api/probes", map[string]any{"name": "落地", "role": "landing"}, &p)
	l = p.ID
	th.mustAdmin("POST", "/api/probes", map[string]any{"name": "中转", "role": "relay", "public_host": "relay.example", "public_port": 20000}, &p)
	r = p.ID
	th.mustAdmin("POST", "/api/plans", map[string]any{"name": "方案", "origin_probe_id": o, "landing_probe_id": l}, &p)
	return o, l, r, p.ID
}

func TestAdminAuth(t *testing.T) {
	th := startHub(t, t.TempDir())
	if code := th.call("", "GET", "/api/probes", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
	if code := th.call("wrong-token-xxxxxxxx", "GET", "/api/probes", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("bad token: %d", code)
	}
	if code := th.admin("GET", "/api/probes", nil, nil); code != http.StatusOK {
		t.Fatalf("admin token: %d", code)
	}
	if code := th.call("", "GET", "/api/health", nil, nil); code != http.StatusOK {
		t.Fatalf("health: %d", code)
	}
	if code := th.admin("GET", "/api/nope", nil, nil); code != http.StatusNotFound {
		t.Fatalf("unknown api: %d", code)
	}
	// Admin token works only for admin APIs, probe tokens only for probe APIs.
	if code := th.call(th.AdminToken(), "GET", "/api/probe/poll", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("admin token on probe api: %d", code)
	}
	// The token survives a restart (same data dir).
	dir := t.TempDir()
	a := startHub(t, dir)
	tok := a.AdminToken()
	a.Close()
	b, err := New(Options{DataDir: dir, TLSMode: "off", Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if b.AdminToken() != tok || b.MeshKey() == "" {
		t.Fatal("admin token or mesh key not persisted")
	}
}

func TestCRUDValidation(t *testing.T) {
	th := startHub(t, t.TempDir())
	o, l, r, plan := th.setup()

	bad := []struct {
		path string
		body map[string]any
	}{
		{"/api/probes", map[string]any{"name": "x", "role": "boss"}},
		{"/api/probes", map[string]any{"name": "", "role": "origin"}},
		{"/api/probes", map[string]any{"name": "x", "role": "origin", "public_host": "bad host;rm"}},
		{"/api/plans", map[string]any{"name": "p", "origin_probe_id": l, "landing_probe_id": o}},
		{"/api/plans", map[string]any{"name": "p", "origin_probe_id": o, "landing_probe_id": l, "tz": "Mars/Base"}},
		{"/api/plans", map[string]any{"name": "p", "origin_probe_id": o, "landing_probe_id": l, "peak_start": 5, "peak_end": 5}},
		{"/api/candidates", map[string]any{"name": "c", "type": "boat"}},
		{"/api/candidates", map[string]any{"name": "c", "type": "nat", "relay_probe_id": o}},
		{"/api/candidates", map[string]any{"name": "c", "type": "nat", "refund_deadline": "next week"}},
		{"/api/candidates", map[string]any{"name": "c", "type": "nat", "targets": []map[string]any{{"host": "1.1.1.1", "method": "tcp"}}}},
		{"/api/candidates", map[string]any{"name": "c", "type": "nat", "targets": []map[string]any{{"host": "1.1.1.1", "interval_ms": 200}}}},
	}
	for _, b := range bad {
		if code := th.admin("POST", b.path, b.body, nil); code != http.StatusBadRequest {
			t.Errorf("POST %s %v: got %d, want 400", b.path, b.body, code)
		}
	}

	var c store.Candidate
	th.mustAdmin("POST", "/api/candidates", map[string]any{
		"provider_name": "某家", "name": "香港 NAT", "type": "nat", "location": "香港", "route_type": "CN2 GIA",
		"targets": []map[string]any{
			{"host": "1.1.1.1", "method": "icmp"},
			{"host": "[2606:4700::1111]", "method": "tcp", "port": 443, "side": "entry", "evidence": "C"},
		},
	}, &c)
	if c.ProviderName != "某家" || c.ProviderID == nil || len(c.Targets) != 2 || c.Status != "watching" {
		t.Fatalf("created candidate %+v", c)
	}
	if tg := c.Targets[1]; tg.Host != "2606:4700::1111" || tg.Side != "entry" || tg.Evidence != "C" || !tg.Enabled {
		t.Fatalf("target defaults %+v", tg)
	}
	// Partial update keeps the other fields.
	var c2 store.Candidate
	th.mustAdmin("PUT", fmt.Sprintf("/api/candidates/%d", c.ID), map[string]any{"status": "trial", "relay_probe_id": r}, &c2)
	if c2.Status != "trial" || c2.Location != "香港" || c2.RouteType != "CN2 GIA" || c2.ProviderName != "某家" || c2.RelayProbeID == nil {
		t.Fatalf("partial update %+v", c2)
	}
	// Toggle a target.
	var tg store.Target
	th.mustAdmin("PUT", fmt.Sprintf("/api/targets/%d", c.Targets[0].ID), map[string]any{"enabled": false}, &tg)
	if tg.Enabled || tg.Host != "1.1.1.1" {
		t.Fatalf("target toggle %+v", tg)
	}
	// Clear the provider by name.
	th.mustAdmin("PUT", fmt.Sprintf("/api/candidates/%d", c.ID), map[string]any{"provider_name": ""}, &c2)
	if c2.ProviderID != nil || c2.ProviderName != "" {
		t.Fatalf("provider not cleared %+v", c2)
	}
	th.mustAdmin("PUT", fmt.Sprintf("/api/candidates/%d", c.ID), map[string]any{"provider_name": "某家"}, &c2)

	// Export, then import into a fresh hub; importing twice merges.
	var doc map[string]any
	th.mustAdmin("GET", "/api/export", nil, &doc)
	other := startHub(t, t.TempDir())
	var res map[string]any
	other.mustAdmin("POST", "/api/import", doc, &res)
	if res["candidates_created"].(float64) != 1 || res["targets_added"].(float64) != 2 || res["providers_created"].(float64) != 1 {
		t.Fatalf("import result %v", res)
	}
	other.mustAdmin("POST", "/api/import", doc, &res)
	if res["candidates_created"].(float64) != 0 || res["candidates_updated"].(float64) != 1 || res["targets_added"].(float64) != 0 {
		t.Fatalf("re-import result %v", res)
	}
	var cs []store.Candidate
	other.mustAdmin("GET", "/api/candidates", nil, &cs)
	if len(cs) != 1 || cs[0].RelayProbeID != nil || cs[0].ProviderName != "某家" || cs[0].Status != "trial" {
		t.Fatalf("imported candidates %+v", cs)
	}

	// Deleting a probe detaches it from plans.
	th.mustAdmin("DELETE", fmt.Sprintf("/api/probes/%d", l), nil, nil)
	pl, err := th.Store().Plan(plan)
	if err != nil || pl.LandingProbeID != nil {
		t.Fatalf("plan after probe delete %+v %v", pl, err)
	}
	if code := th.admin("DELETE", fmt.Sprintf("/api/probes/%d", l), nil, nil); code != http.StatusNotFound {
		t.Fatalf("second delete: %d", code)
	}
}

func TestSettings(t *testing.T) {
	dir := t.TempDir()
	th := startHub(t, dir)
	var s map[string]any
	th.mustAdmin("GET", "/api/settings", nil, &s)
	if s["default_days"].(float64) != 7 {
		t.Fatalf("defaults %v", s)
	}
	s["default_days"] = 5
	if code := th.admin("PUT", "/api/settings", s, nil); code != http.StatusBadRequest {
		t.Fatalf("invalid settings accepted: %d", code)
	}
	s["default_days"] = 3
	th.mustAdmin("PUT", "/api/settings", s, nil)
	if th.Settings().DefaultDays != 3 {
		t.Fatal("settings not applied")
	}
	h2, err := New(Options{DataDir: dir, TLSMode: "off", Logger: testLogger()})
	if err == nil {
		defer h2.Close()
	}
	if err != nil || h2.Settings().DefaultDays != 3 {
		t.Fatalf("settings not persisted: %v", err)
	}
}

func pollOnce(th *testHub, token string, v int64) (proto.PollResp, time.Duration) {
	start := time.Now()
	var pr proto.PollResp
	if code := th.call(token, "GET", fmt.Sprintf("/api/probe/poll?v=%d", v), nil, &pr); code != http.StatusOK {
		th.t.Fatalf("poll: %d", code)
	}
	return pr, time.Since(start)
}

func TestProbeProtocol(t *testing.T) {
	th := startHub(t, t.TempDir())
	o, _, r, plan := th.setup()
	otok := th.probeToken(o)

	if code := th.call("nope", "POST", "/api/probe/hello", proto.Hello{}, nil); code != http.StatusUnauthorized {
		t.Fatalf("hello with bad token: %d", code)
	}
	var hr proto.HelloResp
	if code := th.call(otok, "POST", "/api/probe/hello", proto.Hello{Version: "t", OS: "linux", ListenPort: 9555, TimeMs: time.Now().UnixMilli() + 7000, Caps: proto.Caps{ICMP: "raw"}}, &hr); code != http.StatusOK {
		t.Fatalf("hello: %d", code)
	}
	if hr.ProbeID != o || hr.MeshKey != th.MeshKey() || hr.Role != "origin" {
		t.Fatalf("hello resp %+v", hr)
	}
	p, _ := th.Store().Probe(o)
	if p.ListenPort != 9555 || p.RemoteIP != "127.0.0.1" || p.ClockSkewMs < 6000 || !strings.Contains(p.Caps, "raw") {
		t.Fatalf("probe after hello %+v", p)
	}

	// First poll returns at once (unknown version) with no tasks yet.
	pr, d := pollOnce(th, otok, 0)
	if d > time.Second || len(pr.Tasks) != 0 {
		t.Fatalf("first poll %v %+v", d, pr)
	}
	// Same version: the poll waits for a change; adding a candidate wakes it.
	go func() {
		time.Sleep(300 * time.Millisecond)
		th.mustAdmin("POST", "/api/candidates", map[string]any{"name": "c", "type": "nat", "relay_probe_id": r,
			"targets": []map[string]any{{"host": "127.0.0.2"}}}, nil)
	}()
	pr2, d := pollOnce(th, otok, pr.Version)
	if d < 250*time.Millisecond || d > 1500*time.Millisecond || pr2.Version == pr.Version {
		t.Fatalf("poll should wake on change: %v %+v", d, pr2)
	}
	if k := taskKeys(pr2.Tasks); len(k) != 2 || k[0] != fmt.Sprintf("p2p:%d:%d:udp", o, r) {
		t.Fatalf("origin tasks %v", k)
	}
	// Unchanged: returns after PollWait with the same version.
	pr3, d := pollOnce(th, otok, pr2.Version)
	if d < 1500*time.Millisecond || pr3.Version != pr2.Version {
		t.Fatalf("idle poll %v %+v", d, pr3)
	}

	// Results: valid minutes are stored, bad ones dropped.
	f := func(v float64) *float64 { return &v }
	minute := time.Now().Unix()/60*60 - 60
	key := fmt.Sprintf("tgt:%d:icmp", 1)
	res := proto.Results{Rounds: []proto.Round{
		{Key: key, TS: minute, Sent: 30, Recv: 29, P50: f(12.5), Min: f(11), Avg: f(12.6), P95: f(14), Max: f(15), Jitter: f(0.4), Burst: 1},
		{Key: "evil:1", TS: minute, Sent: 1, Recv: 1},
		{Key: key, TS: minute + 7, Sent: 1, Recv: 1},
		{Key: key, TS: minute - 60, Sent: 1, Recv: 2},
	}}
	var rr map[string]any
	if code := th.call(otok, "POST", "/api/probe/results", res, &rr); code != http.StatusOK {
		t.Fatalf("results: %d", code)
	}
	if rr["stored"].(float64) != 1 || rr["dropped"].(float64) != 3 {
		t.Fatalf("results reply %v", rr)
	}
	var series []map[string]any
	th.mustAdmin("GET", fmt.Sprintf("/api/series?probe=%d&key=%s&from=%d&to=%d", o, key, minute-3600, minute+60), nil, &series)
	if len(series) != 1 || series[0]["p50"].(float64) != 12.5 || series[0]["up_lost"] != nil {
		t.Fatalf("series %v", series)
	}

	// Jobs: created by the admin, delivered by the poll, finished by the probe.
	var j store.Job
	th.mustAdmin("POST", "/api/jobs", map[string]any{"probe_id": o, "type": "ping", "params": map[string]any{"host": "127.0.0.1"}}, &j)
	if j.Status != "pending" || !strings.Contains(string(j.Params), `"count":10`) {
		t.Fatalf("job %+v %s", j, j.Params)
	}
	pr4, d := pollOnce(th, otok, pr3.Version)
	if d > time.Second || len(pr4.Jobs) != 1 || pr4.Jobs[0].ID != j.ID {
		t.Fatalf("poll with job %v %+v", d, pr4)
	}
	if code := th.call(otok, "POST", fmt.Sprintf("/api/probe/jobs/%d", j.ID), proto.JobResult{OK: true, Result: json.RawMessage(`{"sent":10}`)}, nil); code != http.StatusOK {
		t.Fatalf("job result: %d", code)
	}
	var jobs []store.Job
	th.mustAdmin("GET", "/api/jobs", nil, &jobs)
	if len(jobs) != 1 || jobs[0].Status != "done" || string(jobs[0].Result) != `{"sent":10}` {
		t.Fatalf("jobs %+v", jobs)
	}
	// A probe cannot finish another probe's job.
	th.mustAdmin("POST", "/api/jobs", map[string]any{"probe_id": r, "type": "trace", "params": map[string]any{"host": "1.1.1.1"}}, &j)
	th.call(otok, "POST", fmt.Sprintf("/api/probe/jobs/%d", j.ID), proto.JobResult{OK: true}, nil)
	got, _ := th.Store().Jobs(store.JobFilter{Status: "pending"})
	if len(got) != 1 || got[0].ID != j.ID {
		t.Fatalf("foreign job result must be ignored: %+v", got)
	}
	if code := th.admin("POST", "/api/jobs", map[string]any{"probe_id": o, "type": "bw", "params": map[string]any{"host": "x", "port": 1, "streams": 9}}, nil); code != http.StatusBadRequest {
		t.Fatalf("bad job params: %d", code)
	}

	// Acceptance requires all probes online.
	cands, _ := th.Store().Candidates()
	if code := th.admin("POST", fmt.Sprintf("/api/plans/%d/candidates/%d/acceptance", plan, cands[0].ID), nil, nil); code != http.StatusBadRequest {
		t.Fatalf("acceptance with offline probes: %d", code)
	}
}

func TestBatchOrderAndExpiry(t *testing.T) {
	th := startHub(t, t.TempDir())
	o, l, r, plan := th.setup()
	var c store.Candidate
	th.mustAdmin("POST", "/api/candidates", map[string]any{"name": "c", "type": "nat", "relay_probe_id": r}, &c)
	for _, id := range []int64{o, l, r} {
		th.call(th.probeToken(id), "POST", "/api/probe/hello", proto.Hello{ListenPort: 9481}, nil)
	}
	var acc map[string]any
	th.mustAdmin("POST", fmt.Sprintf("/api/plans/%d/candidates/%d/acceptance", plan, c.ID), nil, &acc)
	batch := acc["batch"].(string)
	if acc["jobs"].(float64) != 6 {
		t.Fatalf("acceptance %v", acc)
	}
	if code := th.admin("POST", fmt.Sprintf("/api/plans/%d/candidates/%d/acceptance", plan, c.ID), nil, nil); code != http.StatusBadRequest {
		t.Fatalf("second concurrent acceptance: %d", code)
	}
	// The relay's job (seq 2) cannot start before the origin's seq 1 is done.
	rtok, otok := th.probeToken(r), th.probeToken(o)
	if js, _ := th.Store().ClaimJobs(r, time.Now().Unix()); len(js) != 0 {
		t.Fatalf("relay claimed out of order: %+v", js)
	}
	js, _ := th.Store().ClaimJobs(o, time.Now().Unix())
	if len(js) != 1 || js[0].Seq != 1 || js[0].Batch != batch {
		t.Fatalf("origin claim %+v", js)
	}
	th.call(otok, "POST", fmt.Sprintf("/api/probe/jobs/%d", js[0].ID), proto.JobResult{OK: false, Error: "boom"}, nil)
	js, _ = th.Store().ClaimJobs(r, time.Now().Unix())
	if len(js) != 1 || js[0].Seq != 2 {
		t.Fatalf("relay claim after failure of seq 1 %+v", js)
	}
	_ = rtok
	// Expiry: a running job past its timeout and a stale pending job fail.
	if _, err := th.Store().DB.Exec(`UPDATE jobs SET started_at = started_at - 3600 WHERE id = ?`, js[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := th.Store().DB.Exec(`UPDATE jobs SET created_at = created_at - 7200 WHERE status = 'pending'`); err != nil {
		t.Fatal(err)
	}
	th.expireJobs(time.Now())
	all, _ := th.Store().Jobs(store.JobFilter{Batch: batch})
	for _, j := range all {
		if j.Status != "failed" {
			t.Errorf("job %d (%s) status %s", j.ID, j.Label, j.Status)
		}
	}
}
