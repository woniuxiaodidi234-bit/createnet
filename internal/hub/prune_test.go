package hub

import (
	"testing"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

// TestPrune checks the retention rules of docs/04: minute data, finished
// jobs and alerts follow retention_days, traces trace_retention_days.
func TestPrune(t *testing.T) {
	h, err := New(Options{DataDir: t.TempDir(), TLSMode: "off", Logger: testLogger(), Resolver: noDNS{}})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.mu.Lock()
	h.settings.RetentionDays, h.settings.TraceRetentionDays = 10, 5
	h.mu.Unlock()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	day := int64(24 * 3600)
	ago := func(days int64) int64 { return now.Unix() - days*day }
	p := store.Probe{Name: "本地", Role: "origin", Token: "t1"}
	if err := h.st.CreateProbe(&p); err != nil {
		t.Fatal(err)
	}
	if err := h.st.UpsertRounds(p.ID, []proto.Round{
		{Key: "tgt:1:icmp", TS: ago(11), Sent: 30, Recv: 30},
		{Key: "tgt:1:icmp", TS: ago(9), Sent: 30, Recv: 30},
		{Key: "tgt:1:icmp", TS: ago(0), Sent: 30, Recv: 30},
	}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []int64{6, 4} {
		if _, err := h.st.InsertTrace(p.ID, proto.Trace{Key: "trc:1", TS: ago(d), Dest: "127.0.0.1", Reached: true}); err != nil {
			t.Fatal(err)
		}
	}
	job := func(status string, days int64) {
		j := store.Job{ProbeID: p.ID, Type: proto.JobPing, Params: []byte(`{}`)}
		if err := h.st.CreateJob(&j); err != nil {
			t.Fatal(err)
		}
		if _, err := h.st.DB.Exec(`UPDATE jobs SET status = ?, created_at = ? WHERE id = ?`, status, ago(days), j.ID); err != nil {
			t.Fatal(err)
		}
	}
	job("done", 11)
	job("failed", 11)
	job("running", 11) // unfinished jobs are left for the job timeouts
	job("done", 9)
	for _, d := range []int64{11, 9} {
		if err := h.st.InsertAlert(&store.AlertRec{TS: ago(d), Kind: "alert", Title: "测试"}); err != nil {
			t.Fatal(err)
		}
	}

	h.prune(now)

	count := func(q string) int {
		var n int
		if err := h.st.DB.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for q, want := range map[string]int{
		`SELECT COUNT(*) FROM rounds`:                        2,
		`SELECT COUNT(*) FROM traces`:                        1,
		`SELECT COUNT(*) FROM jobs`:                          2,
		`SELECT COUNT(*) FROM jobs WHERE status = 'running'`: 1,
		`SELECT COUNT(*) FROM alerts`:                        1,
	} {
		if got := count(q); got != want {
			t.Errorf("%s = %d, want %d", q, got, want)
		}
	}
	if got := count(`SELECT MIN(ts) FROM rounds`); int64(got) != ago(9) {
		t.Errorf("oldest kept minute = %d, want %d", got, ago(9))
	}
}
