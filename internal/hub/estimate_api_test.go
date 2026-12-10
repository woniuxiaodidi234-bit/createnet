package hub

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

func TestEstimateEndpoints(t *testing.T) {
	th := startHub(t, t.TempDir())
	o, l, _, plan := th.setup()
	var good, blank store.Candidate
	th.mustAdmin("POST", "/api/candidates", map[string]any{"name": "好线", "provider_name": "甲", "type": "optimized",
		"location": "香港", "route_type": "CN2 GIA", "refund_deadline": time.Now().AddDate(0, 0, 3).Format("2006-01-02"),
		"targets": []map[string]any{{"host": "1.1.1.1", "trace": true}}}, &good)
	th.mustAdmin("POST", "/api/candidates", map[string]any{"name": "无测试点", "type": "nat", "location": "香港", "route_type": "cn2 gia"}, &blank)
	key := proto.TargetKey(good.Targets[0].ID, "icmp")
	f := func(v float64) *float64 { return &v }
	end := time.Now().Unix() / 60 * 60
	for _, p := range []struct {
		id  int64
		p50 float64
	}{{o, 20}, {l, 30}} {
		var rs []proto.Round
		for ts := end - 3*3600; ts < end; ts += 60 {
			rs = append(rs, proto.Round{Key: key, TS: ts, Sent: 30, Recv: 30, P50: f(p.p50), Min: f(p.p50), Avg: f(p.p50), P95: f(p.p50 + 1), Max: f(p.p50 + 2), Jitter: f(1)})
		}
		if code := th.call(th.probeToken(p.id), "POST", "/api/probe/results", proto.Results{Rounds: rs}, nil); code != http.StatusOK {
			t.Fatalf("results: %d", code)
		}
	}
	var rk struct {
		Items   []map[string]any `json:"items"`
		Pending []map[string]any `json:"pending"`
		Scene   string           `json:"scene"`
		Days    int              `json:"days"`
	}
	th.mustAdmin("GET", fmt.Sprintf("/api/plans/%d/ranking?days=1&scene=stream", plan), nil, &rk)
	if rk.Scene != "stream" || rk.Days != 1 || len(rk.Items) != 1 || len(rk.Pending) != 1 {
		t.Fatalf("ranking %+v", rk)
	}
	it := rk.Items[0]
	if it["level"] != "B" || it["all"].(map[string]any)["rtt_p50"].(float64) != 50 || it["score_game"] == nil {
		t.Errorf("ranking item %v", it)
	}
	if p := rk.Pending[0]; p["level"] != "D" || p["peers"].(float64) != 1 {
		t.Errorf("pending item %v", p)
	}
	if code := th.admin("GET", fmt.Sprintf("/api/plans/%d/ranking?days=5", plan), nil, nil); code != http.StatusBadRequest {
		t.Errorf("bad days: %d", code)
	}
	var loc struct {
		Locations []map[string]any `json:"locations"`
		Providers []map[string]any `json:"providers"`
	}
	th.mustAdmin("GET", fmt.Sprintf("/api/plans/%d/locations?days=1", plan), nil, &loc)
	if len(loc.Locations) != 1 || loc.Locations[0]["count"].(float64) != 2 || len(loc.Providers) != 2 {
		t.Errorf("locations %+v", loc)
	}
	var det map[string]any
	th.mustAdmin("GET", fmt.Sprintf("/api/plans/%d/candidates/%d?days=1", plan, good.ID), nil, &det)
	series := det["series"].(map[string]any)
	if len(series["ts"].([]any)) != 1440 || len(det["hourly"].([]any)) != 24 || len(det["legs"].([]any)) != 2 {
		t.Errorf("detail series %d hourly %d legs %d", len(series["ts"].([]any)), len(det["hourly"].([]any)), len(det["legs"].([]any)))
	}
	if ts := det["targets"].([]any); len(ts) != 2 || ts[0].(map[string]any)["last"] == nil {
		t.Errorf("target status %v", ts)
	}
	if tr := det["traces"].([]any); len(tr) != 2 {
		t.Errorf("trace views %v", tr)
	}
	if acc := det["acceptance"].(map[string]any); acc["refund_days_left"].(float64) < 3 || acc["refund_days_left"].(float64) > 4 {
		t.Errorf("acceptance %v", acc)
	}
	// A plan without probes cannot be evaluated.
	th.mustAdmin("DELETE", fmt.Sprintf("/api/probes/%d", l), nil, nil)
	th.est.clear()
	if code := th.admin("GET", fmt.Sprintf("/api/plans/%d/ranking", plan), nil, nil); code != http.StatusBadRequest {
		t.Errorf("plan without landing: %d", code)
	}
}
