package hub

import (
	"reflect"
	"testing"

	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

func i64(v int64) *int64 { return &v }

func taskKeys(ts []proto.Task) []string {
	out := []string{}
	for _, t := range ts {
		out = append(out, t.Key)
	}
	return out
}

func findTask(ts []proto.Task, key string) proto.Task {
	for _, t := range ts {
		if t.Key == key {
			return t
		}
	}
	return proto.Task{}
}

func TestComputeTasks(t *testing.T) {
	probes := []store.Probe{
		{ID: 1, Role: "origin", RemoteIP: "10.0.0.1", ListenPort: 9481},
		{ID: 2, Role: "landing", RemoteIP: "10.0.0.2", ListenPort: 9481, PublicHost: "land.example", PublicPort: 19481},
		{ID: 3, Role: "relay", RemoteIP: "10.0.0.3", ListenPort: 9481},
		{ID: 4, Role: "origin", RemoteIP: "10.0.0.4", ListenPort: 9481},
	}
	plans := []store.Plan{
		{ID: 1, OriginProbeID: i64(1), LandingProbeID: i64(2), Enabled: true},
		{ID: 2, OriginProbeID: i64(4), LandingProbeID: i64(2), Enabled: false}, // disabled: probe 4 gets nothing
		{ID: 3, OriginProbeID: nil, LandingProbeID: i64(2), Enabled: true},     // incomplete
	}
	cands := []store.Candidate{
		{ID: 10, Status: "watching", Targets: []store.Target{
			{ID: 100, Host: "1.1.1.1", Method: "icmp", Side: "both", Evidence: "B", Enabled: true, Trace: true},
			{ID: 101, Host: "2.2.2.2", Method: "tcp", Port: 443, Side: "entry", Evidence: "C", Enabled: true},
			{ID: 102, Host: "3.3.3.3", Method: "icmp", Side: "exit", Evidence: "B", Enabled: true, IntervalMs: 500},
			{ID: 103, Host: "4.4.4.4", Method: "icmp", Side: "both", Evidence: "B", Enabled: false},
		}},
		{ID: 11, Status: "active", RelayProbeID: i64(3), ForwardHost: "5.5.5.5", ForwardPort: 30000},
		{ID: 12, Status: "rejected", Targets: []store.Target{
			{ID: 120, Host: "6.6.6.6", Method: "icmp", Side: "both", Evidence: "B", Enabled: true},
		}},
	}
	got := ComputeTasks(probes, plans, cands)
	want := map[int64][]string{
		1: {"fwd:11:udp", "p2p:1:3:udp", "tgt:100:icmp", "tgt:101:tcp", "trc:100"},
		2: {"tgt:100:icmp", "tgt:102:icmp", "trc:100"},
		3: {"p2p:3:2:udp"},
	}
	if len(got) != len(want) {
		t.Fatalf("probes with tasks: got %d want %d (%v)", len(got), len(want), got)
	}
	for id, keys := range want {
		if k := taskKeys(got[id]); !reflect.DeepEqual(k, keys) {
			t.Errorf("probe %d: got %v want %v", id, k, keys)
		}
	}
	o := got[1]
	if tk := findTask(o, "p2p:1:3:udp"); tk.Host != "10.0.0.3" || tk.Port != 9481 || tk.Type != proto.TaskUDP || tk.IntervalMs != 1000 {
		t.Errorf("p2p O->R task %+v", tk)
	}
	if tk := findTask(got[3], "p2p:3:2:udp"); tk.Host != "land.example" || tk.Port != 19481 {
		t.Errorf("p2p R->L should use public host/port: %+v", tk)
	}
	if tk := findTask(o, "fwd:11:udp"); tk.Host != "5.5.5.5" || tk.Port != 30000 {
		t.Errorf("fwd task %+v", tk)
	}
	if tk := findTask(o, "tgt:100:icmp"); tk.IntervalMs != 2000 || tk.TimeoutMs != 2000 || tk.Size != 56 {
		t.Errorf("B icmp defaults %+v", tk)
	}
	if tk := findTask(o, "tgt:101:tcp"); tk.IntervalMs != 10000 || tk.Port != 443 || tk.TimeoutMs != 3000 {
		t.Errorf("C tcp defaults %+v", tk)
	}
	if tk := findTask(got[2], "tgt:102:icmp"); tk.IntervalMs != 1000 {
		t.Errorf("interval below minimum must be raised to 1000: %+v", tk)
	}
	if tk := findTask(o, "trc:100"); tk.Type != proto.TaskTrace || tk.IntervalMs != 30*60*1000 {
		t.Errorf("trace task %+v", tk)
	}
	if again := ComputeTasks(probes, plans, cands); !reflect.DeepEqual(again, got) {
		t.Error("ComputeTasks is not deterministic")
	}
}

func TestComputeTasksSharedTargetDedup(t *testing.T) {
	// Two plans with the same origin measure the same target once.
	probes := []store.Probe{
		{ID: 1, Role: "origin"}, {ID: 2, Role: "landing"}, {ID: 3, Role: "landing"},
	}
	plans := []store.Plan{
		{ID: 1, OriginProbeID: i64(1), LandingProbeID: i64(2), Enabled: true},
		{ID: 2, OriginProbeID: i64(1), LandingProbeID: i64(3), Enabled: true},
	}
	cands := []store.Candidate{{ID: 1, Status: "watching", Targets: []store.Target{
		{ID: 7, Host: "1.1.1.1", Method: "icmp", Side: "both", Enabled: true},
	}}}
	got := ComputeTasks(probes, plans, cands)
	if k := taskKeys(got[1]); !reflect.DeepEqual(k, []string{"tgt:7:icmp"}) {
		t.Fatalf("origin tasks %v", k)
	}
	if len(got[2]) != 1 || len(got[3]) != 1 {
		t.Fatalf("each landing measures the target: %v", got)
	}
}

func TestAcceptanceJobs(t *testing.T) {
	o := store.Probe{ID: 1, RemoteIP: "10.0.0.1", ListenPort: 9481}
	l := store.Probe{ID: 2, RemoteIP: "10.0.0.2", ListenPort: 9481}
	r := store.Probe{ID: 3, PublicHost: "relay.example", PublicPort: 20000, ListenPort: 9481}
	c := store.Candidate{ID: 9}
	jobs := acceptanceJobs(o, l, r, c)
	if len(jobs) != 6 {
		t.Fatalf("without forward: %d jobs", len(jobs))
	}
	c.ForwardHost, c.ForwardPort = "relay.example", 30000
	jobs = acceptanceJobs(o, l, r, c)
	if len(jobs) != 8 {
		t.Fatalf("with forward: %d jobs", len(jobs))
	}
	wantProbe := []int64{1, 3, 1, 1, 1, 3, 3, 1}
	wantType := []string{"udpburst", "udpburst", "udpburst", "bw", "bw", "bw", "bw", "bw"}
	for i, j := range jobs {
		if j.probe != wantProbe[i] || j.typ != wantType[i] {
			t.Errorf("job %d: probe %d type %s", i, j.probe, j.typ)
		}
	}
	if p := jobs[0].params.(proto.UDPBurstParams); p.Host != "relay.example" || p.Port != 20000 || p.Rate != 50 || p.DurationS != 60 || p.Size != 100 {
		t.Errorf("first burst params %+v", p)
	}
	if p := jobs[1].params.(proto.UDPBurstParams); p.Host != "10.0.0.2" || p.Port != 9481 {
		t.Errorf("second burst params %+v", p)
	}
	if p := jobs[7].params.(proto.BWParams); p.Host != "relay.example" || p.Port != 30000 || p.Mode != "upload" || p.DurationS != 10 {
		t.Errorf("forward bw params %+v", p)
	}
}
