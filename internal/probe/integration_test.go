package probe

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
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/hub"
	"github.com/woniuxiaodidi234-bit/nettest/internal/netsim"
	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
	"github.com/woniuxiaodidi234-bit/nettest/internal/tlspin"
)

type failDNS struct{}

func (failDNS) LookupTXT(context.Context, string) ([]string, error) {
	return nil, fmt.Errorf("dns disabled in tests")
}

func testLogger(prefix string) *log.Logger {
	if testing.Verbose() {
		return log.New(os.Stderr, prefix, log.Lmicroseconds)
	}
	return log.New(io.Discard, "", 0)
}

// runningHub is a hub served on a fixed address.
type runningHub struct {
	h      *hub.Hub
	cancel context.CancelFunc
	done   chan struct{}
}

func serveHub(t *testing.T, dir, addr string) *runningHub {
	t.Helper()
	h, err := hub.New(hub.Options{DataDir: dir, TLSMode: "self", PollWait: 3 * time.Second, Logger: testLogger("[hub] "), Resolver: failDNS{}})
	if err != nil {
		t.Fatal(err)
	}
	var ln net.Listener
	for i := 0; i < 50; i++ { // the old listener may take a moment to go away
		if ln, err = net.Listen("tcp", addr); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		h.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	rh := &runningHub{h: h, cancel: cancel, done: make(chan struct{})}
	go func() {
		_ = h.Serve(ctx, ln)
		close(rh.done)
	}()
	return rh
}

func (rh *runningHub) stop() {
	rh.cancel()
	<-rh.done
	rh.h.Close()
}

type adminAPI struct {
	t     *testing.T
	base  string
	token string
	c     *http.Client
}

func (a adminAPI) do(method, path string, in, out any) {
	a.t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, a.base+path, body)
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := a.c.Do(req)
	if err != nil {
		a.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		a.t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			a.t.Fatalf("%s %s: %v", method, path, err)
		}
	}
}

func freePort(t *testing.T) int {
	for i := 0; i < 20; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		if u, err := net.ListenPacket("udp", fmt.Sprintf(":%d", port)); err == nil {
			u.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

func (a *Agent) taskKeys() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	keys := make([]string, 0, len(a.runners))
	for k := range a.runners {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (a *Agent) hasTask(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.runners[key]
	return ok
}

func (a *Agent) queued() []proto.Round {
	a.outMu.Lock()
	defer a.outMu.Unlock()
	return append([]proto.Round(nil), a.outRounds...)
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) time.Duration {
	t.Helper()
	start := time.Now()
	for time.Since(start) < timeout {
		if cond() {
			return time.Since(start)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, what)
	return 0
}

func hasRounds(st *store.Store, probeID int64, key string) bool {
	r, err := st.LastRound(probeID, key)
	return err == nil && r != nil && r.Sent > 0
}

// TestHubProbeIntegration runs a hub and three probes in one process
// (docs/06, M2 acceptance criteria).
func TestHubProbeIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test waits for a full minute")
	}
	dir := t.TempDir()
	hubAddr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	rh := serveHub(t, dir, hubAddr)
	defer func() { rh.stop() }()
	base := "https://" + hubAddr
	pin := rh.h.Pin()
	api := adminAPI{t: t, base: base, token: rh.h.AdminToken(),
		c: &http.Client{Transport: &http.Transport{TLSClientConfig: tlspin.ClientConfig(pin)}, Timeout: 30 * time.Second}}

	// A TCP target and a UDP "forwarding port" with 10% upstream loss in
	// front of the landing probe's responder.
	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpLn.Close()
	go func() {
		for {
			c, err := tcpLn.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	ports := map[string]int{"origin": freePort(t), "landing": freePort(t), "relay": freePort(t)}
	fwd, err := netsim.NewUDPRelay(fmt.Sprintf("127.0.0.1:%d", ports["landing"]), netsim.Impairment{Loss: 0.1}, netsim.Impairment{})
	if err != nil {
		t.Fatal(err)
	}
	defer fwd.Close()
	fwdHost, fwdPortS, _ := net.SplitHostPort(fwd.Addr())
	fwdPort, _ := strconv.Atoi(fwdPortS)

	type probeRec struct {
		ID int64 `json:"id"`
	}
	ids := map[string]int64{}
	for _, role := range []string{"origin", "landing", "relay"} {
		var p probeRec
		api.do("POST", "/api/probes", map[string]any{"name": role, "role": role}, &p)
		ids[role] = p.ID
	}
	var plan probeRec
	api.do("POST", "/api/plans", map[string]any{"name": "测试方案", "origin_probe_id": ids["origin"], "landing_probe_id": ids["landing"]}, &plan)
	var cand store.Candidate
	api.do("POST", "/api/candidates", map[string]any{
		"name": "回环中转", "type": "nat", "relay_probe_id": ids["relay"], "forward_host": fwdHost, "forward_port": fwdPort,
		"targets": []map[string]any{
			{"host": "127.0.0.2", "method": "icmp", "side": "both"},
			{"host": "127.0.0.1", "method": "tcp", "port": tcpLn.Addr().(*net.TCPAddr).Port, "side": "entry"},
		},
	}, &cand)
	icmpKey := proto.TargetKey(cand.Targets[0].ID, "icmp")
	tcpKey := proto.TargetKey(cand.Targets[1].ID, "tcp")
	o, l, r := ids["origin"], ids["landing"], ids["relay"]
	want := map[string][]string{
		"origin":  {proto.FwdKey(cand.ID), proto.P2PKey(o, r), icmpKey, tcpKey},
		"landing": {icmpKey},
		"relay":   {proto.P2PKey(r, l)},
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	agents := map[string]*Agent{}
	for role, id := range ids {
		p, err := rh.h.Store().Probe(id)
		if err != nil {
			t.Fatal(err)
		}
		a, err := NewAgent(Config{Hub: base, Token: p.Token, Pin: pin, ListenPort: ports[role]}, testLogger("["+role+"] "))
		if err != nil {
			t.Fatal(err)
		}
		a.SendInterval = time.Second
		agents[role] = a
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = a.Run(ctx)
		}()
	}

	// 1. Every probe receives its task list.
	for role, keys := range want {
		a := agents[role]
		waitFor(t, role+" tasks", 10*time.Second, func() bool {
			got := a.taskKeys()
			sort.Strings(keys)
			return fmt.Sprint(got) == fmt.Sprint(keys)
		})
	}

	// 2. A configuration change reaches the probe within 2 seconds.
	var extra store.Target
	api.do("POST", fmt.Sprintf("/api/candidates/%d/targets", cand.ID), map[string]any{"host": "127.0.0.3", "method": "icmp", "side": "exit"}, &extra)
	extraKey := proto.TargetKey(extra.ID, "icmp")
	d := waitFor(t, "new landing task", 5*time.Second, func() bool { return agents["landing"].hasTask(extraKey) })
	if d > 2*time.Second {
		t.Errorf("new task took %s, want ≤ 2s", d)
	}
	if agents["origin"].hasTask(extraKey) {
		t.Error("exit-side target must not run on the origin")
	}

	// 3. Minute rounds arrive within about a minute.
	st := rh.h.Store()
	checks := []struct {
		probe int64
		key   string
	}{{o, proto.P2PKey(o, r)}, {r, proto.P2PKey(r, l)}, {o, proto.FwdKey(cand.ID)}, {o, icmpKey}, {l, icmpKey}, {o, tcpKey}}
	waitFor(t, "minute rounds", 75*time.Second, func() bool {
		for _, c := range checks {
			if !hasRounds(st, c.probe, c.key) {
				return false
			}
		}
		return true
	})
	p2p, _ := st.LastRound(o, proto.P2PKey(o, r))
	if p2p.Recv == 0 || p2p.UpLost < 0 || p2p.DownLost < 0 || p2p.P50 > 50 {
		t.Errorf("p2p round looks wrong: %+v", p2p)
	}
	tcp, _ := st.LastRound(o, tcpKey)
	if tcp.Recv == 0 || tcp.Err != "" {
		t.Errorf("tcp round looks wrong: %+v", tcp)
	}

	// 4. An on-demand job runs on the probe.
	var job store.Job
	api.do("POST", "/api/jobs", map[string]any{"probe_id": r, "type": "udpburst", "params": map[string]any{
		"host": "127.0.0.1", "port": ports["landing"], "rate": 20, "duration_s": 2}}, &job)
	waitFor(t, "udpburst job", 20*time.Second, func() bool {
		js, _ := st.Jobs(store.JobFilter{Status: "done"})
		return len(js) == 1
	})
	js, _ := st.Jobs(store.JobFilter{Status: "done"})
	var burst struct {
		Sent int `json:"sent"`
		Recv int `json:"recv"`
	}
	if err := json.Unmarshal(js[0].Result, &burst); err != nil || burst.Sent < 30 || burst.Recv != burst.Sent {
		t.Errorf("burst result %s (%v)", js[0].Result, err)
	}

	// 5. Hub outage: results are buffered and replayed after the restart.
	rh.stop()
	now := time.Now()
	for _, a := range agents {
		a.collect(now, true) // close the current minute so it is queued
	}
	type rk struct {
		key string
		ts  int64
	}
	pending := map[rk]bool{}
	for _, rd := range agents["origin"].queued() {
		pending[rk{rd.Key, rd.TS}] = true
	}
	if len(pending) == 0 {
		t.Fatal("nothing queued while the hub is down")
	}
	time.Sleep(1500 * time.Millisecond) // let a failing upload happen
	rh = serveHub(t, dir, hubAddr)
	st = rh.h.Store()
	waitFor(t, "replay after restart", 20*time.Second, func() bool {
		for k := range pending {
			rs, err := st.Rounds(o, k.key, k.ts, k.ts+1)
			if err != nil || len(rs) == 0 {
				return false
			}
		}
		return true
	})

	// 6. After the restart the long poll reconnects and follows changes.
	api.do("PUT", fmt.Sprintf("/api/targets/%d", cand.Targets[1].ID), map[string]any{"enabled": false}, nil)
	waitFor(t, "task removal after restart", 15*time.Second, func() bool { return !agents["origin"].hasTask(tcpKey) })
}
